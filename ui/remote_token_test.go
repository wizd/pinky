package ui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	mg "github.com/egoist/mygo/ui"

	"github.com/DIYgod/pinky/cmd/pinky/locales"
	"github.com/DIYgod/pinky/ui/fakeapi"
)

// TestRemoteAgentsNewToken makes a new agent token in Settings › Agents ›
// Remote agents: the button asks first, and Cancel, Escape and Enter make
// none, as Cancel is the default; once the person clicks Make new token,
// the button waits until Pinky has made one, and then the token row and
// the Claude Code command show and copy the new token. A failure says so
// and keeps the token. Without NewAgentToken there is no button.
func TestRemoteAgentsNewToken(t *testing.T) {
	ta := newTestApp(t, fakeapi.OnePhone)
	ta.opt.AgentToken = "old-agent-token"
	ta.settings.RemoteAgents = true
	ta.sync()
	ta.page, ta.set.sec = pageSettings, secAgents
	tt := mg.NewTester(ta.view, 1280, 1000)
	tt.Frame()
	if _, ok := tt.Find("Make a new agent token"); ok {
		t.Fatalf("New token without NewAgentToken: %q", tt.Texts())
	}

	var mu sync.Mutex
	var calls int
	var fail error
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	// Counted as it is called, before it waits for release.
	ta.opt.NewAgentToken = func() (string, error) {
		mu.Lock()
		calls++
		n, err := calls, fail
		mu.Unlock()
		<-release
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("new-agent-token-%d", n), nil
	}
	called := func() int {
		mu.Lock()
		defer mu.Unlock()
		return calls
	}
	ask := func() {
		t.Helper()
		tt.Frame()
		if err := clickInView(tt, "Make a new agent token"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}
	confirm := func() { // the alert's Make new token, which Enter is not
		t.Helper()
		if err := tt.Click("Make new token"); err != nil {
			t.Fatalf("%v: %q", err, tt.Texts())
		}
		tt.Frame()
	}
	copied := func(label string) string {
		t.Helper()
		if err := clickInView(tt, label); err != nil {
			t.Fatal(err)
		}
		return tt.Clipboard()
	}

	ask()
	mustHave(t, tt, "Make a new agent token?", "Agents that connect over HTTP with the current token are disconnected",
		"Agents that start Pinky on this computer read the new token by themselves.")
	if err := tt.Click("Cancel"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if ta.remote.asking || ta.remote.renewing || hasText(tt, "Make a new agent token?") {
		t.Fatalf("Cancel: asking %v, renewing %v", ta.remote.asking, ta.remote.renewing)
	}

	// Escape closes the alert, and so does Enter, which clicks Cancel: the
	// old token would stop working at once.
	for _, k := range []struct {
		name string
		key  mg.Key
	}{{"Escape", mg.KeyEscape}, {"Enter", mg.KeyEnter}} {
		ask()
		if !ta.remote.asking {
			t.Fatalf("New token did not ask: %q", tt.Texts())
		}
		tt.Key(0, k.key)
		tt.Frame()
		if ta.remote.asking || ta.remote.renewing || called() != 0 || hasText(tt, "Make a new agent token?") {
			t.Fatalf("%s: asking %v, renewing %v, NewAgentToken called %d times", k.name, ta.remote.asking, ta.remote.renewing, called())
		}
	}

	ask()
	confirm()
	if !ta.remote.renewing {
		t.Fatal("confirming made no new token")
	}
	tt.Click("Make a new agent token") // disabled while Pinky makes one: an error, or nothing
	tt.Frame()
	if ta.remote.asking {
		t.Error("New token asked again while Pinky made one")
		ta.remote.asking = false
	}
	release <- struct{}{}
	ta.waitFor(t, "the new token", func() bool { return !ta.remote.renewing })
	if n := called(); n != 1 {
		t.Fatalf("NewAgentToken called %d times", n)
	}
	made := "New token made. Copy it again for agents that connect over HTTP."
	if !slices.Equal(ta.toasts, []string{made}) {
		t.Errorf("toasts %q, want %q", ta.toasts, made)
	}
	tt.Frame()
	mustHave(t, tt, made)
	if err := clickInView(tt, "Show the agent token"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasText(tt, "new-agent-token-1") || hasText(tt, "old-agent-token") {
		t.Errorf("the token row after a new token: %q", tt.Texts())
	}
	if got := copied("Copy the agent token"); got != "new-agent-token-1" {
		t.Errorf("Copy copied %q, want the new token", got)
	}
	want := `claude mcp add --transport http pinky http://127.0.0.1:7465/mcp --header "Authorization: Bearer new-agent-token-1"`
	if got := copied("Copy the command"); got != want {
		t.Errorf("copied %q, want %q", got, want)
	}

	// A failure says why, and the token stays.
	mu.Lock()
	fail = errors.New("rename agent-token: permission denied")
	mu.Unlock()
	ta.toasts = nil
	ask()
	confirm()
	if !ta.remote.renewing {
		t.Fatal("confirming again made no new token")
	}
	release <- struct{}{}
	ta.waitFor(t, "the failure", func() bool { return !ta.remote.renewing })
	failed := "Couldn't make a new agent token: rename agent-token: permission denied"
	if !slices.Equal(ta.toasts, []string{failed}) {
		t.Errorf("toasts %q, want %q", ta.toasts, failed)
	}
	tt.Frame()
	mustHave(t, tt, failed)
	if got := copied("Copy the agent token"); got != "new-agent-token-1" {
		t.Errorf("after a failure, Copy copied %q", got)
	}
}

// The Agent token row and the row of a long public URL keep their words
// readable in each language, from the smallest window up, with the token
// shown or hidden: the token or URL and their buttons go under the words
// where both do not fit on one line.
func TestRemoteAgentsRowsFit(t *testing.T) {
	ta := newTestApp(t, fakeapi.OnePhone)
	ta.opt.AgentToken = strings.Repeat("0123456789abcdef", 4)
	ta.opt.NewAgentToken = func() (string, error) { return "", errors.New("not in this test") }
	ta.opt.RemoteTailnet = func(context.Context, string) RemoteTailnet {
		return RemoteTailnet{Name: "someones-macbook-pro.tail1234.ts.net", URL: "https://someones-macbook-pro.tail1234.ts.net/mcp",
			Funnel: true, FunnelOff: "tailscale funnel --https=443 off"}
	}
	ta.settings.RemoteAgents = true
	ta.sync()
	ta.page, ta.set.sec = pageSettings, secAgents
	read := mg.NewTester(ta.view, 1280, 1000)
	ta.waitFor(t, "Tailscale read", func() bool { read.Frame(); return ta.remote.tn.URL != "" })
	for _, lang := range testLanguages() {
		inLanguage(t, lang)
		// The smallest window and the one Pinky opens with, as wide and
		// tall enough to show everything, to tell what a whole element
		// measures.
		for _, width := range []int{960, 1280} {
			for _, shown := range []bool{false, true} {
				ta.remote.showToken = shown
				tt := mg.NewTester(ta.view, width, 4000)
				tt.SetLocale(lang)
				tt.Frame()
				what := fmt.Sprintf("%s, %d wide, token shown %v", lang, width, shown)
				title, ok := tt.Find(locales.RemoteToken())
				// "URL" in every language: a title on one line. A line of
				// Chinese or Japanese is taller than one of Latin letters
				// (22 against 17 with Noto Sans CJK on Linux), so a title
				// wraps only when it is more than a line and a half high.
				line, ok2 := tt.Find(locales.RemoteURLTitle())
				b, ok3 := tt.Find(locales.RemoteNewTokenLabel())
				if !ok || !ok2 || !ok3 || title.H == 0 || line.H == 0 || b.W == 0 {
					t.Fatalf("%s: no token row: %q", what, tt.Texts())
				}
				if title.H > line.H*1.5 {
					t.Errorf("%s: the title %q wraps (%v high, one line is %v)", what, locales.RemoteToken(), title.H, line.H)
				}
				if b.X+b.W > float32(width) {
					t.Errorf("%s: New token ends at %v, past the window", what, b.X+b.W)
				}
				public, ok := tt.Find(locales.RemoteFunnelURL())
				cp, ok2 := tt.Find(locales.RemoteCopyPublicURL())
				if !ok || !ok2 || public.H == 0 || cp.W == 0 {
					t.Fatalf("%s: no public URL row: %q", what, tt.Texts())
				}
				if public.H > line.H*1.5 {
					t.Errorf("%s: the title %q wraps (%v high, one line is %v)", what, locales.RemoteFunnelURL(), public.H, line.H)
				}
				if cp.X+cp.W > float32(width) {
					t.Errorf("%s: Copy the public url ends at %v, past the window", what, cp.X+cp.W)
				}
			}
		}
	}
}
