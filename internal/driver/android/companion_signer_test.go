package android

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/driver/android/companion"
	"github.com/DIYgod/pinky/internal/driver/android/companion/companiontest"
)

// Tests of checkSigner: the certificate of the installed APK on the phone,
// not dumpsys's word for it, makes a build signed with another key.

var (
	releaseCert = []byte("Pinky's release certificate")
	sourceCert  = []byte("the key of someone who built Pinky from the source")
)

// dumpsysLine is the signatures= line the fake phone's dumpsys prints for
// a signer.
func dumpsysLine(signer string) string {
	return "signatures=PackageSignatures{97e501d version:2, signatures:[" + signer + "], past signatures:[]}"
}

// TestCompanionSignerInAnotherForm: an Android preview (DP21.261120.006,
// issue #279) printed the signer in a form Pinky did not know, and Pinky
// took that for another key every time. The certificate of the APK on the
// phone is the bundled build's, so the build is only older: the automatic
// update updates it in place, keeping its data, and removes nothing. A
// warning says what dumpsys printed and what the certificate is, and the
// certificate is read once for each build.
func TestCompanionSignerInAnotherForm(t *testing.T) {
	apk := companiontest.APK(t, companion.Release.Package, "2026.1206.1", 480, releaseCert)
	for _, c := range []struct{ name, printed string }{
		{"digest", strings.Repeat("3f", 32)},
		{"upper case", strings.ToUpper(companion.SignerName(releaseCert))},
		{"another short name", "1f2e3d4c"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newQuietPhone(t)
			p.code = 400
			p.signWith(releaseCert)
			p.printed = c.printed
			d, _, infos := quietDeviceInfo(t, p, apk)
			d.AgentWorking(false)
			ctx := context.Background()
			for range 2 {
				if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionOutdated {
					t.Fatalf("state = %q, %v; want outdated", st, err)
				}
			}
			if n := get(p, func() int { return p.reads }); n != 1 {
				t.Errorf("read the certificate %d times for two states, want once", n)
			}
			if !slices.ContainsFunc(infos(), func(l string) bool {
				return strings.Contains(l, "warning") && strings.Contains(l, strconv.Quote(dumpsysLine(c.printed))) &&
					strings.Contains(l, "key "+companion.SignerName(releaseCert))
			}) {
				t.Errorf("pinky.log = %q, want a warning with dumpsys's line and the certificate's signer", infos())
			}

			res, err := d.UpdateCompanion(ctx)
			if err != nil || !res.Updated || res.From != "2026.1108.400 (400)" || res.To != "2026.1206.1 (480)" {
				t.Fatalf("UpdateCompanion = %+v, %v; want an update in place", res, err)
			}
			if ops, want := p.opsSoFar(), []string{"checks", "install: Success"}; !slices.Equal(ops, want) {
				t.Errorf("the phone did %q, want %q", ops, want)
			}
			d.comp.signerMu.Lock()
			kept := d.comp.signer
			d.comp.signerMu.Unlock()
			if kept != nil {
				t.Errorf("kept the check of the build it replaced: %+v", kept)
			}
			// dumpsys shows the new build's signer in that form too: its
			// certificate is read once.
			for range 2 {
				if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionReady {
					t.Errorf("state after the update = %q, %v; want ready", st, err)
				}
			}
			if n := get(p, func() int { return p.reads }); n != 2 {
				t.Errorf("read the certificate %d times, want twice, once for each build", n)
			}
		})
	}
}

// TestCompanionSignedElsewhereByCertificate: a build whose APK is signed
// with another key is signed elsewhere, whatever dumpsys prints, and the
// old public key is told by its certificate. The update and Install leave
// it as it is, before the phone does anything.
func TestCompanionSignedElsewhereByCertificate(t *testing.T) {
	apk := companiontest.APK(t, companion.Release.Package, "2026.1206.1", 480, releaseCert)
	for _, c := range []struct {
		name, printed string
		cert          []byte
		want          driver.CompanionState
	}{
		{"short name", "", sourceCert, driver.CompanionSignedElsewhere},
		{"digest", strings.Repeat("3f", 32), sourceCert, driver.CompanionSignedElsewhere},
		{"old public key as a digest", strings.Repeat("3f", 32), nil, driver.CompanionPublicKey},
	} {
		t.Run(c.name, func(t *testing.T) {
			cert := c.cert
			if cert == nil {
				cert = oldPublicCert(t)
			}
			p := newQuietPhone(t)
			p.code = 400
			p.signWith(cert)
			p.printed = c.printed
			d, _, infos := quietDeviceInfo(t, p, apk)
			d.AgentWorking(false)
			ctx := context.Background()
			if st, err := d.CompanionState(ctx); err != nil || st != c.want {
				t.Fatalf("state = %q, %v; want %q", st, err, c.want)
			}
			if res, err := d.UpdateCompanion(ctx); !errors.Is(err, driver.ErrNeedsReplace) || res.Updated || res.To != res.From {
				t.Errorf("UpdateCompanion = %+v, %v; want ErrNeedsReplace with nothing done", res, err)
			}
			if err := d.InstallCompanion(ctx); !errors.Is(err, driver.ErrNeedsReplace) {
				t.Errorf("InstallCompanion = %v; want ErrNeedsReplace", err)
			}
			if ops := p.opsSoFar(); len(ops) != 0 {
				t.Errorf("the phone did %q", ops)
			}
			if !slices.ContainsFunc(infos(), func(l string) bool {
				return strings.Contains(l, "is signed with "+signerLine(companion.SignerName(cert)))
			}) {
				t.Errorf("pinky.log = %q, want the certificate's signer", infos())
			}
		})
	}
}

