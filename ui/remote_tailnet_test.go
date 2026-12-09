package ui

import (
	"context"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"testing"

	mg "github.com/egoist/mygo/ui"

	"github.com/DIYgod/pinky/cmd/pinky/locales"
	"github.com/DIYgod/pinky/ui/fakeapi"
)

// remoteTailnetApp is Settings › Agents with remote agents on and a fake
// Tailscale that says what tn holds.
func remoteTailnetApp(t *testing.T) (*testApp, *mg.Tester, func(RemoteTailnet)) {
	t.Helper()
	ta := newTestApp(t, fakeapi.OnePhone)
	ta.opt.AgentToken = "tok-5ecret"
	ta.opt.NewAgentToken = func() (string, error) { return "new-agent-token", nil }
	var mu sync.Mutex
	var tn RemoteTailnet
	var addrs []string
	ta.opt.RemoteTailnet = func(_ context.Context, addr string) RemoteTailnet {
		mu.Lock()
		defer mu.Unlock()
		addrs = append(addrs, addr)
		return tn
	}
	ta.settings.RemoteAgents = true
	ta.sync()
	ta.page, ta.set.sec = pageSettings, secAgents
	tt := mg.NewTester(ta.view, 1280, 1000)
	set := func(v RemoteTailnet) {
		mu.Lock()
		tn = v
		mu.Unlock()
		ta.remote.tnAt = ta.remote.tnAt.AddDate(-1, 0, 0) // read again at the next frame
	}
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, a := range addrs {
			if a != DefaultRemoteAddr {
				t.Errorf("Tailscale read for %q, want %q", a, DefaultRemoteAddr)
			}
		}
	})
	return ta, tt, set
}

// Remote agents shows nothing about the tailnet without Tailscale; the
// command that serves Pinky on the tailnet while Tailscale is connected
// but does not serve it; and the tailnet URL once it does.
func TestRemoteAgentsTailnet(t *testing.T) {
	ta, tt, set := remoteTailnetApp(t)
	tt.Frame()
	ta.waitFor(t, "Tailscale read", func() bool { tt.Frame(); return !ta.remote.tnAt.IsZero() })
	if hasText(tt, "Agents on your tailnet") || hasText(tt, "Tailnet URL") {
		t.Fatalf("the tailnet shows without Tailscale: %q", tt.Texts())
	}

	set(RemoteTailnet{Name: "macbook.tail1234.ts.net"})
	ta.waitFor(t, "the serve command", func() bool { tt.Frame(); return hasText(tt, "Agents on your tailnet") })
	if !hasText(tt, "Command to serve Pinky on your tailnet") || !hasText(tt, "https://macbook.tail1234.ts.net/mcp") || hasText(tt, "Tailnet URL") {
		t.Errorf("the serve command: %q", tt.Texts())
	}

	set(RemoteTailnet{Name: "macbook.tail1234.ts.net", URL: "https://macbook.tail1234.ts.net/mcp"})
	ta.waitFor(t, "the tailnet URL", func() bool { tt.Frame(); return hasText(tt, "Tailnet URL") })
	if hasText(tt, "Agents on your tailnet") || hasText(tt, "Command to serve Pinky on your tailnet") {
		t.Errorf("the serve command stays once Tailscale serves Pinky: %q", tt.Texts())
	}
	if err := tt.Click("Copy the tailnet url"); err != nil {
		t.Fatal(err)
	}
	if got := tt.Clipboard(); got != "https://macbook.tail1234.ts.net/mcp" {
		t.Errorf("copied %q", got)
	}
}

