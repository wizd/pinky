package ios

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/danielpaulus/go-ios/ios/ostrace"
)

// A cut at a byte count must not land inside a character: log lines, crash
// summaries and the phone's replies are not all ASCII, and half a character
// is what the agent then reads.
func TestACutTextKeepsWholeCharacters(t *testing.T) {
	zh := strings.Repeat("中", 6000)

	l := entryLine(ostrace.LogEntry{Message: zh})
	if !utf8.ValidString(l.Text) {
		t.Errorf("a log line cut at %d bytes ends in half a character: %q", logTextMax, lastBytes(l.Text))
	}
	if len(l.Text) > logTextMax+len("…") {
		t.Errorf("a log line kept %d bytes, more than %d", len(l.Text), logTextMax)
	}

	if s := oneLine("a"+strings.Repeat("中", 200), crashSummaryMax); !utf8.ValidString(s) {
		t.Errorf("a crash summary cut at %d bytes ends in half a character: %q", crashSummaryMax, lastBytes(s))
	}

	if r := shortReply(map[string]any{"k": strings.Repeat("中", 300)}); !utf8.ValidString(r) {
		t.Errorf("a reply cut at 400 bytes ends in half a character: %q", lastBytes(r))
	}

	// ASCII is cut where it was, and text that fits is left alone.
	if got, want := oneLine(strings.Repeat("x", 400), 300), strings.Repeat("x", 300)+"…"; got != want {
		t.Errorf("an ASCII summary is cut as %q, not %q", got, want)
	}
	if got, want := oneLine(strings.Repeat("x", 300), 300), strings.Repeat("x", 300); got != want {
		t.Errorf("a summary that fits is cut as %q, not %q", got, want)
	}
}

// lastBytes is the end of s, for a failure message.
func lastBytes(s string) string {
	if len(s) < 16 {
		return s
	}
	return s[len(s)-16:]
}

// Crash reports, Simulator and Xcode errors and values in the log are cut on
// a character too, wherever in a three-byte one the cut falls.
func TestCrashReportsAndErrorsKeepWholeCharacters(t *testing.T) {
	const head = `{"bundleID":"dev.pinky.example","bug_type":"109","timestamp":"2026-11-09 10:00:00 +0800"}` + "\n"
	for _, pad := range []string{"", "a", "ab"} {
		zh := func(n int) string { return pad + strings.Repeat("中", n) }
		r, ok := parseIPS([]byte(head+zh(crashTextMax/3+1)), exampleBundle)
		if !ok {
			t.Fatal("the crash report is not read")
		}
		for what, s := range map[string]string{
			"a crash report":     r.Text,
			"a Simulator error":  simctlMessage(zh(200)),
			"an Xcode error":     xcodeErrors("error: " + zh(300)),
			"a value in the log": shortValue(zh(30)),
		} {
			if !utf8.ValidString(s) {
				t.Errorf("%s cut short ends in half a character: %q", what, lastBytes(s))
			}
		}
	}

	// ASCII is cut where it was.
	x := strings.Repeat("x", crashTextMax+1)
	if r, _ := parseIPS([]byte(head+x), exampleBundle); r.Text != x[:crashTextMax]+"\n…" {
		t.Errorf("an ASCII crash report is cut at %d bytes, not %d", strings.LastIndex(r.Text, "\n…"), crashTextMax)
	}
}
