package standalone

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/DIYgod/pinky/internal/mcp"
)

// bearer adds a token to every request, as `claude mcp add --header` does.
type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

func agentClient(t *testing.T, url, token string) *sdk.ClientSession {
	t.Helper()
	tr := &sdk.StreamableClientTransport{Endpoint: url, MaxRetries: -1,
		HTTPClient: &http.Client{Transport: bearer{token, http.DefaultTransport}}}
	cl := sdk.NewClient(&sdk.Implementation{Name: "claude-code", Version: "1.0"}, nil)
	cs, err := cl.Connect(context.Background(), tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func agentCall(t *testing.T, cs *sdk.ClientSession, tool string, args map[string]any) string {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return res.Content[0].(*sdk.TextContent).Text
}

// post sends an initialize with a token and returns the status.
func post(t *testing.T, url, token string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"curl","version":"1"}}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0 // nothing listens
	}
	resp.Body.Close()
	return resp.StatusCode
}

var approvalRe = regexp.MustCompile(`approval_id[^"]*"([^"]+)"`)

// An agent on the phone, as Claude Code in Termux: off until the person
// turns it on, then the same token, first-connection approval and Stop as
// any agent.
func TestAgentsOnThePhone(t *testing.T) {
	data := t.TempDir()
	h := newHarness(t, func(o *Options) { o.Agents, o.AgentsAddr, o.DataDir = true, "127.0.0.1:0", data })
	c := h.dial(t)

	if st := h.core.State(); st.Agents == nil || st.Agents.On || st.Agents.URL != "" || st.Remote != nil {
		t.Fatalf("off by default: %+v, %+v", st.Agents, st.Remote)
	}
	if r := c.do(map[string]any{"cmd": "agents", "op": "on"}); !r.OK {
		t.Fatalf("on: %+v", r)
	}
	url := h.core.State().Agents.URL
	if !strings.HasPrefix(url, "http://127.0.0.1:") || !strings.HasSuffix(url, mcp.HTTPPath) {
		t.Fatalf("url %q", url)
	}
	r := c.do(map[string]any{"cmd": "agents", "op": "token"})
	token := r.Token
	if !r.OK || len(token) < 20 {
		t.Fatalf("token: %+v", r)
	}
	if runtime.GOOS != "windows" { // Go reports 0666 for any writable file there
		if fi, err := os.Stat(filepath.Join(data, "agents.json")); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("agents.json: %v, %v", fi, err)
		}
	}

	// Without the token, nothing.
	if got := post(t, url, ""); got != http.StatusUnauthorized {
		t.Fatalf("without a token: %d", got)
	}
	if got := post(t, url, "nope"); got != http.StatusUnauthorized {
		t.Fatalf("with another token: %d", got)
	}

	// The agent's first connection waits for the person, on the phone's
	// card: the approval names no phone.
	cs := agentClient(t, url, token)
	text := agentCall(t, cs, "phone_connect", map[string]any{"task": "Lunch"})
	if !strings.HasPrefix(text, "approval_pending") || !strings.Contains(text, "New agent") {
		t.Fatalf("first connection:\n%s", text)
	}
	m := approvalRe.FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("no approval id in:\n%s", text)
	}
	var need Need
	for _, n := range h.core.State().Needs {
		if n.ID == m[1] {
			need = n
		}
	}
	if need.ID == "" || !strings.Contains(need.Title, "Claude Code (remote)") {
		t.Fatalf("the card for the agent: %+v in %+v", need, h.core.State().Needs)
	}
	if r := c.do(map[string]any{"cmd": "decide", "need": need.ID, "decision": "allow_once"}); !r.OK {
		t.Fatalf("decide: %+v", r)
	}
	text = agentCall(t, cs, "phone_connect", map[string]any{"task": "Lunch", "approval_id": m[1]})
	if !strings.HasPrefix(text, "settled") {
		t.Fatalf("connect once allowed:\n%s", text)
	}
	st := h.core.State()
	if st.Remote == nil || st.Remote.Agent != "Claude Code" || st.Remote.Task != "Lunch" {
		t.Fatalf("remote %+v", st.Remote)
	}

	// The pill's Stop stops it, as any agent's task.
	if r := c.do(map[string]any{"cmd": "stop"}); !r.OK {
		t.Fatalf("stop: %+v", r)
	}
	eventually(t, "the task stops", func() bool { return h.core.State().Remote == nil })
	if text := agentCall(t, cs, "phone_observe", nil); strings.HasPrefix(text, "settled") {
		t.Fatalf("observe after Stop:\n%s", text)
	}

	// A new token: the old one no longer works.
	r = c.do(map[string]any{"cmd": "agents", "op": "new_token"})
	if !r.OK || r.Token == "" || r.Token == token {
		t.Fatalf("new token: %+v", r)
	}
	url = h.core.State().Agents.URL
	if got := post(t, url, token); got != http.StatusUnauthorized {
		t.Fatalf("the old token: %d", got)
	}
	if got := post(t, url, r.Token); got != http.StatusOK {
		t.Fatalf("the new token: %d", got)
	}

	// Off: nothing listens, and the choice is kept.
	if r := c.do(map[string]any{"cmd": "agents", "op": "off"}); !r.OK {
		t.Fatalf("off: %+v", r)
	}
	if st := h.core.State().Agents; st.On || st.URL != "" {
		t.Fatalf("after off: %+v", st)
	}
	if got := post(t, url, r.Token); got != 0 {
		t.Fatalf("after off: status %d", got)
	}
}