// Remote agents marks the URL Tailscale Funnel gives to the internet as
// public, warns that only the agent token keeps anyone out, and gives the
// command that turns Funnel off, never one that turns it on. With Funnel
// on from a command running in a terminal, it says to stop that command.
func TestRemoteAgentsFunnel(t *testing.T) {
	ta, _, set := remoteTailnetApp(t)
	tt := mg.NewTester(ta.view, 1280, 4000) // all of Remote agents at once
	const url = "https://macbook.tail1234.ts.net/mcp"
	notShown := func(state string, texts ...string) {
		t.Helper()
		for _, s := range texts {
			if hasText(tt, s) {
				t.Errorf("%s: %q shows: %q", state, s, tt.Texts())
			}
		}
	}

	set(RemoteTailnet{Name: "macbook.tail1234.ts.net", URL: url, Funnel: true, FunnelOff: "tailscale funnel --https=443 off"})
	ta.waitFor(t, "the public URL", func() bool { tt.Frame(); return hasText(tt, "Public URL (Tailscale Funnel)") })
	mustHave(t, tt, "Tailscale Funnel serves Pinky here to the whole internet",
		"Anyone on the internet can reach Pinky at this address, and only the agent token keeps them out.",
		"click New token", "Turn off Tailscale Funnel", "Command to turn off Tailscale Funnel for Pinky")
	notShown("Funnel on", "Tailnet URL", "Agents on your tailnet", "Command to serve Pinky on your tailnet", "--bg")
	if err := tt.Click("Copy the public url"); err != nil {
		t.Fatal(err)
	}
	if got := tt.Clipboard(); got != url {
		t.Errorf("copied %q, want the public URL", got)
	}
	// The off command's Copy button ends the row of its title and hint,
	// over the command.
	title, ok1 := tt.Find("Turn off Tailscale Funnel")
	hint, ok2 := tt.Find(locales.RemoteFunnelOffHint())
	cmd, ok3 := tt.Find("Command to turn off Tailscale Funnel for Pinky")
	if !ok1 || !ok2 || !ok3 || cmd.W == 0 || hint.H == 0 {
		t.Fatalf("the off command: %v %v %v", title, hint, cmd)
	}
	tt.ClickAt(cmd.X+cmd.W-14, (title.Y+hint.Y+hint.H)/2)
	tt.Frame()
	if got := tt.Clipboard(); got != "tailscale funnel --https=443 off" {
		t.Errorf("copied %q, want the command that turns Funnel off", got)
	}

	// Funnel from `tailscale funnel 7465` running in a terminal.
	set(RemoteTailnet{Name: "macbook.tail1234.ts.net", URL: url, Funnel: true})
	ta.waitFor(t, "where Funnel runs", func() bool { tt.Frame(); return hasText(tt, "A tailscale funnel command running in a terminal") })
	mustHave(t, tt, "Public URL (Tailscale Funnel)", "Anyone on the internet can reach Pinky", "Turn off Tailscale Funnel")
	notShown("Funnel in a terminal", "Command to turn off Tailscale Funnel for Pinky", "Tailnet URL", "Command to serve Pinky on your tailnet")

	// Funnel off: the tailnet URL again.
	set(RemoteTailnet{Name: "macbook.tail1234.ts.net", URL: url})
	ta.waitFor(t, "the tailnet URL", func() bool { tt.Frame(); return hasText(tt, "Tailnet URL") })
	notShown("Funnel off", "Public URL", "Anyone on the internet", "Turn off Tailscale Funnel", "A tailscale funnel command")
}

func TestServeCommand(t *testing.T) {
	for addr, want := range map[string]string{
		"127.0.0.1:7465":   "tailscale serve --bg 7465",
		"localhost:7466":   "tailscale serve --bg 7466",
		"[::1]:7465":       "tailscale serve --bg 7465",
		"0.0.0.0:7465":     "tailscale serve --bg 7465",
		":7465":            "tailscale serve --bg 7465",
		"192.168.1.5:7465": "tailscale serve --bg http://192.168.1.5:7465",
		"100.101.2.3:7465": "tailscale serve --bg http://100.101.2.3:7465",
		"not an address":   "",
	} {
		if got := serveCommand(addr); got != want {
			t.Errorf("%s: %q, want %q", addr, got, want)
		}
	}
}

// TestRemoteAgentsTailnetScreenshots draws Remote agents with the serve
// command, with the tailnet URL, and with the public URL of Tailscale
// Funnel (turned on with --bg, and from a terminal), in light and dark, in
// each of the app's languages, into $PINKY_SCREENSHOTS, for the notes.
func TestRemoteAgentsTailnetScreenshots(t *testing.T) {
	dir := os.Getenv("PINKY_SCREENSHOTS")
	if dir == "" {
		t.Skip("set PINKY_SCREENSHOTS to a folder to write the screenshots")
	}
	ta, tt, set := remoteTailnetApp(t)
	shoot := func(name string) {
		t.Helper()
		for _, dark := range []bool{false, true} {
			st := mg.NewTester(ta.view, 1280, 1300)
			st.SetScale(2)
			st.SetDark(dark)
			st.Frame()
			st.Frame()
			file := name + "-light.png"
			if dark {
				file = name + "-dark.png"
			}
			f, err := os.Create(filepath.Join(dir, file))
			if err != nil {
				t.Fatal(err)
			}
			if err := png.Encode(f, st.Image()); err != nil {
				t.Fatal(err)
			}
			f.Close()
		}
	}
	for _, lang := range testLanguages() {
		inLanguage(t, lang, tt)
		set(RemoteTailnet{Name: "macbook.tail1234.ts.net"})
		ta.waitFor(t, "the serve command", func() bool { tt.Frame(); return ta.remote.tn.Name != "" && ta.remote.tn.URL == "" })
		shoot("remote-tailnet-serve-" + lang)
		set(RemoteTailnet{Name: "macbook.tail1234.ts.net", URL: "https://macbook.tail1234.ts.net/mcp"})
		ta.waitFor(t, "the tailnet URL", func() bool { tt.Frame(); return ta.remote.tn.URL != "" })
		shoot("remote-tailnet-url-" + lang)
		set(RemoteTailnet{Name: "macbook.tail1234.ts.net", URL: "https://macbook.tail1234.ts.net/mcp", Funnel: true, FunnelOff: "tailscale funnel --https=443 off"})
		ta.waitFor(t, "the public URL", func() bool { tt.Frame(); return ta.remote.tn.FunnelOff != "" })
		shoot("remote-tailnet-funnel-" + lang)
		set(RemoteTailnet{Name: "macbook.tail1234.ts.net", URL: "https://macbook.tail1234.ts.net/mcp", Funnel: true})
		ta.waitFor(t, "Funnel in a terminal", func() bool { tt.Frame(); return ta.remote.tn.Funnel && ta.remote.tn.FunnelOff == "" })
		shoot("remote-tailnet-funnel-terminal-" + lang)
	}
}