// TestCompanionCertificateUnreadable: where the certificate cannot be read
// (pm path fails here), a signer dumpsys shows is not taken for another
// key: the update tries in place, which updates a build signed with the
// bundled key, and Android's refusal of one signed with another key tells
// (refusedInPlace). The log says why the certificate could not be read.
func TestCompanionCertificateUnreadable(t *testing.T) {
	apk := companiontest.APK(t, companion.Release.Package, "2026.1206.1", 480, releaseCert)
	const why = "adb shell pm: exit status 1: Failure calling service package"
	for _, c := range []struct {
		name  string
		cert  []byte
		ops   []string
		after driver.CompanionState
	}{
		{"the bundled key", releaseCert, []string{"checks", "install: Success"}, driver.CompanionReady},
		{"another key", sourceCert, []string{"checks", "install: " + incompatibleRefusal}, driver.CompanionSignedElsewhere},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newQuietPhone(t)
			p.code = 400
			p.signWith(c.cert)
			p.printed, p.pathErr = "1f2e3d4c", why
			d, _, infos := quietDeviceInfo(t, p, apk)
			d.AgentWorking(false)
			ctx := context.Background()
			if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionOutdated {
				t.Fatalf("state = %q, %v; want outdated", st, err)
			}
			res, err := d.UpdateCompanion(ctx)
			if c.after == driver.CompanionReady && (err != nil || !res.Updated) {
				t.Errorf("UpdateCompanion = %+v, %v; want an update in place", res, err)
			}
			if c.after == driver.CompanionSignedElsewhere && (!errors.Is(err, driver.ErrNeedsReplace) || res.Updated) {
				t.Errorf("UpdateCompanion = %+v, %v; want ErrNeedsReplace", res, err)
			}
			if ops := p.opsSoFar(); !slices.Equal(ops, c.ops) {
				t.Errorf("the phone did %q, want %q", ops, c.ops)
			}
			if st, err := d.CompanionState(ctx); err != nil || st != c.after {
				t.Errorf("state after the update = %q, %v; want %q", st, err, c.after)
			}
			if !slices.ContainsFunc(infos(), func(l string) bool {
				return strings.Contains(l, "could not read the certificate") && strings.Contains(l, why) && strings.Contains(l, strconv.Quote(dumpsysLine("1f2e3d4c")))
			}) {
				t.Errorf("pinky.log = %q, want why the certificate could not be read", infos())
			}
		})
	}
}

// TestCompanionSignerCheckKept: CompanionState, which the app reads every
// 30 seconds, reads the certificate again only for another build, which a
// new lastUpdateTime shows; a check that could not read it stands for
// signerRetry.
func TestCompanionSignerCheckKept(t *testing.T) {
	apk := companiontest.APK(t, companion.Release.Package, "2026.1206.1", 480, releaseCert)
	p := newQuietPhone(t)
	p.code = 400
	p.signWith(sourceCert)
	d, _ := quietDevice(t, p, apk)
	ctx := context.Background()
	state := func(want driver.CompanionState) {
		t.Helper()
		if st, err := d.CompanionState(ctx); err != nil || st != want {
			t.Fatalf("state = %q, %v; want %q", st, err, want)
		}
	}
	counts := func() [2]int { return get(p, func() [2]int { return [2]int{p.paths, p.reads} }) }
	for range 3 {
		state(driver.CompanionSignedElsewhere)
	}
	if n := counts(); n != [2]int{1, 1} {
		t.Errorf("pm path and reads = %v for three states, want one of each", n)
	}
	// The person installs another build by hand, signed with the same key.
	p.mu.Lock()
	p.updates++
	p.mu.Unlock()
	state(driver.CompanionSignedElsewhere)
	if n := counts(); n != [2]int{2, 2} {
		t.Errorf("pm path and reads = %v after another build, want two of each", n)
	}

	// pm path fails for the next build: the state goes by the update's
	// refusal, and the check stands for a while.
	p.mu.Lock()
	p.updates++
	p.pathErr = "adb shell pm: exit status 1: Failure calling service package"
	p.mu.Unlock()
	state(driver.CompanionOutdated)
	state(driver.CompanionOutdated)
	if n := counts(); n != [2]int{3, 2} {
		t.Errorf("pm path and reads = %v after a failed check, want 3 and 2", n)
	}
	d.comp.signerMu.Lock()
	d.comp.signer.at = d.comp.signer.at.Add(-signerRetry - time.Minute)
	d.comp.signerMu.Unlock()
	p.mu.Lock()
	p.pathErr = ""
	p.mu.Unlock()
	state(driver.CompanionSignedElsewhere)
	if n := counts(); n != [2]int{4, 3} {
		t.Errorf("pm path and reads = %v once the failed check expired, want 4 and 3", n)
	}
}
