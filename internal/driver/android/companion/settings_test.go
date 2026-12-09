package companion

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
)

const mika = "com.wangzan101.mika/.a11y.MikaAccessibilityService"

func enableDisable(t *testing.T, p *fakePhone) *Client {
	t.Helper()
	c := New(p)
	t.Cleanup(func() { c.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Enable(ctx); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	if !p.on() {
		t.Fatal("service not listed after Enable")
	}
	return c
}

func TestEnableDisableUnset(t *testing.T) {
	p := newFakePhone(t)
	c := enableDisable(t, p)
	if got := p.settings[settingKey]; got != Release.Component() {
		t.Errorf("during the task: %q, want %q", got, Release.Component())
	}
	if err := c.Disable(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v, ok := p.settings[settingKey]; ok {
		t.Errorf("setting should be deleted again, is %q", v)
	}
	if !slices.Contains(p.shell, "settings delete secure "+settingKey) {
		t.Errorf("shell: %q", p.shell)
	}
}

func TestEnableKeepsOtherServices(t *testing.T) {
	p := newFakePhone(t)
	p.settings[settingKey] = mika
	c := enableDisable(t, p)
	if got, want := p.settings[settingKey], mika+":"+Release.Component(); got != want {
		t.Errorf("during the task: %q, want %q", got, want)
	}
	if err := c.Disable(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := p.settings[settingKey]; got != mika {
		t.Errorf("after: %q, want %q", got, mika)
	}
}

func TestEnableLeavesUserEnabledService(t *testing.T) {
	p := newFakePhone(t)
	p.settings[settingKey] = Release.Package + "/" + ServiceClass // full form, written by hand
	c := enableDisable(t, p)
	puts := func() int {
		n, d := p.writes()
		return n + d
	}
	if puts() != 0 {
		t.Errorf("Enable wrote the setting although the service was on: %q", p.shell)
	}
	if err := c.Disable(context.Background()); err != nil {
		t.Fatal(err)
	}
	if puts() != 0 || !p.on() {
		t.Errorf("Disable turned off a service it did not turn on: %q", p.shell)
	}
}

func TestDisableKeepsChangesMadeDuringTheTask(t *testing.T) {
	p := newFakePhone(t)
	p.settings[settingKey] = mika
	c := enableDisable(t, p)
	// The person turns on TalkBack while the task runs.
	talkback := "com.google.android.marvin.talkback/.TalkBackService"
	p.settings[settingKey] += ":" + talkback
	if err := c.Disable(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, want := p.settings[settingKey], mika+":"+talkback; got != want {
		t.Errorf("after: %q, want %q", got, want)
	}
}

func TestDisableRestoresExactTextAfterRewrite(t *testing.T) {
	p := newFakePhone(t)
	other := "com.example/com.example.a11y.Service"
	p.settings[settingKey] = mika + ":" + other
	// Android rewrites the list in short form and its own order.
	p.rewrite = func(v string) string {
		parts := parseServices(v)
		for i, s := range parts {
			parts[i] = strings.Replace(s, "com.example/com.example.", "com.example/.", 1)
		}
		slices.Reverse(parts)
		return strings.Join(parts, ":")
	}
	c := enableDisable(t, p)
	p.rewrite = nil
	if err := c.Disable(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, want := p.settings[settingKey], mika+":"+other; got != want {
		t.Errorf("after: %q, want the original %q", got, want)
	}
}

func TestDisableAfterServiceTurnedItselfOff(t *testing.T) {
	p := newFakePhone(t)
	c := enableDisable(t, p)
	// disableSelf() persists the list without Pinky: an empty string.
	p.settings[settingKey] = ""
	if err := c.Disable(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v, ok := p.settings[settingKey]; ok {
		t.Errorf("setting should be back to unset, is %q", v)
	}
}

func TestForceDisable(t *testing.T) {
	p := newFakePhone(t)
	p.settings[settingKey] = mika + ":" + Release.Component()
	c := New(p)
	defer c.Close()
	if err := c.ForceDisable(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := p.settings[settingKey]; got != mika {
		t.Errorf("after: %q", got)
	}
	p.settings[settingKey] = Release.Component()
	if err := c.ForceDisable(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := p.settings[settingKey]; ok {
		t.Error("key should be deleted when nothing is left")
	}
}

func TestEnableTimesOutWhenServiceNeverStarts(t *testing.T) {
	p := newFakePhone(t)
	p.deaf = true // the setting takes, and the service never answers
	c := New(p)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	if err := c.Enable(ctx); err == nil {
		t.Fatal("Enable should fail when the service never answers")
	}
	// Enable restored the setting by itself.
	if _, ok := p.settings[settingKey]; ok {
		t.Errorf("setting left behind: %q", p.settings[settingKey])
	}
	if err := c.Disable(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// ignoredChange checks that err says the phone did not keep the change,
// and that it came at once: startWait is 10 s, the caller's wait 5.
func ignoredChange(t *testing.T, what string, err error, took time.Duration) {
	t.Helper()
	var se *driver.CompanionStartError
	if !errors.As(err, &se) || se.Reason != driver.CompanionStartSettingIgnored {
		t.Fatalf("%s = %v, want a CompanionStartError for a change the phone did not keep", what, err)
	}
	if took > 2*time.Second {
		t.Errorf("%s took %v: it waited for a service that cannot come on", what, took)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("%s: the error wraps context.DeadlineExceeded: %v", what, err)
	}
	for _, want := range []string{"did not keep Pinky's entry", "by hand"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s: no %q in %q", what, want, err)
		}
	}
	// The person's other accessibility services are theirs to tell.
	if strings.Contains(err.Error(), "mika") {
		t.Errorf("%s: the error names another service: %q", what, err)
	}
}

// writes counts the shell's settings put and delete commands.
func (p *fakePhone) writes() (puts, deletes int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, cmd := range p.shell {
		switch {
		case strings.HasPrefix(cmd, "settings put"):
			puts++
		case strings.HasPrefix(cmd, "settings delete"):
			deletes++
		}
	}
	return puts, deletes
}

// A phone that takes the change without an error and keeps nothing of it
// (vivo's OriginOS 6, issue #94): Enable says so at once instead of waiting
// 10 seconds for a service that cannot come on, and writes nothing more.
func TestEnableOnAPhoneThatIgnoresTheChange(t *testing.T) {
	for _, before := range []string{"", mika} {
		p := newFakePhone(t)
		if before != "" {
			p.settings[settingKey] = before
		}
		p.ignoreWrites = true
		c := New(p)
		defer c.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		start := time.Now()
		err := c.Enable(ctx)
		ignoredChange(t, "Enable", err, time.Since(start))
		if got, ok := p.settings[settingKey]; got != before || ok != (before != "") {
			t.Errorf("setting = %q (set: %v), want %q", got, ok, before)
		}
		if puts, deletes := p.writes(); puts != 1 || deletes != 0 {
			t.Errorf("%d puts and %d deletes, want the one put: %q", puts, deletes, p.shell)
		}
		if slices.ContainsFunc(p.shell, func(s string) bool { return strings.HasPrefix(s, "echo "+probeMark) }) {
			t.Errorf("probed the service: %q", p.shell)
		}
		if c.EnabledForTask() {
			t.Error("EnabledForTask after a change the phone did not keep")
		}
		// The next try writes again: the phone may take it by then.
		p.mu.Lock()
		p.ignoreWrites = false
		p.mu.Unlock()
		if err := c.Enable(ctx); err != nil {
			t.Fatalf("Enable once the phone takes the change: %v", err)
		}
		if err := c.Disable(ctx); err != nil {
			t.Fatal(err)
		}
		if got, ok := p.settings[settingKey]; got != before || ok != (before != "") {
			t.Errorf("after Disable: setting = %q (set: %v), want %q", got, ok, before)
		}
	}
}

// Android stores the list without Pinky's entry: the same at once, and
// Enable puts the setting back as it was.
func TestEnableWhenThePhoneDropsTheEntry(t *testing.T) {
	p := newFakePhone(t)
	p.rewrite = func(v string) string { return strings.ReplaceAll(v, Release.Component(), "") }
	c := New(p)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	err := c.Enable(ctx)
	ignoredChange(t, "Enable", err, time.Since(start))
	if _, ok := p.settings[settingKey]; ok {
		t.Errorf("setting left behind: %q", p.settings[settingKey])
	}
	if err := c.Disable(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestTurnOnOnAPhoneThatIgnoresTheChange(t *testing.T) {
	p := newFakePhone(t)
	p.settings[settingKey] = mika
	p.ignoreWrites = true
	c := New(p)
	t.Cleanup(func() { c.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	err := c.TurnOn(ctx)
	ignoredChange(t, "TurnOn", err, time.Since(start))
	if got := p.settings[settingKey]; got != mika {
		t.Errorf("setting = %q, want %q", got, mika)
	}
	if req := p.lastRequest("config"); req != nil {
		t.Errorf("TurnOn configured a service that is not on: %v", req)
	}
}

// Before the first unlock after a reboot (Direct Boot, RUNNING_LOCKED),
// Android will not bind the companion service. Enable and TurnOn fail at
// once without touching enabled_accessibility_services or waiting 10 s
// (issue #287).
func TestEnableBeforeFirstUnlock(t *testing.T) {
	p := newFakePhone(t)
	p.settings[settingKey] = mika
	p.userLocked = true
	p.deaf = true
	c := New(p)
	t.Cleanup(func() { c.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	err := c.Enable(ctx)
	took := time.Since(start)
	var se *driver.CompanionStartError
	if !errors.As(err, &se) || se.Reason != driver.CompanionStartNotUnlocked {
		t.Fatalf("Enable = %v, want CompanionStartNotUnlocked", err)
	}
	if took > 2*time.Second {
		t.Errorf("Enable took %v before first unlock, want immediate failure", took)
	}
	if puts, deletes := p.writes(); puts != 0 || deletes != 0 {
		t.Errorf("Enable wrote settings (%d puts, %d deletes) before first unlock: %q", puts, deletes, p.shell)
	}
	if got := p.settings[settingKey]; got != mika {
		t.Errorf("setting = %q, want %q", got, mika)
	}
	if slices.ContainsFunc(p.shell, func(s string) bool { return strings.HasPrefix(s, "echo "+probeMark) }) {
		t.Errorf("probed the service before first unlock: %q", p.shell)
	}
	// Once unlocked, Enable proceeds normally.
	p.mu.Lock()
	p.userLocked = false
	p.deaf = false
	p.mu.Unlock()
	if err := c.Enable(ctx); err != nil {
		t.Fatalf("Enable after unlock: %v", err)
	}
	if err := c.Disable(ctx); err != nil {
		t.Fatal(err)
	}
}

// While the phone unlocks (RUNNING_UNLOCKING), lastState still names
// RUNNING_LOCKED: the first unlock has happened, and Enable goes ahead.
func TestEnableWhileUnlocking(t *testing.T) {
	p := newFakePhone(t)
	p.settings[settingKey] = mika
	p.userUnlocking = true
	c := New(p)
	t.Cleanup(func() { c.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Enable(ctx); err != nil {
		t.Fatalf("Enable while unlocking: %v", err)
	}
	if err := c.Disable(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestBootLocked(t *testing.T) {
	cases := []struct {
		out  string
		want bool
	}{
		{"[UserState: id=0, state=RUNNING_LOCKED, lastState=BOOTING, switching=false]\n", true},
		{"[UserState: id=0, state=BOOTING, lastState=BOOTING, switching=false]\n", true},
		// Unlocking: the PIN went in, and lastState still names the lock.
		{"[UserState: id=0, state=RUNNING_UNLOCKING, lastState=RUNNING_LOCKED, switching=false]\n", false},
		{"[UserState: id=0, state=RUNNING_UNLOCKED, lastState=RUNNING_UNLOCKING, switching=false]\n", false},
		{"[UserState: id=0, state=RUNNING_UNLOCKED, lastState=RUNNING_UNLOCKING, switching=false, tokenProvided=false]\n", false},
		// Without "state=", the word alone counts.
		{"RUNNING_LOCKED\n", true},
		{"RUNNING_UNLOCKED\n", false},
		{"User is not started: 0\n", false},
		{"", false},
	}
	for _, c := range cases {
		if got := BootLocked(c.out); got != c.want {
			t.Errorf("BootLocked(%q) = %v, want %v", c.out, got, c.want)
		}
	}
}

func TestTurnOnBeforeFirstUnlock(t *testing.T) {
	p := newFakePhone(t)
	p.settings[settingKey] = mika
	p.userLocked = true
	p.deaf = true
	c := New(p)
	t.Cleanup(func() { c.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	err := c.TurnOn(ctx)
	took := time.Since(start)
	var se *driver.CompanionStartError
	if !errors.As(err, &se) || se.Reason != driver.CompanionStartNotUnlocked {
		t.Fatalf("TurnOn = %v, want CompanionStartNotUnlocked", err)
	}
	if took > 2*time.Second {
		t.Errorf("TurnOn took %v before first unlock, want immediate failure", took)
	}
	if puts, deletes := p.writes(); puts != 0 || deletes != 0 {
		t.Errorf("TurnOn wrote settings (%d puts, %d deletes) before first unlock: %q", puts, deletes, p.shell)
	}
	if req := p.lastRequest("config"); req != nil {
		t.Errorf("TurnOn configured a service that is not on: %v", req)
	}
}

func TestComponentNames(t *testing.T) {
	for _, s := range []string{Release.Component(), Release.Package + "/" + ServiceClass} {
		if !New(nil).isOurs(s) {
			t.Errorf("isOurs(%q) = false", s)
		}
	}
	for _, s := range []string{mika, "app.pinky.companion/.Other", "app.pinky.companionx/.PinkyAccessibilityService", ""} {
		if New(nil).isOurs(s) {
			t.Errorf("isOurs(%q) = true", s)
		}
	}
	if got := parseServices(" a/.B : :c/d.E "); !slices.Equal(got, []string{"a/.B", "c/d.E"}) {
		t.Errorf("parseServices = %q", got)
	}
	if !sameComponents([]string{"a/.B", "c/c.D"}, []string{"c/.D", "a/a.B"}) {
		t.Error("sameComponents should ignore order and short forms")
	}
	if q := shellQuote("it's"); q != `'it'\''s'` {
		t.Errorf("shellQuote = %s", q)
	}
}

func TestTurnOnKeepsOtherServicesAndStaysOn(t *testing.T) {
	p := newFakePhone(t)
	p.settings[settingKey] = mika
	c := New(p)
	t.Cleanup(func() { c.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.TurnOn(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := p.settings[settingKey], mika+":"+Release.Component(); got != want {
		t.Errorf("after TurnOn: %q, want %q", got, want)
	}
	if err := c.Disable(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := p.settings[settingKey], mika+":"+Release.Component(); got != want {
		t.Errorf("Disable after TurnOn: %q, want it left on (%q)", got, want)
	}
	// Already on: TurnOn writes nothing.
	writes := len(p.shell)
	if err := c.TurnOn(ctx); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range p.shell[writes:] {
		if strings.HasPrefix(cmd, "settings put") {
			t.Errorf("TurnOn rewrote the setting: %q", cmd)
		}
	}
}

func TestKeepEnabledAfterEnable(t *testing.T) {
	p := newFakePhone(t)
	p.settings[settingKey] = mika
	task := enableDisable(t, p)
	if !task.EnabledForTask() {
		t.Fatal("EnabledForTask is false after Enable turned the service on")
	}
	// The person turns it on for good while the driver has it on.
	task.KeepEnabled()
	if task.EnabledForTask() {
		t.Error("EnabledForTask after KeepEnabled")
	}
	if err := task.Disable(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, want := p.settings[settingKey], mika+":"+Release.Component(); got != want {
		t.Errorf("after Disable: %q, want %q", got, want)
	}
}
