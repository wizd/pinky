package standalone

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/DIYgod/pinky/internal/gateway"
	"github.com/DIYgod/pinky/internal/mcp"
)

// Agents on this phone (docs/notes/standalone-phone.md, "Agents on this
// phone"): while the person has them on, the core serves its MCP tools over
// Streamable HTTP on the phone's loopback address, for an agent that runs
// on the phone itself, such as Claude Code in Termux. It is off by default.
// The endpoint is desktop Pinky's (mcp.HTTP, docs/mcp.md "Over HTTP"):
// every request needs the token as a bearer token, each agent's first
// connection waits for the person's yes on the approval card, and the
// gateway's rules, approvals and Stop apply as to any agent.
//
//	{"cmd":"agents","op":"on"|"off"}  → {"ok":true}
//	{"cmd":"agents","op":"token"}     → {"ok":true,"token":"..."}  the token, for the person to copy
//	{"cmd":"agents","op":"new_token"} → {"ok":true,"token":"..."}  a new one: sessions with the old one end
//
// State.Agents says whether it is on and where it listens, and
// State.Remote which agent's task runs, for the pill's Stop.

// DefaultAgentsAddr is where agents on the phone connect: desktop Pinky's
// port, on the loopback address only.
const DefaultAgentsAddr = "127.0.0.1:7465"

// AgentsState is the endpoint for agents on the phone, for Settings.
type AgentsState struct {
	On    bool   `json:"on"`
	URL   string `json:"url,omitempty"`   // while it serves
	Error string `json:"error,omitempty"` // why it does not, while on
}

// RemoteState is the task an agent other than Pinky's own runs on the
// phone, through the endpoint: the pill says so and offers Stop.
type RemoteState struct {
	Agent string `json:"agent"` // "Claude Code"
	Task  string `json:"task"`
	State string `json:"state"`
}

// ErrNoAgents is an agents command to a core that does not serve them.
var ErrNoAgents = errors.New("standalone: agents on this phone are not available here")

// agentsConfig is what the core keeps of the setting, in agents.json
// (0600, in the app's private storage).
type agentsConfig struct {
	On    bool   `json:"on"`
	Token string `json:"token"`
}

// localAgents serves MCP over HTTP to agents on the phone.
type localAgents struct {
	c    *Core
	path string // agents.json; "" keeps the setting in memory
	addr string

	mu  sync.Mutex
	cfg agentsConfig
	ln  net.Listener
	srv *http.Server
	h   *mcp.HTTP
	err string
}

func newLocalAgents(c *Core, dataDir, addr string) (*localAgents, error) {
	if addr == "" {
		addr = DefaultAgentsAddr
	}
	if !loopbackAddr(addr) {
		return nil, fmt.Errorf("standalone: agents listen on the phone's loopback address only, not %s", addr)
	}
	a := &localAgents{c: c, addr: addr}
	if dataDir != "" {
		a.path = filepath.Join(dataDir, "agents.json")
		b, err := os.ReadFile(a.path)
		switch {
		case err == nil:
			if err := json.Unmarshal(b, &a.cfg); err != nil {
				c.log.Error("standalone: agents.json", "err", err)
				a.cfg = agentsConfig{}
			}
		case !errors.Is(err, fs.ErrNotExist):
			return nil, err
		}
	}
	if a.cfg.On {
		a.mu.Lock()
		a.startLocked()
		a.mu.Unlock()
	}
	return a, nil
}

// loopbackAddr reports whether addr is host:port on a loopback address.
func loopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

func (a *localAgents) state() AgentsState {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := AgentsState{On: a.cfg.On, Error: a.err}
	if a.ln != nil {
		st.URL = "http://" + a.ln.Addr().String() + mcp.HTTPPath
	}
	return st
}

