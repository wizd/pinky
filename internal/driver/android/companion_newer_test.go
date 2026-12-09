package android

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/driver/android/companion"
	"github.com/DIYgod/pinky/internal/driver/android/companion/companiontest"
)

// Tests of newer_elsewhere: a build signed with another key and newer than
// the bundled one, which Android refuses to replace with an older build
// before any other check (INSTALL_FAILED_VERSION_DOWNGRADE), so that no
// install over it shows that the phone takes the bundled build. Pinky
// removes nothing, whatever the person or the automatic update asks.

// TestNewerElsewhereIsLeftAsItIs: the state says so, the checkup's item
// offers no fix Pinky makes, and Install, Update, the automatic update and
// even the person's Reinstall leave it as it is, without a single install
// or uninstall on the phone.
func TestNewerElsewhereIsLeftAsItIs(t *testing.T) {
	apk := companiontest.APK(t, companion.Release.Package, "2026.1206.1", 480, releaseCert)
	for _, c := range []struct {
		name string
		cert func(t *testing.T) []byte
	}{
		{"another key", func(*testing.T) []byte { return sourceCert }},
		// Not public_key: a reinstall can't replace this one either.
		{"the old public key", oldPublicCert},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newQuietPhone(t)
			p.code = 510
			p.signWith(c.cert(t))
			d, _ := quietDevice(t, p, apk)
			d.AgentWorking(false)
			ctx := context.Background()
			if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionNewerElsewhere {
				t.Errorf("state = %q, %v; want newer_elsewhere", st, err)
			}
			if ck := d.checkCompanion(ctx); ck.Status != driver.CheckWarn || ck.Fix != driver.FixReinstallCompanionByHand ||
				!strings.Contains(ck.Detail, "removes nothing") {
				t.Errorf("checkup = %+v", ck)
			}
			res, err := d.SetUpCompanion(ctx, false)
			if !errors.Is(err, driver.ErrNewerElsewhere) || errors.Is(err, driver.ErrNeedsReplace) || res.Installed {
				t.Errorf("SetUpCompanion = %+v, %v; want ErrNewerElsewhere alone, with nothing installed", res, err)
			}
			r, err := d.ReplaceCompanion(ctx)
			if !errors.Is(err, driver.ErrNewerElsewhere) || errors.Is(err, driver.ErrNeedsReplace) || r.Replaced || r.Removed || r.To != r.From {
				t.Errorf("ReplaceCompanion = %+v, %v; want ErrNewerElsewhere alone, with nothing done", r, err)
			}
			u, err := d.UpdateCompanion(ctx)
			if !errors.Is(err, driver.ErrNewerElsewhere) || errors.Is(err, driver.ErrNeedsReplace) || u.Updated || u.To != u.From {
				t.Errorf("UpdateCompanion = %+v, %v; want ErrNewerElsewhere alone, with nothing done", u, err)
			}
			if ops := p.opsSoFar(); len(ops) != 0 {
				t.Errorf("the phone did %q, want nothing", ops)
			}
			if code, installed := get(p, func() int { return p.code }), get(p, func() bool { return p.installed }); code != 510 || !installed {
				t.Errorf("the phone has build %d (installed: %v), want 510 as it was", code, installed)
			}
		})
	}
}

// TestNewerElsewhereNeedsBoth: the state needs both another key and a
// higher versionCode. The same build number signed elsewhere is
// signed_elsewhere, which a reinstall replaces; a newer build signed with
// the bundled build's key is ready; and a newer one whose certificate
// can't be read is not taken for one signed elsewhere.
func TestNewerElsewhereNeedsBoth(t *testing.T) {
	apk := companiontest.APK(t, companion.Release.Package, "2026.1206.1", 480, releaseCert)
	for _, c := range []struct {
		name  string
		setup func(p *quietPhone)
		want  driver.CompanionState
	}{
		{"the same build, another key", func(p *quietPhone) { p.code = 480; p.signWith(sourceCert) }, driver.CompanionSignedElsewhere},
		{"newer, the same key", func(p *quietPhone) { p.code = 510; p.signWith(releaseCert) }, driver.CompanionReady},
		{"newer, certificate unreadable", func(p *quietPhone) {
			p.code = 510
			p.signWith(sourceCert)
			p.printed, p.pathErr = strings.Repeat("3f", 32), "adb shell pm: exit status 1: "
		}, driver.CompanionReady},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newQuietPhone(t)
			c.setup(p)
			d, _ := quietDevice(t, p, apk)
			d.AgentWorking(false)
			if st, err := d.CompanionState(context.Background()); err != nil || st != c.want {
				t.Errorf("state = %q, %v; want %s", st, err, c.want)
			}
		})
	}
}

// TestReplaceCompanionDowngradeRemovesNothing: where the install that
// checks the phone takes the bundled build says
// INSTALL_FAILED_VERSION_DOWNGRADE (the build on the phone is newer than
// dumpsys showed, installed meanwhile say), the reinstall removes nothing
// and says why with driver.ErrNewerElsewhere: Android refused before its
// other checks, so the install showed nothing about them.
func TestReplaceCompanionDowngradeRemovesNothing(t *testing.T) {
	apk := companiontest.APK(t, companion.Release.Package, "2026.1206.1", 480, releaseCert)
	p := newQuietPhone(t)
	p.code = 400
	p.signWith(sourceCert)
	refusal := downgradeRefusal(480, 520)
	p.installErr = refusal
	d, _, infos := quietDeviceInfo(t, p, apk)
	d.AgentWorking(false)
	r, err := d.ReplaceCompanion(context.Background())
	if !errors.Is(err, driver.ErrNewerElsewhere) || errors.Is(err, driver.ErrNeedsReplace) ||
		!strings.Contains(err.Error(), "INSTALL_FAILED_VERSION_DOWNGRADE") || r.Replaced || r.Removed || r.To != r.From {
		t.Fatalf("ReplaceCompanion = %+v, %v; want ErrNewerElsewhere with the refusal, and nothing done", r, err)
	}
	want := []string{"checks", "install: " + refusal}
	if ops := p.opsSoFar(); !slices.Equal(ops, want) {
		t.Errorf("the phone did %q, want %q: no uninstall", ops, want)
	}
	lines := runLines(t, infos())
	if len(lines) != 1 || !strings.Contains(lines[0], ": "+ranNewer+" (the phone refused the install: INSTALL_FAILED_VERSION_DOWNGRADE); installed before: ") {
		t.Errorf("pinky.log = %q, want the reinstall left as it was, with the refusal", infos())
	}
}
