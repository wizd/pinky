package tailnet

import (
	"context"
	"errors"
	"testing"
)

// serveJSON is the shape of `tailscale serve status --json` (1.104) after
// `tailscale serve --bg 7465`, with a folder on another port, and
// `tailscale serve --http 8080 3000` running in the foreground.
const serveJSON = `{
  "TCP": {"443": {"HTTPS": true}, "8443": {"HTTPS": true}},
  "Web": {
    "macbook.tail1234.ts.net:443": {"Handlers": {"/": {"Proxy": "http://127.0.0.1:7465"}}},
    "macbook.tail1234.ts.net:8443": {"Handlers": {"/files/": {"Path": "/Users/someone/Public"}, "/pinky": {"Proxy": "localhost:7466"}}}
  },
  "Foreground": {
    "abc": {
      "TCP": {"8080": {"HTTP": true}},
      "Web": {"macbook.tail1234.ts.net:8080": {"Handlers": {"/": {"Proxy": "3000"}}}}
    }
  }
}`

func TestParseServe(t *testing.T) {
	s, err := ParseServe([]byte(serveJSON))
	if err != nil {
		t.Fatal(err)
	}
	want := []ServeWeb{
		{URL: "http://macbook.tail1234.ts.net:8080", Mount: "/", Proxy: "3000", Foreground: true},
		{URL: "https://macbook.tail1234.ts.net", Mount: "/", Proxy: "http://127.0.0.1:7465"},
		{URL: "https://macbook.tail1234.ts.net:8443/files", Mount: "/files/", Proxy: ""},
		{URL: "https://macbook.tail1234.ts.net:8443/pinky", Mount: "/pinky", Proxy: "localhost:7466"},
	}
	if len(s.Web) != len(want) {
		t.Fatalf("web = %+v", s.Web)
	}
	for i := range want {
		if s.Web[i] != want[i] {
			t.Fatalf("web[%d] = %+v, want %+v", i, s.Web[i], want[i])
		}
	}
	for addr, url := range map[string]string{
		"127.0.0.1:7465":   "https://macbook.tail1234.ts.net",
		"localhost:7465":   "https://macbook.tail1234.ts.net",
		"0.0.0.0:7465":     "https://macbook.tail1234.ts.net",
		":7465":            "https://macbook.tail1234.ts.net",
		"127.0.0.1:7466":   "https://macbook.tail1234.ts.net:8443/pinky",
		"127.0.0.1:3000":   "http://macbook.tail1234.ts.net:8080",
		"127.0.0.1:9999":   "",
		"192.168.1.5:7465": "", // it forwards to 127.0.0.1, where nothing listens
		"nonsense":         "",
	} {
		if got := s.Forwarding(addr); got != url {
			t.Errorf("Forwarding(%q) = %q, want %q", addr, got, url)
		}
	}

	// Nothing shared: Tailscale prints null without a config.
	for _, empty := range []string{`{}`, `null`} {
		if s, err := ParseServe([]byte(empty)); err != nil || len(s.Web) != 0 || s.Forwarding("127.0.0.1:7465") != "" {
			t.Fatalf("%s: %+v, %v", empty, s, err)
		}
	}
	if _, err := ParseServe([]byte(`not json`)); err == nil {
		t.Fatal("no error for nonsense")
	}
}

