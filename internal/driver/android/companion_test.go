package android

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/driver/android/adb"
	"github.com/DIYgod/pinky/internal/driver/android/companion"
)

// fakeRunner plays a phone for the companion client: the app may or may
// not be installed, and its socket never answers.
type fakeRunner struct {
	mu         sync.Mutex
	installed  bool
	userLocked bool
	setting    string
	shells     []string
}

func (f *fakeRunner) Shell(_ context.Context, cmd string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shells = append(f.shells, cmd)
	switch {
	case cmd == "am get-started-user-state 0":
		if f.userLocked {
			return "RUNNING_LOCKED\n", nil
		}
		return "RUNNING_UNLOCKED\n", nil
	case strings.HasPrefix(cmd, "dumpsys package "):
		if f.installed {
			return "Packages:\n  Package [app.pinky.companion]\n    versionName=0.1.0\n", nil
		}
		return "", nil
	case cmd == "settings get secure enabled_accessibility_services":
		return f.setting + "\n", nil
	case strings.HasPrefix(cmd, "settings put secure enabled_accessibility_services "):
		f.setting = strings.Trim(strings.TrimPrefix(cmd, "settings put secure enabled_accessibility_services "), "'")
		return "", nil
	}
	return "", nil
}

func (f *fakeRunner) Forward(context.Context, string) (string, error) {
	return "", errors.New("nothing listens")
}
func (f *fakeRunner) RemoveForward(context.Context, string) error { return nil }
func (f *fakeRunner) Install(context.Context, string) error       { return nil }

func (f *fakeRunner) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, s := range f.shells {
		if strings.HasPrefix(s, prefix) {
			n++
		}
	}
	return n
}

func testDevice(r companion.Runner) (*Device, *[]string) {
	var logs []string
	var mu sync.Mutex
	cfg := Config{Logf: func(f string, a ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(f, a...))
		mu.Unlock()
	}}
	cfg.defaults()
	d := newDevice(cfg, driver.Info{ID: "phone"}, deviceProps{})
	d.comp.client = companion.New(r)
	return d, &logs
}

func TestCompanionMissing(t *testing.T) {
	r := &fakeRunner{}
	d, logs := testDevice(r)
	ctx := context.Background()
	if c := d.companionClient(ctx); c != nil {
		t.Fatal("used a companion that is not installed")
	}
	if c := d.companionClient(ctx); c != nil {
		t.Fatal("second call used it")
	}
	// The second call waits for the retry time instead of asking again,
	// and the reason is logged once.
	if n := r.count("dumpsys package"); n != 1 {
		t.Errorf("looked up the package %d times", n)
	}
	if len(*logs) != 1 || !strings.Contains((*logs)[0], "not installed") {
		t.Errorf("logs = %q", *logs)
	}
	if r.count("settings put") != 0 {
		t.Error("changed a setting for a missing app")
	}
}

func TestCompanionNotAnswering(t *testing.T) {
	r := &fakeRunner{installed: true, setting: "com.example/.Service"}
	d, logs := testDevice(r)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if c := d.companionClient(ctx); c != nil {
		t.Fatal("used a companion that does not answer")
	}
	// Enable turned it on, waited, and put the setting back exactly.
	if r.count("settings put") != 2 || r.setting != "com.example/.Service" {
		t.Errorf("setting = %q after %d writes", r.setting, r.count("settings put"))
	}
	if len(*logs) != 1 || !strings.Contains((*logs)[0], "did not start") {
		t.Errorf("logs = %q", *logs)
	}
	if !d.comp.retryAt.After(time.Now()) {
		t.Error("no wait before the next try")
	}
	d.closeCompanion()
	if c := d.companionClient(ctx); c != nil {
		t.Error("used after close")
	}
}

func TestCompanionNotUnlockedFastFailAndResetAfterUnlock(t *testing.T) {
	r := &fakeRunner{installed: true, userLocked: true, setting: "com.example/.Service"}
	d, _ := testDevice(r)
	ctx := context.Background()

	start := time.Now()
	if c := d.companionClientFor(ctx, forUnlock); c != nil {
		t.Fatal("used companion while user 0 is RUNNING_LOCKED")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("companionClientFor(forUnlock) took %v in RUNNING_LOCKED, want immediate fallback", took)
	}
	if r.count("settings put") != 0 {
		t.Errorf("wrote settings %d times while user 0 is RUNNING_LOCKED", r.count("settings put"))
	}
	if !d.comp.retryAt.After(time.Now()) {
		t.Fatal("expected backoff while locked")
	}
	var se *driver.CompanionStartError
	if !errors.As(d.comp.failed, &se) || se.Reason != driver.CompanionStartNotUnlocked {
		t.Fatalf("failed = %v, want CompanionStartNotUnlocked", d.comp.failed)
	}

	// Once Unlock succeeds, markUnlocked clears the Direct Boot backoff so
	// the next call tries the companion immediately instead of waiting 2 m.
	r.mu.Lock()
	r.userLocked = false
	r.mu.Unlock()
	d.markUnlocked()
	if !d.comp.retryAt.IsZero() || d.comp.failed != nil {
		t.Errorf("backoff not cleared after markUnlocked: retryAt=%v failed=%v", d.comp.retryAt, d.comp.failed)
	}
}

