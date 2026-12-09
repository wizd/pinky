package android

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver/android/companion"
	"github.com/DIYgod/pinky/internal/driver/android/companion/companiontest"
)

// Tests of logCompanionRun: every install, update and reinstall of the
// companion app, the person's and the automatic one, leaves one line in
// pinky.log, at any level, saying what it did and how long it took, with
// the installed build before and the bundled one.

// runLineRE is logCompanionRun's line, its time in took.
var runLineRE = regexp.MustCompile(`^android: phone: companion (?:install|update|reinstall|automatic update) in (?P<took>\S+): `)

// runLines are the lines in pinky.log about an install, update or
// reinstall, their times replaced by "<took>".
func runLines(t *testing.T, infos []string) []string {
	t.Helper()
	var out []string
	for _, l := range infos {
		m := runLineRE.FindStringSubmatchIndex(l)
		if m == nil {
			continue
		}
		took := l[m[2]:m[3]]
		if _, err := time.ParseDuration(took); err != nil {
			t.Errorf("line %q took %q: %v", l, took, err)
		}
		out = append(out, l[:m[2]]+"<took>"+l[m[3]:])
	}
	return out
}

func TestCompanionRunLogged(t *testing.T) {
	release := "key " + companion.SignerName(releaseCert)
	source := "key " + companion.SignerName(sourceCert)
	bundled := "bundled: 2026.1206.1 (480), " + release
	digest := strings.Repeat("3f", 32)
	const why = "adb shell pm: exit status 1: Failure calling service package"
	type call int
	const (
		install   call = iota // the person's Install or Update (SetUpCompanion)
		reinstall             // the person's Reinstall (ReplaceCompanion)
		automatic             // the automatic update (UpdateCompanion)
	)
	playProtect := "gms=1\nadb=null\nverifier=null\n"
	// Of the phone's other apps and settings, the line says nothing.
	others := []string{"Google Play", "gms", "verifier", "settings", "accessibility_services"}
	for _, c := range []struct {
		name  string
		setup func(p *quietPhone)
		noAPK bool
		call  call
		line  string   // the whole line, when given
		want  []string // what the line says
		not   []string // what it does not
	}{
		{name: "installed afresh", setup: func(p *quietPhone) { p.installed = false }, call: install,
			line: "android: phone: companion install in <took>: installed afresh; installed before: none; " + bundled},
		{name: "updated in place", setup: func(p *quietPhone) { p.signWith(releaseCert) }, call: install,
			line: "android: phone: companion update in <took>: updated in place, keeping its data; installed before: 2026.1108.400 (400), dumpsys: " + release + "; " + bundled},
		{name: "updated in place automatically", setup: func(p *quietPhone) { p.signWith(releaseCert) }, call: automatic,
			line: "android: phone: companion automatic update in <took>: updated in place, keeping its data; installed before: 2026.1108.400 (400), dumpsys: " + release + "; " + bundled},
		{name: "updated in place by a reinstall", setup: func(p *quietPhone) { p.signWith(releaseCert) }, call: reinstall,
			want: []string{"companion reinstall in <took>: " + ranUpdated + ";"}},
		{name: "nothing to install", setup: func(p *quietPhone) { p.code = 480; p.signWith(releaseCert) }, call: install,
			line: "android: phone: companion update in <took>: nothing to install: the phone has this build or a newer one; installed before: 2026.1108.480 (480), dumpsys: " + release + "; " + bundled},
		{name: "up to date", setup: func(p *quietPhone) { p.code = 480; p.signWith(releaseCert) }, call: automatic,
			want: []string{"companion automatic update in <took>: " + ranUpToDate + ";"}},
		{name: "newer, same key", setup: func(p *quietPhone) { p.code = 500; p.signWith(releaseCert) }, call: install,
			want: []string{"companion update in <took>: " + ranUpToDate + "; installed before: 2026.1108.500 (500)"}},
		{name: "left, another key", setup: func(p *quietPhone) { p.signWith(sourceCert) }, call: install,
			line: "android: phone: companion update in <took>: " + ranLeft + "; installed before: 2026.1108.400 (400), dumpsys: " + source + ", certificate: " + source + "; " + bundled},
		{name: "left automatically", setup: func(p *quietPhone) { p.signWith(sourceCert) }, call: automatic,
			want: []string{"companion automatic update in <took>: " + ranLeft + ";"}},
		{name: "left, as the phone refused it", call: install, setup: func(p *quietPhone) {
			p.signWith(sourceCert)
			p.printed, p.pathErr = digest, why
		}, want: []string{"companion update in <took>: " + ranLeft + " (the phone refused the install: INSTALL_FAILED_UPDATE_INCOMPATIBLE); installed before: "}},
		{name: "left, newer", setup: func(p *quietPhone) { p.code = 510; p.signWith(sourceCert) }, call: install,
			line: "android: phone: companion update in <took>: " + ranNewer + "; installed before: 2026.1108.510 (510), dumpsys: " + source + ", certificate: " + source + "; " + bundled},
		{name: "left by a reinstall, newer", setup: func(p *quietPhone) { p.code = 510; p.signWith(sourceCert) }, call: reinstall,
			want: []string{"companion reinstall in <took>: " + ranNewer + ";"}, not: []string{"refused"}},
		{name: "left automatically, newer", setup: func(p *quietPhone) { p.code = 510; p.signWith(sourceCert) }, call: automatic,
			want: []string{"companion automatic update in <took>: " + ranNewer + ";"}},
		{name: "replaced", setup: func(p *quietPhone) { p.code = 384; p.signWith(oldPublicCert(t)) }, call: reinstall,
			line: "android: phone: companion reinstall in <took>: " + ranReplaced + "; installed before: 2026.1108.384 (384), dumpsys: the old public key, certificate: the old public key; " + bundled},
		{name: "refused over USB", call: install, setup: func(p *quietPhone) {
			p.signWith(releaseCert)
			p.installErr = "Failure [INSTALL_FAILED_USER_RESTRICTED: Install canceled by user]"
		}, want: []string{"companion update in <took>: refused by the phone (INSTALL_FAILED_USER_RESTRICTED): android: install: Failure [INSTALL_FAILED_USER_RESTRICTED: Install canceled by user]; installed before: 2026.1108.400"}},
		{name: "refused by Google Play Protect", call: reinstall, setup: func(p *quietPhone) {
			p.code = 384
			p.signWith(oldPublicCert(t))
			p.checks, p.installErr = playProtect, "Failure [INSTALL_FAILED_VERIFICATION_FAILURE]"
		}, want: []string{"companion reinstall in <took>: refused by the phone (INSTALL_FAILED_VERIFICATION_FAILURE): "}, not: others},
		{name: "removed, and the new one did not install", call: reinstall, setup: func(p *quietPhone) {
			p.code = 384
			p.signWith(oldPublicCert(t))
			p.afterUninstall = "Failure [INSTALL_FAILED_INSUFFICIENT_STORAGE]"
		}, want: []string{"companion reinstall in <took>: " + ranRemoved + ": android: install: Failure [INSTALL_FAILED_INSUFFICIENT_STORAGE]; installed before: 2026.1108.384 (384)"}},
		{name: "another failure", call: install, setup: func(p *quietPhone) {
			p.signWith(releaseCert)
			p.installErr = "adb: connection reset by peer"
		}, want: []string{"companion update in <took>: failed: android: install: adb: connection reset by peer;"}, not: []string{"refused"}},
		{name: "the phone may ask", call: automatic, setup: func(p *quietPhone) {
			p.signWith(releaseCert)
			p.checks = playProtect
		}, want: []string{"companion automatic update in <took>: " + ranNeedsPerson + ";"}, not: others},
		{name: "certificate unreadable", call: automatic, setup: func(p *quietPhone) {
			p.signWith(releaseCert)
			p.printed, p.pathErr = digest, why
		}, want: []string{": " + ranUpdated + "; installed before: 2026.1108.400 (400), dumpsys: " + strconv.Quote(dumpsysLine(digest)) + ", certificate unreadable (" + why + ")"}},
		{name: "no APK", noAPK: true, setup: func(p *quietPhone) { p.installed = false }, call: install,
			want: []string{"companion install in <took>: failed: android: no companion APK found", "; installed before: none; bundled: none found"}},
		{name: "installed, no APK", noAPK: true, setup: func(p *quietPhone) { p.signWith(releaseCert) }, call: install,
			line: "android: phone: companion update in <took>: " + ranNoAPK + "; installed before: 2026.1108.400 (400), dumpsys: " + release + "; bundled: none found"},
	} {
		t.Run(c.name, func(t *testing.T) {
			apk := ""
			if !c.noAPK {
				apk = companiontest.APK(t, companion.Release.Package, "2026.1206.1", 480, releaseCert)
			}
			p := newQuietPhone(t)
			p.code = 400
			c.setup(p)
			d, _, infos := quietDeviceInfo(t, p, apk)
			d.AgentWorking(false)
			ctx := context.Background()
			switch c.call {
			case install:
				_, _ = d.SetUpCompanion(ctx, false)
			case reinstall:
				_, _ = d.ReplaceCompanion(ctx)
			case automatic:
				_, _ = d.UpdateCompanion(ctx)
			}
			lines := runLines(t, infos())
			if len(lines) != 1 {
				t.Fatalf("pinky.log has %d lines about it, want 1: %q", len(lines), infos())
			}
			l := lines[0]
			if c.line != "" && l != c.line {
				t.Errorf("line\n%q, want\n%q", l, c.line)
			}
			for _, w := range c.want {
				if !strings.Contains(l, w) {
					t.Errorf("line %q, want %q in it", l, w)
				}
			}
			for _, w := range c.not {
				if strings.Contains(l, w) {
					t.Errorf("line %q says %q", l, w)
				}
			}
		})
	}
}

// TestCompanionRunLoggedServiceFails: the line says what the install did,
// and then that the service did not come on, when the phone refuses the
// change to its accessibility settings.
func TestCompanionRunLoggedServiceFails(t *testing.T) {
	apk := companiontest.APK(t, companion.Release.Package, "2026.1206.1", 480, releaseCert)
	p := newQuietPhone(t)
	p.installed = false
	d, _, infos := quietDeviceInfo(t, p, apk)
	d.compRun = refusingRunner{p}
	d.comp.client = nil
	if _, err := d.SetUpCompanion(context.Background(), false); err == nil {
		t.Fatal("SetUpCompanion succeeded on a phone that refuses the service")
	}
	lines := runLines(t, infos())
	if len(lines) != 1 || !strings.Contains(lines[0], ": "+ranInstalled+"; its service then did not come on: ") ||
		!strings.Contains(lines[0], "WRITE_SECURE_SETTINGS") {
		t.Errorf("pinky.log = %q, want the install and the service's failure", infos())
	}
}