// set turns the endpoint on or off, and keeps the choice.
func (a *localAgents) set(on bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if on == a.cfg.On && (!on || a.srv != nil) {
		return nil
	}
	a.cfg.On = on
	if on && a.cfg.Token == "" {
		a.cfg.Token = rand.Text()
	}
	if err := a.saveLocked(); err != nil {
		return err
	}
	a.stopLocked()
	if on {
		a.startLocked()
	}
	return nil
}

// token returns the token, making one when there is none yet.
func (a *localAgents) token() (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg.Token == "" {
		a.cfg.Token = rand.Text()
		if err := a.saveLocked(); err != nil {
			return "", err
		}
	}
	return a.cfg.Token, nil
}

// newToken replaces the token: the sessions that used the old one end, with
// their tasks and approvals.
func (a *localAgents) newToken() (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cfg.Token = rand.Text()
	if err := a.saveLocked(); err != nil {
		return "", err
	}
	if a.srv != nil {
		a.stopLocked()
		a.startLocked()
	}
	return a.cfg.Token, nil
}

func (a *localAgents) saveLocked() error {
	if a.path == "" {
		return nil
	}
	b, err := json.Marshal(a.cfg)
	if err != nil {
		return err
	}
	tmp := a.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, a.path)
}

// startLocked listens; a failure (the port is taken) shows in the state.
func (a *localAgents) startLocked() {
	a.err = ""
	ln, err := net.Listen("tcp", a.addr)
	if err != nil {
		a.err = err.Error()
		a.c.log.Warn("standalone: agents on this phone", "addr", a.addr, "err", err)
		return
	}
	h := a.c.MCP.HTTP(a.cfg.Token)
	srv := &http.Server{Handler: a.handler(h), ReadHeaderTimeout: 10 * time.Second}
	a.ln, a.srv, a.h = ln, srv, h
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.c.log.Warn("standalone: agents on this phone stopped", "err", err)
		}
	}()
	a.c.log.Info("standalone: agents on this phone on", "url", "http://"+ln.Addr().String()+mcp.HTTPPath)
}

// stopLocked ends every session, with its leases and approvals, then stops
// listening.
func (a *localAgents) stopLocked() {
	a.err = ""
	if a.srv == nil {
		return
	}
	a.h.CloseSessions()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	a.srv.Shutdown(ctx)
	a.ln, a.srv, a.h = nil, nil, nil
	a.c.log.Info("standalone: agents on this phone off")
}

func (a *localAgents) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopLocked()
}

// handler refuses agents while Pinky on a computer holds the phone, as the
// core starts no task of its own then (ErrComputer).
func (a *localAgents) handler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cl := a.c.opt.Claims; cl != nil {
			if _, _, held := cl.Computer(); held {
				http.Error(w, "Pinky on a computer is using this phone; try again once it is done.", http.StatusServiceUnavailable)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

// agents answers the agents command.
func (c *Core) agents(r request) reply {
	a := c.local
	if a == nil {
		return reply{Error: ErrNoAgents.Error()}
	}
	var err error
	switch r.Op {
	case "on", "off":
		if err = a.set(r.Op == "on"); err == nil {
			c.changed()
			return reply{OK: true}
		}
	case "token":
		var tok string
		if tok, err = a.token(); err == nil {
			return reply{OK: true, Token: tok}
		}
	case "new_token":
		var tok string
		if tok, err = a.newToken(); err == nil {
			c.changed()
			return reply{OK: true, Token: tok}
		}
	default:
		err = fmt.Errorf("unknown agents op %q", r.Op)
	}
	return reply{Error: err.Error(), Code: codeOf(err)}
}

// remoteTask is the running task of an agent other than Pinky's own on the
// phone, if any.
func remoteTask(tasks []gateway.TaskView, device string) *RemoteState {
	for _, t := range tasks {
		if t.DeviceID != device || !t.Ended.IsZero() || t.Agent == mcp.BuiltinName {
			continue
		}
		return &RemoteState{Agent: strings.TrimSuffix(t.Agent, mcp.RemoteSuffix), Task: t.Title, State: string(t.State)}
	}
	return nil
}
