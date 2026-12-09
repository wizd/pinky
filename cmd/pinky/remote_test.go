package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/DIYgod/pinky/internal/api"
	"github.com/DIYgod/pinky/internal/demo"
	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/gateway"
	"github.com/DIYgod/pinky/internal/mcp"
)

// tokenTransport sends an agent token with every request.
type tokenTransport string

func (tok tokenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(tok))
	return http.DefaultTransport.RoundTrip(r)
}

// A new agent token from Settings › Agents › Remote agents replaces the
// file, readable only by the person, and is the only one the socket and the
// HTTP endpoint take from then on. Remote agents' sessions end, and with
// them their hold on the phone.
func TestNewAgentToken(t *testing.T) {
	base := "/tmp" // Unix socket paths must stay short
	if runtime.GOOS == "windows" {
		base = ""
	}
	home, err := os.MkdirTemp(base, "pinky-token-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv(api.HomeEnv, home)
	d, err := api.DefaultDirs()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := api.Listen(d)
	if err != nil {
		t.Fatal(err)
	}
	dev := demo.NewDevice("pixel", "Pixel 9", driver.Android)
	g, err := gateway.New(gateway.Options{Providers: []driver.Provider{demo.NewProvider(driver.Android, dev)},
		DataDir: d.Data, TrustNewAgents: true, NoScreenshots: true, DiscoverEvery: 20 * time.Millisecond})
	if err != nil {
		ln.Close()
		t.Fatal(err)
	}
	old, err := api.EnsureToken(d.TokenFile())
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := mcp.New(g, "test")
	rg := &runningGateway{Dirs: d, G: g, Policy: g.Policy(), Remote: newRemoteAgents(m, old, log), MCP: m,
		ln: ln, srv: &api.Server{Gateway: g, MCP: m, Token: old, Version: "test", Log: log}, log: log}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- rg.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-served
		rg.Close()
	})
	if err := rg.Remote.Set(true, "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	url := rg.Remote.URL()
	remote := func(tok string) (*sdk.ClientSession, error) {
		tr := &sdk.StreamableClientTransport{Endpoint: url, MaxRetries: -1, HTTPClient: &http.Client{Transport: tokenTransport(tok)}}
		cs, err := sdk.NewClient(&sdk.Implementation{Name: "codex", Version: "1"}, nil).Connect(ctx, tr, nil)
		if err == nil {
			t.Cleanup(func() { cs.Close() })
		}
		return cs, err
	}
	status := func(tok string) int {
		req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	local := func(tok string) error {
		c, err := api.Dial(d)
		if err != nil {
			return err
		}
		defer c.Close()
		_, _, err = api.Greet(c, api.Hello{Role: api.RoleMCP, Token: tok})
		return err
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}
	status0 := func() gateway.DeviceStatus {
		if ds := g.Devices(); len(ds) > 0 {
			return ds[0].Status
		}
		return gateway.DeviceOffline
	}

	// A remote agent with the old token holds the phone.
	until("the demo phone did not come online", func() bool { return status0() == gateway.DeviceIdle })
	cs, err := remote(old)
	if err != nil {
		t.Fatal(err)
	}
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "phone_connect", Arguments: map[string]any{"task": "Lunch"}})
	if err != nil || res.IsError {
		t.Fatalf("connect with the old token: %v %+v", err, res)
	}
	if s := status0(); s != gateway.DeviceWorking {
		t.Fatalf("the phone is %s", s)
	}

	tok, err := rg.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(d.TokenFile()); err != nil || tok == old || string(b) != tok+"\n" {
		t.Fatalf("token file %q (%v); new token %q, old %q", b, err, tok, old)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(d.TokenFile())
		if err != nil {
			t.Fatal(err)
		}
		if perm := st.Mode().Perm(); perm != 0o600 {
			t.Fatalf("token file mode %o, want 600", perm)
		}
	}
	until("the remote agent still holds the phone", func() bool { return status0() == gateway.DeviceIdle })
	if code := status(old); code != http.StatusUnauthorized {
		t.Fatalf("the endpoint with the old token: status %d", code)
	}
	if _, err := remote(tok); err != nil {
		t.Fatalf("the endpoint with the new token: %v", err)
	}
	if err := local(old); err == nil || !strings.Contains(err.Error(), "bad agent token") {
		t.Fatalf("the socket with the old token: %v", err)
	}
	if err := local(tok); err != nil {
		t.Fatalf("the socket with the new token: %v", err)
	}

	// Turned off and on again, the endpoint still takes only the new token.
	if err := rg.Remote.Set(false, ""); err != nil {
		t.Fatal(err)
	}
	if err := rg.Remote.Set(true, "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	url = rg.Remote.URL()
	if code := status(old); code != http.StatusUnauthorized {
		t.Fatalf("the endpoint started again, with the old token: status %d", code)
	}
	if _, err := remote(tok); err != nil {
		t.Fatalf("the endpoint started again, with the new token: %v", err)
	}
}
