package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DIYgod/pinky/internal/driver"
)

// TestCompanionConfigLogs: what the driver keeps in the log at any level,
// such as the line about what `pinky companion install` did, goes to
// pinky.log, after what the app wrote there, and to the fallback when
// pinky.log can't be opened.
func TestCompanionConfigLogs(t *testing.T) {
	const line = "android: phone: companion update in 2.4s: updated in place, keeping its data"
	path := filepath.Join(t.TempDir(), "pinky.log")
	const before = "time=2026-12-06T10:00:00.000+08:00 level=INFO msg=\"the app's line\"\n"
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	var fallback bytes.Buffer
	cfg, closeLog := companionConfig(path, &fallback)
	if cfg.Infof == nil {
		t.Fatal("the driver has no Infof: its lines about the install go nowhere")
	}
	cfg.Infof("android: %s: companion update in %s: updated in place, keeping its data", "phone", "2.4s")
	closeLog()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	if !strings.HasPrefix(got, before) {
		t.Errorf("pinky.log lost the app's lines:\n%s", got)
	}
	for _, w := range []string{"level=INFO", `msg="` + line + `"`, "platform=android", `command="pinky companion install"`} {
		if !strings.Contains(got, w) {
			t.Errorf("pinky.log =\n%s\nwant %s in it", got, w)
		}
	}
	if fallback.Len() != 0 {
		t.Errorf("the fallback got %q while pinky.log could be opened", fallback.String())
	}

	cfg, closeLog = companionConfig(filepath.Join(t.TempDir(), "missing", "pinky.log"), &fallback)
	cfg.Infof("android: %s: companion install in 1s: installed afresh", "phone")
	closeLog()
	if !strings.Contains(fallback.String(), "companion install in 1s: installed afresh") {
		t.Errorf("fallback = %q, want the line where pinky.log can't be opened", fallback.String())
	}
}

// TestCompanionInstallError: a newer build signed with another key, with
// -replace or without, says that Pinky removed nothing, why, and that the
// person uninstalls it on the phone, which deletes its data, and runs the
// command again; never to try -replace. Without -replace, one that -replace
// replaces says to use it.
func TestCompanionInstallError(t *testing.T) {
	newer := fmt.Errorf("android: the installed companion 2026.1108.510 (510) is newer than the bundled 2026.1206.1 (480): %w", driver.ErrNewerElsewhere)
	for _, replace := range []bool{false, true} {
		err := companionInstallError(newer, "Pixel 9", replace)
		if !errors.Is(err, driver.ErrNewerElsewhere) {
			t.Errorf("replace %v: %v does not wrap ErrNewerElsewhere", replace, err)
		}
		msg := err.Error()
		for _, w := range []string{"2026.1108.510 (510)", "Pixel 9 has a newer Pinky, signed with another key",
			"can't check that this one would install, and removed nothing",
			"uninstall Pinky on the phone, which deletes its data there (saved API keys, scheduled tasks, Activity, Memory and settings), then run this again"} {
			if !strings.Contains(msg, w) {
				t.Errorf("replace %v: %q, want %q in it", replace, msg, w)
			}
		}
		if strings.Contains(msg, "-replace") {
			t.Errorf("replace %v: %q suggests -replace, which removes nothing here", replace, msg)
		}
	}

	needs := fmt.Errorf("android: the installed companion is signed with key ab12: %w", driver.ErrNeedsReplace)
	if err := companionInstallError(needs, "Pixel 9", false); !errors.Is(err, driver.ErrNeedsReplace) ||
		!strings.Contains(err.Error(), "run it again with -replace") {
		t.Errorf("without -replace: %v, want the advice to use it", err)
	}
	other := errors.New("android: install: Failure [INSTALL_FAILED_INSUFFICIENT_STORAGE]")
	for _, replace := range []bool{false, true} {
		if err := companionInstallError(other, "Pixel 9", replace); err != other {
			t.Errorf("replace %v: %v, want the error as it was", replace, err)
		}
	}
}

// TestReplaceOutcome: a -replace that removed nothing, as the app took this
// build in place or had it already, says that the app's data is kept; one
// that replaced the app says that its data was deleted.
func TestReplaceOutcome(t *testing.T) {
	for _, c := range []struct {
		name string
		res  driver.CompanionReplace
		want string
		not  string
	}{
		{"replaced", driver.CompanionReplace{From: "0.1.0 (75)", To: "0.1.0 (130)", Replaced: true}, "which deleted its data on the phone", "kept"},
		{"in place", driver.CompanionReplace{From: "0.1.0 (75)", To: "0.1.0 (130)"}, "Updated Pinky on Pixel 9 in place, as it needed no reinstall, so its data on the phone is kept", "deleted"},
		{"had it", driver.CompanionReplace{From: "0.1.0 (130)", To: "0.1.0 (130)"}, "Nothing was removed: its data on the phone is kept", "deleted"},
		{"installed afresh", driver.CompanionReplace{To: "0.1.0 (130)"}, "Installed Pinky on Pixel 9 and checked that its service comes on.", "kept"},
	} {
		got := replaceOutcome(c.res, "Pixel 9")
		if !strings.Contains(got, c.want) || strings.Contains(got, c.not) {
			t.Errorf("%s: %q, want %q in it and not %q", c.name, got, c.want, c.not)
		}
	}
}

func TestPickAndroid(t *testing.T) {
	mi := driver.Info{ID: "3e8be48e", Name: "Mi 10 Pro", State: driver.StateOnline}
	pixel := driver.Info{ID: "FA6C20303860", Name: "Pixel", State: driver.StateOnline}
	off := driver.Info{ID: "x", Name: "Old", State: driver.StateOffline}

	if got, err := pickAndroid([]driver.Info{mi, off}, ""); err != nil || got.ID != mi.ID {
		t.Fatalf("only one online: %v %v", got, err)
	}
	if got, err := pickAndroid([]driver.Info{mi, pixel}, "pixel"); err != nil || got.ID != pixel.ID {
		t.Fatalf("by name: %v %v", got, err)
	}
	if got, err := pickAndroid([]driver.Info{mi, pixel}, "3e8be48e"); err != nil || got.ID != mi.ID {
		t.Fatalf("by id: %v %v", got, err)
	}
	if _, err := pickAndroid([]driver.Info{mi, pixel}, ""); err == nil || !strings.Contains(err.Error(), "several") {
		t.Fatalf("two online, none named: %v", err)
	}
	if _, err := pickAndroid([]driver.Info{off}, ""); err == nil || !strings.Contains(err.Error(), "no Android phone") {
		t.Fatalf("none online: %v", err)
	}
	if _, err := pickAndroid([]driver.Info{mi}, "Galaxy"); err == nil {
		t.Fatal("unknown name accepted")
	}
}