// TestParseServeFunnel reads whether Tailscale Funnel gives Pinky to the
// internet, from the shapes of `tailscale serve status --json` after
// `tailscale serve --bg 7465`, `tailscale funnel --bg 7465` and
// `tailscale funnel 7465` running in a terminal.
func TestParseServeFunnel(t *testing.T) {
	const (
		tcp443 = `"TCP": {"443": {"HTTPS": true}}`
		web443 = `"Web": {"macbook.tail1234.ts.net:443": {"Handlers": {"/": {"Proxy": "http://127.0.0.1:7465"}}}}`
	)
	for _, tc := range []struct {
		name, json         string
		funnel, foreground bool
		off                string
	}{
		{name: "serve", json: `{` + tcp443 + `, ` + web443 + `}`},
		{name: "funnel", json: `{` + tcp443 + `, ` + web443 + `, "AllowFunnel": {"macbook.tail1234.ts.net:443": true}}`,
			funnel: true, off: "tailscale funnel --https=443 off"},
		{name: "funnel off", json: `{` + tcp443 + `, ` + web443 + `, "AllowFunnel": {"macbook.tail1234.ts.net:443": false}}`},
		{name: "funnel at another name", json: `{` + tcp443 + `, ` + web443 + `, "AllowFunnel": {"other.tail1234.ts.net:443": true}}`},
		{name: "funnel at another port", json: `{` + tcp443 + `, ` + web443 + `, "AllowFunnel": {"macbook.tail1234.ts.net:8443": true}}`},
		{name: "funnel by another spelling", json: `{` + tcp443 + `, ` + web443 + `, "AllowFunnel": {"MacBook.tail1234.ts.net.:443": true}}`,
			funnel: true, off: "tailscale funnel --https=443 off"},
		{name: "funnel in the foreground", json: `{"Foreground": {"a1b2": {` + tcp443 + `, ` + web443 + `, "AllowFunnel": {"macbook.tail1234.ts.net:443": true}}}}`,
			funnel: true, foreground: true},
		{name: "serve in the foreground", json: `{"Foreground": {"a1b2": {` + tcp443 + `, ` + web443 + `}}}`, foreground: true},
		{name: "funnel allowed by a foreground config", json: `{` + tcp443 + `, ` + web443 + `, "Foreground": {"a1b2": {"AllowFunnel": {"macbook.tail1234.ts.net:443": true}}}}`,
			funnel: true, off: "tailscale funnel --https=443 off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := ParseServe([]byte(tc.json))
			if err != nil {
				t.Fatal(err)
			}
			w, ok := s.ForwardingWeb("127.0.0.1:7465")
			if !ok || w.URL != "https://macbook.tail1234.ts.net" || w.Funnel != tc.funnel || w.Foreground != tc.foreground {
				t.Fatalf("forwarding = %+v, %v; want funnel %v, foreground %v", w, ok, tc.funnel, tc.foreground)
			}
			if got := w.FunnelOff(); got != tc.off {
				t.Errorf("FunnelOff = %q, want %q", got, tc.off)
			}
		})
	}

	// Pinky on the tailnet at 443 and on the internet at 8443 under /pinky:
	// the public URL comes first, but the web mirror's Forwarding still
	// picks by URL.
	s, err := ParseServe([]byte(`{
  "TCP": {"443": {"HTTPS": true}, "8443": {"HTTPS": true}},
  "Web": {
    "macbook.tail1234.ts.net:443": {"Handlers": {"/": {"Proxy": "http://127.0.0.1:7465"}}},
    "macbook.tail1234.ts.net:8443": {"Handlers": {"/pinky": {"Proxy": "http://127.0.0.1:7465"}, "/files/": {"Path": "/Users/someone/Public"}}}
  },
  "AllowFunnel": {"macbook.tail1234.ts.net:8443": true}
}`))
	if err != nil {
		t.Fatal(err)
	}
	w, ok := s.ForwardingWeb("127.0.0.1:7465")
	if !ok || w.URL != "https://macbook.tail1234.ts.net:8443/pinky" || !w.Funnel {
		t.Fatalf("forwarding = %+v, %v", w, ok)
	}
	if got, want := w.FunnelOff(), "tailscale funnel --https=8443 --set-path=/pinky off"; got != want {
		t.Errorf("FunnelOff = %q, want %q", got, want)
	}
	if got := s.Forwarding("127.0.0.1:7465"); got != "https://macbook.tail1234.ts.net" {
		t.Errorf("Forwarding = %q", got)
	}
	for _, w := range s.Web {
		if w.URL == "https://macbook.tail1234.ts.net:8443/files" && !w.Funnel {
			t.Errorf("the folder on the Funnel port is not public: %+v", w)
		}
	}
	if _, ok := s.ForwardingWeb("127.0.0.1:9999"); ok {
		t.Error("forwarding to a port nothing serves")
	}
}

func TestFunnelOff(t *testing.T) {
	for _, tc := range []struct {
		w    ServeWeb
		want string
	}{
		{ServeWeb{URL: "https://macbook.tail1234.ts.net", Mount: "/", Funnel: true}, "tailscale funnel --https=443 off"},
		{ServeWeb{URL: "https://macbook.tail1234.ts.net:10000", Mount: "/", Funnel: true}, "tailscale funnel --https=10000 off"},
		{ServeWeb{URL: "https://macbook.tail1234.ts.net/pinky", Mount: "/pinky/", Funnel: true}, "tailscale funnel --https=443 --set-path=/pinky/ off"},
		{ServeWeb{URL: "https://macbook.tail1234.ts.net/my%20pinky", Mount: "/my pinky's", Funnel: true}, `tailscale funnel --https=443 --set-path='/my pinky'\''s' off`},
		{ServeWeb{URL: "https://macbook.tail1234.ts.net", Mount: "/"}, ""},                                 // not public
		{ServeWeb{URL: "https://macbook.tail1234.ts.net", Mount: "/", Funnel: true, Foreground: true}, ""}, // stops with its command
		{ServeWeb{URL: "http://macbook.tail1234.ts.net:8080", Mount: "/", Funnel: true}, ""},               // Funnel takes only HTTPS
	} {
		if got := tc.w.FunnelOff(); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.w, got, tc.want)
		}
	}
}

func TestReaderServe(t *testing.T) {
	var args []string
	r := &Reader{
		Find: func() (string, error) { return "/usr/local/bin/tailscale", nil },
		Run: func(_ context.Context, _ string, a ...string) ([]byte, error) {
			args = a
			return []byte(serveJSON), nil
		},
	}
	s, err := r.Serve(context.Background())
	if err != nil || s.Forwarding("127.0.0.1:7465") != "https://macbook.tail1234.ts.net" {
		t.Fatalf("serve = %+v, %v", s, err)
	}
	if len(args) != 3 || args[0] != "serve" || args[1] != "status" || args[2] != "--json" {
		t.Fatalf("ran %q", args)
	}
	r.Find = func() (string, error) { return "", ErrNotInstalled }
	if _, err := r.Serve(context.Background()); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("not installed: %v", err)
	}
}