// TestCompanionTriedAgainOnceSeenUnlocked: the person may make the first
// unlock after a restart on the phone rather than from the computer. Once
// Locked finds the lock screen gone, which it can only be after that first
// unlock, the companion's wait ends too. Locked never waits for the
// companion's lock, which turning the service on holds for seconds: the next
// look ends the wait then.
func TestCompanionTriedAgainOnceSeenUnlocked(t *testing.T) {
	var mu sync.Mutex
	showing := true
	f := startFakeADB(t)
	f.set(func(f *fakeADB) {
		f.props = map[string]string{"phone": pixelProps}
		f.run = func(_, svc string) (string, bool) {
			if !strings.HasPrefix(svc, "shell:"+keyguardCmd) {
				return "", false
			}
			mu.Lock()
			defer mu.Unlock()
			return fmt.Sprintf("showing=%v\n", showing), true
		}
	})
	cfg := Config{Client: &adb.Client{Addr: f.ln.Addr().String()}, Logf: t.Logf}
	cfg.defaults()
	d := newDevice(cfg, driver.Info{ID: "phone", Connection: "usb"}, deviceProps{})
	r := &fakeRunner{installed: true, userLocked: true, setting: "com.example/.Service"}
	d.comp.client = companion.New(r)
	t.Cleanup(d.closeCompanion)
	ctx := context.Background()

	wait := func() (time.Time, error) {
		d.comp.mu.Lock()
		defer d.comp.mu.Unlock()
		return d.comp.retryAt, d.comp.failed
	}
	look := func(want bool) {
		t.Helper()
		if locked, err := d.Locked(ctx); err != nil || locked != want {
			t.Fatalf("Locked = %v, %v; want %v", locked, err, want)
		}
	}

	if c := d.companionClientFor(ctx, forUnlock); c != nil {
		t.Fatal("used the companion before the first unlock")
	}
	if at, err := wait(); !isNotUnlocked(err) || !at.After(time.Now()) || !d.comp.notUnlocked.Load() {
		t.Fatalf("no wait for the first unlock: retryAt=%v failed=%v", at, err)
	}
	// The lock screen shows: the wait stays.
	look(true)
	if at, err := wait(); !isNotUnlocked(err) || !at.After(time.Now()) {
		t.Fatalf("the wait ended while the lock screen showed: retryAt=%v failed=%v", at, err)
	}

	// The person unlocks the phone on it.
	r.mu.Lock()
	r.userLocked = false
	r.mu.Unlock()
	mu.Lock()
	showing = false
	mu.Unlock()

	// Another call is turning the service on or off: Locked does not wait
	// for it, and leaves the wait to the next look.
	d.comp.mu.Lock()
	done := make(chan error, 1)
	go func() {
		locked, err := d.Locked(ctx)
		if err == nil && locked {
			err = errors.New("the phone reads as locked")
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			d.comp.mu.Unlock()
			t.Fatalf("Locked: %v", err)
		}
	case <-time.After(5 * time.Second):
		d.comp.mu.Unlock()
		t.Fatal("Locked waited for the companion's lock")
	}
	held := d.comp.retryAt
	d.comp.mu.Unlock()
	if !held.After(time.Now()) {
		t.Error("the wait ended without the companion's lock")
	}

	look(false)
	if at, err := wait(); !at.IsZero() || err != nil || d.comp.notUnlocked.Load() {
		t.Errorf("the wait went on once the phone was seen unlocked: retryAt=%v failed=%v", at, err)
	}

	// The wait after another failure is not the first unlock's: it stays.
	other := &driver.CompanionStartError{Reason: driver.CompanionStartUIAutomation, Detail: "x"}
	d.comp.mu.Lock()
	d.comp.failed = other
	d.companionUnusableLocked(companionFailRetry, "x")
	d.comp.mu.Unlock()
	look(false)
	if at, err := wait(); err != other || !at.After(time.Now()) {
		t.Errorf("another failure's wait ended: retryAt=%v failed=%v", at, err)
	}
}

func TestLastChangeByDisplay(t *testing.T) {
	var k companionLink
	k.live = true
	k.lastAt = map[int]time.Time{}
	t0 := time.Unix(1000, 0)
	k.lastAt[0] = t0
	k.lastAt[23] = t0.Add(2 * time.Second)
	if last, live := k.lastChange(0); !live || !last.Equal(t0) {
		t.Errorf("main display = %v, %v", last, live)
	}
	if last, _ := k.lastChange(23); !last.Equal(t0.Add(2 * time.Second)) {
		t.Errorf("display 23 = %v", last)
	}
	// An event whose display is not known counts for every display.
	k.lastAt[-1] = t0.Add(5 * time.Second)
	for _, d := range []int{0, 23, 99} {
		if last, _ := k.lastChange(d); !last.Equal(t0.Add(5 * time.Second)) {
			t.Errorf("display %d after an unknown one = %v", d, last)
		}
	}
}
