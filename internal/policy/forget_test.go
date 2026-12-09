package policy

import (
	"strings"
	"testing"

	"github.com/DIYgod/pinky/internal/screen"
)

// TestForgetDevice: a removed phone loses its read-only switch, from the
// device card and from the rules file, and the other phones keep theirs.
func TestForgetDevice(t *testing.T) {
	e, rules, _ := loadIn(t)
	handEdit(t, rules, "preset: 2\nmask_codes: true\nread_only_devices: [phone-9, phone-7]\n")
	e.Refresh()
	if err := e.SetReadOnly("phone-3", true); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"phone-9", "phone-7", "phone-3"} {
		if !e.ReadOnly(id) {
			t.Fatalf("%s is not read-only to start with", id)
		}
	}
	if err := e.ForgetDevice("phone-9"); err != nil {
		t.Fatal(err)
	}
	if err := e.ForgetDevice("phone-3"); err != nil {
		t.Fatal(err)
	}
	if e.ReadOnly("phone-9") || e.ReadOnly("phone-3") {
		t.Fatal("a removed phone stayed read-only")
	}
	if !e.ReadOnly("phone-7") {
		t.Fatal("another phone lost its read-only switch")
	}
	fileHas(t, rules, "ForgetDevice", "- phone-7", "mask_codes: true")
	if data := readFile(t, rules); strings.Contains(data, "phone-9") {
		t.Fatalf("rules.yaml still names the removed phone:\n%s", data)
	}

	// A phone the file does not name leaves the file alone.
	before := readFile(t, rules)
	if err := e.ForgetDevice("phone-1"); err != nil {
		t.Fatal(err)
	}
	if readFile(t, rules) != before {
		t.Fatalf("forgetting a phone the file does not name rewrote it:\n%s", readFile(t, rules))
	}

	// Read-only mode for every phone is not the removed phone's to change.
	if err := e.SetReadOnly("", true); err != nil {
		t.Fatal(err)
	}
	if err := e.ForgetDevice("phone-7"); err != nil {
		t.Fatal(err)
	}
	if !e.ReadOnly("phone-7") {
		t.Fatal("ForgetDevice turned off read-only mode for every phone")
	}
}

// TestForgetAgent: a removed agent's Always allow answers go, from memory
// and from the rules file, and the other agents keep theirs.
func TestForgetAgent(t *testing.T) {
	e, rules, apps := loadIn(t)
	if err := e.SetPreset(PresetPayments); err != nil {
		t.Fatal(err)
	}
	app := screen.App{ID: "dev.pinky.crashtest", Name: "Crash Test"}
	for _, g := range []Grant{
		{Rule: RulePhoneSettings, Agent: "Codex (remote)", Device: "pixel", DeviceName: "Pixel 9"},
		{Rule: RuleAppLogs, Agent: "Codex (remote)", Device: "pixel", DeviceName: "Pixel 9", App: app},
		{Rule: RulePhoneSettings, Agent: "Claude Code", Device: "pixel", DeviceName: "Pixel 9"},
	} {
		if _, err := e.KeepStanding(g); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.ForgetAgent("Codex (remote)"); err != nil {
		t.Fatal(err)
	}
	check := func(e *Engine, when string) {
		t.Helper()
		if e.Standing(Grant{Rule: RulePhoneSettings, Agent: "Codex (remote)", Device: "pixel"}) ||
			e.Standing(Grant{Rule: RuleAppLogs, Agent: "Codex (remote)", Device: "pixel", App: app}) {
			t.Errorf("%s: the removed agent kept an Always allow", when)
		}
		if !e.Standing(Grant{Rule: RulePhoneSettings, Agent: "Claude Code", Device: "pixel"}) {
			t.Errorf("%s: another agent lost its Always allow", when)
		}
	}
	check(e, "forgotten")
	if data := readFile(t, rules); strings.Contains(data, "Codex") || !strings.Contains(data, "agent: Claude Code") {
		t.Fatalf("rules.yaml after ForgetAgent:\n%s", data)
	}
	e2, err := Load(rules, apps)
	if err != nil {
		t.Fatal(err)
	}
	check(e2, "read back")

	// An agent the file does not name leaves the file alone.
	before := readFile(t, rules)
	for _, name := range []string{"Codex (remote)", "nobody", ""} {
		if err := e.ForgetAgent(name); err != nil {
			t.Fatalf("ForgetAgent(%q): %v", name, err)
		}
	}
	if readFile(t, rules) != before {
		t.Fatalf("forgetting an agent the file does not name rewrote it:\n%s", readFile(t, rules))
	}
}
