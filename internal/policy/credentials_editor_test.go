package policy

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/DIYgod/pinky/internal/screen"
)

// editorText is a configuration as an editor holds it: lines that name
// passcodes and codes, as a proxy app's server lines do, none a field name.
var editorText = strings.Repeat("[server_local]\nshadowsocks=example.com:443, method=aes-128-gcm, passcode=abc123, tag=Home\n# the verification code goes in the app\n", 40)

// TestCredentialFieldEditorText: an editor that labels itself with what it
// holds, as one on iOS does (GitHub issue #67: a 42,000 character
// configuration in Quantumult X on iOS 27.3), is judged by its hint and
// identifier, not by its text. A short label still names the field, and
// the system's mark still counts.
func TestCredentialFieldEditorText(t *testing.T) {
	oneLine := strings.Repeat("passcode=abc123 ", 10) // 160 characters on one line
	for _, c := range []struct {
		name string
		e    screen.Element
		want string
	}{
		{"many lines", screen.Element{Label: editorText}, ""},
		{"three short lines", screen.Element{Label: "a\npasscode=1\nb"}, ""},
		{"one long line", screen.Element{Label: oneLine}, ""},
		{"label and text", screen.Element{Label: "Config, " + editorText, Content: editorText}, ""},
		{"the hint names it", screen.Element{Label: editorText, Hint: "Passcode"}, SignName},
		{"the identifier names it", screen.Element{Label: editorText, ID: "otpInput"}, SignID},
		{"secure", screen.Element{Label: editorText, States: []string{screen.StatePassword}}, SignSecure},
		{"two lines name it", screen.Element{Label: "Verification code\n(6 digits)"}, SignName},
		{"a long name", screen.Element{Label: "Enter the 6-digit verification code we sent to your phone number ending in 1234"}, SignName},
	} {
		e := c.e
		e.Role = screen.RoleInput
		e.States = append(e.States, screen.StateEditable)
		if got := CredentialSign(&e); got != c.want {
			t.Errorf("%s: sign %q, want %q", c.name, got, c.want)
		}
	}
}

// TestCredentialRefusalSays: a refusal of the credentials rule says what
// made the field one, never the word that did.
func TestCredentialRefusalSays(t *testing.T) {
	dir := t.TempDir()
	e, err := Load(filepath.Join(dir, "rules.yaml"), filepath.Join(dir, "apps.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	app := screen.App{ID: "com.example.shop", Name: "Shop"}
	for _, c := range []struct {
		target screen.Element
		want   string
	}{
		{screen.Element{Label: "PIN", States: []string{screen.StatePassword}}, "marks this field as a secure one"},
		{screen.Element{Label: "Verification code"}, "by its name"},
		{screen.Element{Label: "12", Content: "12", ID: "com.example:id/et_verify_code"}, "by its identifier"},
	} {
		target := c.target
		target.Role = screen.RoleInput
		v := e.Evaluate(Input{Op: OpType, App: app, Text: "1", Target: &target})
		if v.Decision != Deny || v.Rule != RuleCredentials || !strings.Contains(v.Reason, c.want) {
			t.Errorf("%+v: %+v, want %q", c.target, v, c.want)
		}
	}
	editor := screen.Element{Role: screen.RoleInput, Label: editorText}
	if v := e.Evaluate(Input{Op: OpType, App: app, Text: "# a comment", Target: &editor}); v.Rule == RuleCredentials {
		t.Errorf("the editor: %+v", v)
	}
}
