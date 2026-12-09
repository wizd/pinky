//go:build device

package android

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/driver/android/companion"
)

// TestDeviceCompanionUpdate updates the companion app the way automatic
// updates do, on an emulator, then runs a task's worth of the service:
//
//  1. an older build with its service off is updated and stays off;
//  2. an older build with its service on for good, as Pinky before
//     2026-11-08 left it, is updated and its service goes off: Pinky turns
//     it on only while an agent works;
//  3. an agent starts working: the service comes on by itself, the first
//     read finds it, and it goes off a few seconds after the agent stops.
//
// When the two builds are signed with different keys (an old build signed
// with the public key, a release build), the update leaves the app as it
// is (driver.ErrNeedsReplace), and the person's reinstall (ReplaceCompanion)
// replaces it, keeping their other accessibility services. It needs the older
// build (PINKY_COMPANION_OLD) and the one Pinky bundles
// (PINKY_COMPANION_APK); PINKY_COMPANION_RESTORE puts back the build the
// phone had (else the bundled one stays). It installs and removes Pinky's
// own app and turns its service on and off, so it runs on emulators only,
// and it leaves the setting as it found it:
//
//	scripts/devlock.sh emulator-5560 env PINKY_DEVICE=emulator-5560 \
//	  PINKY_COMPANION_OLD=old.apk PINKY_COMPANION_APK=new.apk \
//	  go test -tags device -run TestDeviceCompanionUpdate -v ./internal/driver/android/
func TestDeviceCompanionUpdate(t *testing.T) {
	serial := os.Getenv("PINKY_DEVICE")
	if !strings.HasPrefix(serial, "emulator-") {
		t.Skip("emulators only: it installs apps and turns Pinky's service on and off")
	}
	oldAPK, newAPK, restoreAPK := os.Getenv("PINKY_COMPANION_OLD"), os.Getenv("PINKY_COMPANION_APK"), os.Getenv("PINKY_COMPANION_RESTORE")
	if oldAPK == "" || newAPK == "" {
		t.Skip("PINKY_COMPANION_OLD and PINKY_COMPANION_APK not set")
	}
	oldApp, oldV, err := companion.APKVersion(oldAPK)
	if err != nil {
		t.Fatal(err)
	}
	app, newV, err := companion.APKVersion(newAPK)
	if err != nil {
		t.Fatal(err)
	}
	if oldApp != app {
		t.Fatalf("the old build is %s, the new one %s", oldApp.Package, app.Package)
	}
	if oldV.Code >= newV.Code && !oldV.SignedElsewhere(newV) {
		t.Fatalf("the old build (%d) is not older than the new one (%d)", oldV.Code, newV.Code)
	}
	replaces := oldV.SignedElsewhere(newV)
	t.Logf("old %s (%d, signer %s), new %s (%d, signer %s), replaced: %v", oldV.Name, oldV.Code, oldV.Signer, newV.Name, newV.Code, newV.Signer, replaces)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	p := NewProvider(Config{Logf: t.Logf})
	d, err := p.OpenDevice(ctx, serial)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	run := adbRunner{c: d.client, serial: serial}
	c := companion.NewFor(run, app)
	defer c.Close()

	shell := func(cmd string) string {
		t.Helper()
		out, err := run.Shell(ctx, cmd)
		if err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		return strings.TrimSpace(out)
	}
	setting := func() string { return shell("settings get secure enabled_accessibility_services") }
	listed := func() bool { return strings.Contains(setting(), app.Package+"/") }
	installed := func() companion.Version {
		v, ok, err := c.InstalledVersion(ctx)
		if err != nil || !ok {
			t.Fatalf("installed version: %v, %v", ok, err)
		}
		return v
	}
	// put installs a build over whatever is there: a downgrade (-d, for
	// debuggable builds) or, when the keys differ or Android refuses, after
	// removing the installed one with its service off.
	put := func(apk string) {
		t.Helper()
		_, want, err := companion.APKVersion(apk)
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(apk)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		var b [6]byte
		rand.Read(b[:])
		remote := "/data/local/tmp/pinky-companion-put-" + hex.EncodeToString(b[:]) + ".apk"
		if err := d.client.Push(ctx, serial, f, remote, 0o644, time.Now()); err != nil {
			t.Fatal(err)
		}
		defer shell("rm -f " + remote)
		out := shell("pm install -r -d -t " + remote + " 2>&1 || true")
		if !strings.Contains(out, "Success") {
			if err := c.ForceDisable(ctx); err != nil {
				t.Fatal(err)
			}
			shell("pm uninstall " + app.Package + " 2>&1 || true")
			if out := shell("pm install -t " + remote + " 2>&1 || true"); !strings.Contains(out, "Success") {
				t.Fatalf("install %s: %s", apk, out)
			}
		}
		if got := installed(); got.Code != want.Code || got.Signer != want.Signer {
			t.Fatalf("installed %+v, want %+v", got, want)
		}
	}
	// update updates the old build as Pinky does: by itself, or, when the
	// keys differ, which the automatic update leaves to the person, with
	// the reinstall they confirm, after which the service, on for its
	// check, goes off again.
	update := func(what string) {
		t.Helper()
		res, err := d.UpdateCompanion(ctx)
		if !replaces {
			if err != nil {
				t.Fatalf("UpdateCompanion (%s): %v", what, err)
			}
			if !res.Updated || res.ServiceOn || res.Replaced || res.To != versionLine(newV) || res.From != versionLine(oldV) {
				t.Errorf("UpdateCompanion (%s) = %+v", what, res)
			}
			return
		}
		if !errors.Is(err, driver.ErrNeedsReplace) || res.Updated || res.To != res.From {
			t.Fatalf("UpdateCompanion (%s) = %+v, %v; want ErrNeedsReplace with nothing done", what, res, err)
		}
		if got := installed(); got.Code != oldV.Code || got.Signer != oldV.Signer {
			t.Fatalf("installed %+v after an update that did nothing", got)
		}
		r, err := d.ReplaceCompanion(ctx)
		if err != nil || !r.Replaced || r.Removed || r.To != versionLine(newV) || r.From != versionLine(oldV) {
			t.Fatalf("ReplaceCompanion (%s) = %+v, %v", what, r, err)
		}
		stop := time.Now()
		for d.companionInUse() || listed() {
			if time.Since(stop) > 30*time.Second {
				t.Fatal("the service is still on 30 s after the reinstall's check")
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	orig := setting()
	origIdle := int64(-1)
	if listed() {
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if info, err := c.Ping(pctx); err == nil {
			origIdle = info.IdleDisableMS
		}
		cancel()
	}
	t.Logf("before: build %+v, enabled_accessibility_services=%q, idle_disable_ms=%d", installed(), orig, origIdle)
	defer func() {
		rctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		ctx = rctx
		if restoreAPK != "" {
			put(restoreAPK)
		}
		cmd := "settings put secure enabled_accessibility_services '" + strings.ReplaceAll(orig, "'", `'\''`) + "'"
		if orig == "null" || orig == "" {
			cmd = "settings delete secure enabled_accessibility_services"
		}
		if _, err := run.Shell(rctx, cmd); err != nil {
			t.Errorf("restore the setting: %v", err)
		}
		// The app's own settings went with an uninstall.
		if origIdle >= 0 && answers(rctx, c, 15*time.Second) {
			if err := c.SetIdleDisable(rctx, time.Duration(origIdle)*time.Millisecond); err != nil {
				t.Errorf("restore idle_disable_ms: %v", err)
			}
		}
		t.Logf("after: build %+v, enabled_accessibility_services=%q", installed(), setting())
	}()
	t.Setenv("PINKY_COMPANION_APK", newAPK)
	// The gateway tells the driver whether an agent works; nobody does yet.
	d.AgentWorking(false)
	time.Sleep(time.Second)

	// 1. Off stays off.
	put(oldAPK)
	if listed() {
		if err := c.ForceDisable(ctx); err != nil {
			t.Fatal(err)
		}
	}
	before := setting()
	want := driver.CompanionOutdated
	switch {
	case replaces && oldV.Signer == companion.OldPublicSigner:
		want = driver.CompanionPublicKey
	case replaces:
		want = driver.CompanionSignedElsewhere
	}
	if st, err := d.CompanionState(ctx); err != nil || st != want {
		t.Fatalf("CompanionState = %v, %v; want %s", st, err, want)
	}
	update("service off")
	if got := installed(); got.Code != newV.Code || got.Signer != newV.Signer {
		t.Errorf("installed %+v after the update", got)
	}
	if after := setting(); after != before {
		t.Errorf("the update changed the setting: %q -> %q", before, after)
	}
	if res, err := d.UpdateCompanion(ctx); err != nil || res.Updated {
		t.Errorf("a second UpdateCompanion = %+v, %v; want nothing to do", res, err)
	}

	// 2. On for good, as Pinky until 2026-11-08 left it: off after the
	// update, the person's other services kept.
	put(oldAPK)
	others := strings.Trim(strings.ReplaceAll(strings.ReplaceAll(setting(), oldApp.Component(), ""), "::", ":"), ":")
	if err := c.TurnOn(ctx); err != nil {
		t.Fatalf("turn the service on: %v", err)
	}
	if !answers(ctx, c, 15*time.Second) {
		t.Fatal("the old build's service does not answer")
	}
	update("service on")
	if listed() {
		t.Errorf("the service is on after the update: %q", setting())
	}
	if others != "" && others != "null" && !strings.Contains(setting(), others) {
		t.Errorf("the person's other services %q are gone: %q", others, setting())
	}
	if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionReady {
		t.Errorf("CompanionState after the update = %v, %v; want ready", st, err)
	}

	// 3. A task: the service comes on as it starts, the first read finds
	// it, and it goes off a few seconds after the task.
	start := time.Now()
	d.AgentWorking(true)
	s, err := d.Observe(ctx, driver.ObserveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	first := time.Since(start)
	if !d.companionInUse() {
		t.Fatal("the first read of the task did without the companion")
	}
	t.Logf("first read of the task %s after it started: %d elements in %s", first.Round(time.Millisecond), len(s.Elements), s.App.ID)
	start = time.Now()
	if _, err := d.Observe(ctx, driver.ObserveOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Logf("next read %s", time.Since(start).Round(time.Millisecond))
	if len(s.Elements) == 0 && !s.Locked {
		t.Errorf("no elements on an unlocked screen:\n%s", s.Render())
	}
	d.AgentWorking(false)
	stop := time.Now()
	for d.companionInUse() || listed() {
		if time.Since(stop) > 30*time.Second {
			t.Fatal("the service is still on 30 s after the task")
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Logf("off %s after the task", time.Since(stop).Round(100*time.Millisecond))
	if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionReady {
		t.Errorf("CompanionState after the task = %v, %v; want ready", st, err)
	}
}

// TestDevicePhoneCompanionReplace replaces the companion on a real phone
// the way the person's Reinstall does (ReplaceCompanion) when the installed
// build is signed with another key, which Install (SetUpCompanion) leaves
// as it is (driver.ErrNeedsReplace), then runs a task's worth of the
// service, and puts back the build the phone had: PINKY_COMPANION_RESTORE,
// with the setting and the app's idle limit as found. It needs the phone
// unlocked with its screen on, and PINKY_COMPANION_PHONE_OK=1, since it
// uninstalls and installs Pinky's own app twice. It logs whether the
// phone's Google Play Protect checks USB installs and how long each
// install took, as a dialog would make it wait:
//
//	scripts/devlock.sh <id> env PINKY_DEVICE=<serial> PINKY_COMPANION_PHONE_OK=1 \
//	  PINKY_COMPANION_APK=release.apk PINKY_COMPANION_RESTORE=old.apk \
//	  go test -tags device -run TestDevicePhoneCompanionReplace -v ./internal/driver/android/
func TestDevicePhoneCompanionReplace(t *testing.T) {
	serial := os.Getenv("PINKY_DEVICE")
	newAPK, restoreAPK := os.Getenv("PINKY_COMPANION_APK"), os.Getenv("PINKY_COMPANION_RESTORE")
	if serial == "" || os.Getenv("PINKY_COMPANION_PHONE_OK") != "1" || newAPK == "" || restoreAPK == "" {
		t.Skip("needs PINKY_DEVICE, PINKY_COMPANION_PHONE_OK=1, PINKY_COMPANION_APK and PINKY_COMPANION_RESTORE")
	}
	app, newV, err := companion.APKVersion(newAPK)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	p := NewProvider(Config{Logf: t.Logf})
	d, err := p.OpenDevice(ctx, serial)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	run := adbRunner{c: d.client, serial: serial}
	c := companion.NewFor(run, app)
	defer c.Close()
	shell := func(cmd string) string {
		t.Helper()
		out, err := run.Shell(ctx, cmd)
		if err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		return strings.TrimSpace(out)
	}
	if locked, err := d.Locked(ctx); err != nil || locked {
		t.Skipf("the phone is locked (%v); leaving it alone", err)
	}
	if on, err := d.ScreenOn(ctx); err != nil || !on {
		t.Skipf("the screen is off (%v); leaving the phone alone", err)
	}
	setting := func() string { return shell("settings get secure enabled_accessibility_services") }
	orig := setting()
	before, installed, err := c.InstalledVersion(ctx)
	if err != nil || !installed {
		t.Fatalf("installed version: %v, %v", installed, err)
	}
	origIdle := int64(-1)
	if strings.Contains(orig, app.Package+"/") {
		pctx, pcancel := context.WithTimeout(ctx, 3*time.Second)
		if info, err := c.Ping(pctx); err == nil {
			origIdle = info.IdleDisableMS
		}
		pcancel()
	}
	asks, why := installAsks(ctx, run)
	t.Logf("before: %+v, enabled_accessibility_services=%q, idle_disable_ms=%d; install checks: asks=%v %q; consent=%s",
		before, orig, origIdle, asks, why, shell("settings get global package_verifier_user_consent"))
	if !before.SignedElsewhere(newV) {
		t.Fatalf("the installed build is signed with %s, as the new one: nothing to replace", before.Signer)
	}
	others := strings.Trim(strings.ReplaceAll(strings.ReplaceAll(orig, app.Component(), ""), "::", ":"), ":")
	defer func() {
		// Put back the build the phone had, the setting and the idle limit.
		rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer rcancel()
		if err := c.ForceDisable(rctx); err != nil {
			t.Errorf("restore: turn off: %v", err)
		}
		if err := c.Uninstall(rctx); err != nil {
			t.Errorf("restore: uninstall: %v", err)
		}
		start := time.Now()
		if err := c.Install(rctx, restoreAPK); err != nil {
			t.Errorf("restore: install: %v", err)
		}
		t.Logf("restore: install took %s", time.Since(start).Round(100*time.Millisecond))
		cmd := "settings put secure enabled_accessibility_services '" + strings.ReplaceAll(orig, "'", `'\''`) + "'"
		if orig == "null" || orig == "" {
			cmd = "settings delete secure enabled_accessibility_services"
		}
		if _, err := run.Shell(rctx, cmd); err != nil {
			t.Errorf("restore the setting: %v", err)
		}
		if origIdle >= 0 && answers(rctx, c, 15*time.Second) {
			if err := c.SetIdleDisable(rctx, time.Duration(origIdle)*time.Millisecond); err != nil {
				t.Errorf("restore idle_disable_ms: %v", err)
			}
		}
		after, _, _ := c.InstalledVersion(rctx)
		got, _ := run.Shell(rctx, "settings get secure enabled_accessibility_services")
		t.Logf("after: %+v, enabled_accessibility_services=%q", after, strings.TrimSpace(got))
	}()
	t.Setenv("PINKY_COMPANION_APK", newAPK)
	d.AgentWorking(false)
	time.Sleep(time.Second)

	want := driver.CompanionSignedElsewhere
	if before.Signer == companion.OldPublicSigner {
		want = driver.CompanionPublicKey
	}
	if st, err := d.CompanionState(ctx); err != nil || st != want {
		t.Fatalf("CompanionState = %v, %v; want %s", st, err, want)
	}
	if res, err := d.SetUpCompanion(ctx, false); !errors.Is(err, driver.ErrNeedsReplace) || res.Installed {
		t.Fatalf("SetUpCompanion = %+v, %v; want ErrNeedsReplace with nothing done", res, err)
	}
	start := time.Now()
	res, err := d.ReplaceCompanion(ctx)
	if err != nil {
		t.Fatalf("ReplaceCompanion after %s: %+v, %v", time.Since(start).Round(100*time.Millisecond), res, err)
	}
	t.Logf("replaced in %s: %+v", time.Since(start).Round(100*time.Millisecond), res)
	if !res.Replaced || res.Removed || res.To != versionLine(newV) {
		t.Errorf("ReplaceCompanion = %+v", res)
	}
	stop := time.Now()
	for d.companionInUse() || strings.Contains(setting(), app.Package+"/") {
		if time.Since(stop) > 30*time.Second {
			t.Fatal("the service is still on 30 s after the check")
		}
		time.Sleep(300 * time.Millisecond)
	}
	if others != "" && others != "null" && !strings.Contains(setting(), others) {
		t.Errorf("the person's other services %q are gone: %q", others, setting())
	}
	if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionReady {
		t.Errorf("CompanionState after the replacement = %v, %v; want ready", st, err)
	}

	// A task.
	start = time.Now()
	d.AgentWorking(true)
	s, err := d.Observe(ctx, driver.ObserveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("first read of the task %s after it started: %d elements in %s (companion: %v)",
		time.Since(start).Round(time.Millisecond), len(s.Elements), s.App.ID, d.companionInUse())
	start = time.Now()
	if _, err := d.Observe(ctx, driver.ObserveOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Logf("next read %s", time.Since(start).Round(time.Millisecond))
	d.AgentWorking(false)
	stop = time.Now()
	for d.companionInUse() || strings.Contains(setting(), app.Package+"/") {
		if time.Since(stop) > 30*time.Second {
			t.Fatal("the service is still on 30 s after the task")
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Logf("off %s after the task; setting %q", time.Since(stop).Round(100*time.Millisecond), setting())
}