// The setting outlives the core: on after a restart, with the same token.
func TestAgentsKept(t *testing.T) {
	data := t.TempDir()
	tune := func(o *Options) { o.Agents, o.AgentsAddr, o.DataDir = true, "127.0.0.1:0", data }
	h := newHarness(t, tune)
	c := h.dial(t)
	c.do(map[string]any{"cmd": "agents", "op": "on"})
	token := c.do(map[string]any{"cmd": "agents", "op": "token"}).Token
	h.core.Close()

	h2 := newHarness(t, tune)
	st := h2.core.State().Agents
	if !st.On || st.URL == "" {
		t.Fatalf("after a restart: %+v", st)
	}
	if got := post(t, st.URL, token); got != http.StatusOK {
		t.Fatalf("the kept token: %d", got)
	}
}

// While Pinky on a computer holds the phone, agents on it wait, as the
// core's own tasks do.
func TestAgentsWhileAComputerHoldsThePhone(t *testing.T) {
	cl := newFakeClaims()
	h := newHarness(t, func(o *Options) { o.Agents, o.AgentsAddr, o.Claims = true, "127.0.0.1:0", cl })
	<-cl.watching
	c := h.dial(t)
	c.do(map[string]any{"cmd": "agents", "op": "on"})
	token := c.do(map[string]any{"cmd": "agents", "op": "token"}).Token
	url := h.core.State().Agents.URL
	cl.computerClaims(&ComputerState{Task: "Lunch", Stoppable: true})
	if got := post(t, url, token); got != http.StatusServiceUnavailable {
		t.Fatalf("while a computer holds the phone: %d", got)
	}
	cl.computerClaims(nil)
	if got := post(t, url, token); got != http.StatusOK {
		t.Fatalf("once it is done: %d", got)
	}
}

func TestAgentsLoopbackOnly(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:7465", ":7465", "192.168.1.2:7465", "localhost:7465"} {
		if loopbackAddr(addr) {
			t.Errorf("%s counts as loopback", addr)
		}
	}
	for _, addr := range []string{"127.0.0.1:7465", "[::1]:7465", "127.0.0.1:0"} {
		if !loopbackAddr(addr) {
			t.Errorf("%s does not count as loopback", addr)
		}
	}
}

// Without Options.Agents, as on an iPhone, there is nothing to turn on.
func TestNoAgents(t *testing.T) {
	h := newHarness(t)
	if st := h.core.State(); st.Agents != nil {
		t.Fatalf("agents %+v", st.Agents)
	}
	if r := h.dial(t).do(map[string]any{"cmd": "agents", "op": "on"}); r.OK {
		t.Fatal("turned on agents in a core without them")
	}
}
