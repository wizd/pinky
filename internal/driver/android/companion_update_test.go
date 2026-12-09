package android

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver/android/companion"
	"github.com/DIYgod/pinky/internal/driver/android/companion/companiontest"
)

// checksRunner answers installAsks' one shell command.
type checksRunner struct {
	out string
	err error
}

func (r checksRunner) Shell(context.Context, string) (string, error) { return r.out, r.err }
func (r checksRunner) Forward(context.Context, string) (string, error) {
	return "", errors.New("unused")
}
func (r checksRunner) RemoveForward(context.Context, string) error { return nil }
func (r checksRunner) Install(context.Context, string) error       { return nil }

func TestInstallAsks(t *testing.T) {
	for _, c := range []struct {
		name string
		out  string
		err  error
		want bool
	}{
		{"no Play services (LineageOS, AOSP emulators)", "gms=0\nadb=null\nverifier=1\n", nil, false},
		{"Play Protect with the default", "gms=1\nadb=null\nverifier=null\n", nil, true},
		{"Play Protect checks USB installs", "gms=1\nadb=1\nverifier=1\n", nil, true},
		{"USB install checks off", "gms=1\nadb=0\nverifier=1\n", nil, false},
		{"the verifier off", "gms=1\nadb=1\nverifier=0\n", nil, false},
		{"unreadable", "", errors.New("adb: closed"), true},
	} {
		asks, why := installAsks(context.Background(), checksRunner{out: c.out, err: c.err})
		if asks != c.want || (asks && why == "") {
			t.Errorf("%s: installAsks = %v, %q", c.name, asks, why)
		}
	}
}

// restartingRunner installs as quietPhone does, and then plays what an
// update in place does on a phone: the app's process goes away, and the
// new one answers once down has passed. after runs before the install
// returns, when the old process is gone.
type restartingRunner struct {
	*quietPhone
	down  time.Duration
	after func()
}

func (r *restartingRunner) Install(ctx context.Context, apk string) error {
	if err := r.quietPhone.Install(ctx, apk); err != nil {
		return err
	}
	r.restart(r.down)
	if r.after != nil {
		r.after()
	}
	return nil
}

// An update in place leaves the service on where the end of a task would
// (companionKept), and turns it off otherwise. The updated app answers
// before Pinky on the phone's core connects to it again, so it counts one
// connection, the driver's; turning the service off there turned on-phone
// mode off too (GitHub issue #279).
func TestUpdateCompanionLeavesOnWhatATaskLeavesOn(t *testing.T) {
	release := []byte("release")
	apk := companiontest.APK(t, companion.Release.Package, "2026.1206.1", 480, release)
	for _, c := range []struct {
		name    string
		onPhone bool
		others  int    // connections of other clients
		why     string // why the service stays on; "" when it goes off
	}{
		{"on-phone mode", true, 0, "Pinky on the phone keeps the companion on (on-phone mode)"},
		{"nobody else", false, 0, ""},
		{"another client", false, 1, "another client is using the companion"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newQuietPhone(t)
			p.code, p.signer = 400, companion.SignerName(release)
			p.setting, p.unset = companion.Release.Component(), false
			p.onPhone, p.others = c.onPhone, c.others
			d, logs := quietDevice(t, p, apk)
			d.compRun = &restartingRunner{quietPhone: p, down: 300 * time.Millisecond}
			res, err := d.UpdateCompanion(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			on := c.why != ""
			if !res.Updated || res.Replaced || res.ServiceOn != on || res.To != "2026.1206.1 (480)" {
				t.Errorf("result = %+v, want the service on: %v", res, on)
			}
			p.mu.Lock()
			listed, onPhone, writes := p.listedLocked(), p.onPhone, p.writes
			p.mu.Unlock()
			if listed != on || onPhone != c.onPhone {
				t.Errorf("after the update: listed %v, on-phone mode %v, %d writes to the setting", listed, onPhone, writes)
			}
			if on && writes != 0 {
				t.Errorf("%d writes to the setting of a service that stays on", writes)
			}
			if on && !slices.Contains(logs(), "android: phone: "+c.why+"; leaving the updated companion's service on") {
				t.Errorf("the reason is not logged: %q", logs())
			}
		})
	}
}

// The person's Update on the phone's card (InstallCompanion) while the
// driver has the service on, for an agent's task, on a phone where Pinky
// on the phone keeps it on: the driver lets go of the app before the
// install, while it still answers, as UpdateCompanion does. Letting go
// after the install, once the old link's events had ended, found the new
// process still starting, nobody answering, and turned the service off,
// and on-phone mode with it.
func TestSetUpCompanionKeepsOnPhoneMode(t *testing.T) {
	release := []byte("release")
	apk := companiontest.APK(t, companion.Release.Package, "2026.1206.1", 480, release)
	p := newQuietPhone(t)
	p.code, p.signer = 400, companion.SignerName(release)
	p.setting, p.unset, p.onPhone = companion.Release.Component(), false, true
	d, _ := quietDevice(t, p, apk)
	r := &restartingRunner{quietPhone: p, down: 300 * time.Millisecond}
	d.compRun = r
	d.AgentWorking(true)
	waitFor(t, "the service is the driver's", func() bool { return d.companionInUse() })

	// The old process is gone by the time the install returns, and with it
	// the driver's event stream, if it still had one.
	r.after = func() {
		waitFor(t, "the driver's events ended", func() bool {
			_, live := d.comp.lastChange(0)
			return !live
		})
	}
	res, err := d.SetUpCompanion(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Installed || res.Replaced {
		t.Errorf("result = %+v", res)
	}
	if !d.companionInUse() {
		t.Error("the service is not the driver's after the update, while the agent works")
	}
	d.AgentWorking(false)
	waitFor(t, "the driver let go of the service", func() bool { return !d.companionInUse() })
	p.mu.Lock()
	listed, onPhone, writes, code := p.listedLocked(), p.onPhone, p.writes, p.code
	p.mu.Unlock()
	if code != 480 || !listed || !onPhone || writes != 0 {
		t.Errorf("after the update: build %d, listed %v, on-phone mode %v, %d writes to the setting", code, listed, onPhone, writes)
	}
}

func TestVersionLine(t *testing.T) {
	for v, want := range map[companion.Version]string{
		{Name: "0.1.0", Code: 75}: "0.1.0 (75)",
		{Code: 75}:                "build 75",
		{Name: "0.1.0"}:           "0.1.0",
	} {
		if got := versionLine(v); got != want {
			t.Errorf("versionLine(%+v) = %q, want %q", v, got, want)
		}
	}
}
