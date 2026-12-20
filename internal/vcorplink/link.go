package vcorplink

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DIYgod/pinky/internal/desktop"
	"github.com/DIYgod/pinky/internal/localmcp"
	"github.com/DIYgod/pinky/internal/localops"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/net/websocket"
)

// Phone is a phone as the link reports it to the platform.
type Phone struct {
	ID       string // the gateway's id (UDID, adb serial); never sent
	Name     string
	Platform string // ios, android
	Model    string // "iPhone 15 Pro", "Pixel 9", "SM-S9280": the platform shows the maker from it
	Online   bool
}

// Host is the Pinky the link relays to: in the gateway's own process, or
// over the per-user socket from `pinky vcorp run`.
type Host interface {
	// Phones lists the phones Pinky knows.
	Phones(ctx context.Context) ([]Phone, error)
	// Connect returns a transport to Pinky's MCP server, for one session.
	Connect(ctx context.Context) (sdk.Transport, error)
}

// Tools are the MCP tools a cloud task may call: all of Pinky's phone tools.
var Tools = []string{
	"phone_connect", "phone_release", "phone_observe", "phone_tap", "phone_type", "phone_swipe",
	"phone_pinch", "phone_drag", "phone_key", "phone_launch", "phone_apps", "phone_batch",
	"phone_wait_for", "phone_files", "phone_app", "phone_logs", "phone_device",
	"phone_request_approval", "phone_handoff",
}

// GrantTools are the MCP tools an organization member's task may call:
// screen interaction only. File transfer, app install/uninstall, app logs
// and phone settings stay closed.
var GrantTools = []string{
	"phone_connect", "phone_release", "phone_observe", "phone_tap", "phone_type", "phone_swipe",
	"phone_pinch", "phone_drag", "phone_key", "phone_launch", "phone_apps", "phone_batch",
	"phone_wait_for", "phone_request_approval", "phone_handoff",
}

// ErrRevoked: the person removed this Pinky on the platform's page, or
// unpaired it; the link stops and the pairing is void.
var ErrRevoked = errors.New("the platform removed this pairing")

const (
	readTimeout       = 90 * time.Second // the platform pings every 25 s
	callTimeout       = 7 * time.Minute  // under the platform's 8 minutes
	sessionIdle       = 30 * time.Minute // a task that went quiet without job_end
	phonesEvery       = 5 * time.Second
	clientName        = "vcorp-cloud"
	clientTitle       = "VCorp (cloud)" // the agent name the person approves in Pinky
	GrantClientPrefix = "vcorp-grant-"  // MCP client name prefix for org-member tasks
	grantTitlePrefix  = "VCorp · "
	maxTextBytes      = 256 << 10
)

// Link keeps one connection to the platform.
type Link struct {
	Cfg         *Config
	Host        Host
	Desktop     *desktop.Service   // optional: auto-created on demand when DesktopOK is enabled
	LocalOps    *localops.Service  // optional: auto-created on demand when ShellMode/FileMode is enabled
	LocalMCP    *localmcp.Proxy    // optional: auto-created on demand for local_mcp gateway requests
	MachineID   string             // optional override for Cfg.MachineID
	DesktopName string             // display name for this computer's desktop device
	Version     string             // Pinky's version
	Platform    string             // windows, macos, linux
	Log         *slog.Logger
	// OnState hears when the link signs in to the platform (connected) and
	// when it drops, with why; nil hears nothing. Settings shows it.
	OnState func(connected bool, err error)

	wmu sync.Mutex
	ws  *websocket.Conn

	mu          sync.Mutex
	phones      map[string]Phone // platform id -> phone
	reported    string           // the devices list last sent, as JSON
	sessions    map[string]*jobSession
	grantInit   bool
	grantOK     bool
	cfgInit     bool
	liveCfg     Config
	welcomed    bool
}

type jobSession struct {
	cs       *sdk.ClientSession
	grantKey string     // "" for owner tasks; grant.ID + "\x00" + grant.For for grant tasks
	mu       sync.Mutex // one call at a time per task
	last     time.Time
}

type jobGrant struct {
	ID  string `json:"id"`
	For string `json:"for"`
}

type inJob struct {
	ID    string    `json:"id"`
	Title string    `json:"title"`
	Grant *jobGrant `json:"grant"`
}

type inMsg struct {
	Type   string          `json:"type"`
	Nonce  string          `json:"nonce"`
	ID     string          `json:"id"`
	JobID  string          `json:"jobId"`
	Job    *inJob          `json:"job"`
	Cmd    string          `json:"cmd"`
	Params json.RawMessage `json:"params"`
	To     *struct {
		Device string `json:"device"`
	} `json:"to"`
	Account string `json:"account"`
}

type wirePhone struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Name     string `json:"name"`
	Platform string `json:"platform"`
	Model    string `json:"model,omitempty"`
	Online   bool   `json:"online"`
}

type wireDesktopCaps struct {
	Platform   string                   `json:"platform,omitempty"`
	Version    string                   `json:"version,omitempty"`
	GUI        bool                     `json:"gui"`
	Shell      localops.Mode            `json:"shell"`
	File       localops.Mode            `json:"file"`
	Workspaces []localops.WireWorkspace `json:"workspaces,omitempty"`
}

type wireDesktop struct {
	Kind    string          `json:"kind"`
	ID      string          `json:"id"`
	Machine string          `json:"machine"`
	Name    string          `json:"name"`
	Online  bool            `json:"online"`
	Caps    wireDesktopCaps `json:"caps"`
}

// Run connects, and connects again after a drop with backoff, until ctx
// ends or the platform revokes the pairing.
func (l *Link) Run(ctx context.Context) error {
	if l.Log == nil {
		l.Log = slog.Default()
	}
	l.mu.Lock()
	if l.sessions == nil {
		l.sessions = map[string]*jobSession{}
	}
	l.mu.Unlock()
	go l.sweep(ctx)
	defer l.closeSessions()
	wait := time.Second
	for {
		started := time.Now()
		err := l.once(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		l.state(false, err)
		if errors.Is(err, ErrRevoked) {
			return err
		}
		if time.Since(started) > time.Minute {
			wait = time.Second
		}
		l.Log.Warn("vcorp: disconnected", "err", err, "retry", wait)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(wait*2, time.Minute)
	}
}

func wsURL(origin string) (string, error) {
	u, err := url.Parse(origin)
	if err != nil {
		return "", err
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u.Path = "/api/ext/ws"
	return u.String(), nil
}

func (l *Link) once(ctx context.Context) error {
	target, err := wsURL(l.Cfg.Origin)
	if err != nil {
		return err
	}
	wc, err := websocket.NewConfig(target, l.Cfg.Origin)
	if err != nil {
		return err
	}
	wc.Dialer = &net.Dialer{Timeout: 15 * time.Second}
	ws, err := websocket.DialConfig(wc)
	if err != nil {
		return err
	}
	ws.MaxPayloadBytes = 20 << 20
	l.wmu.Lock()
	l.ws = ws
	l.wmu.Unlock()
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer func() {
		l.mu.Lock()
		l.welcomed = false
		l.mu.Unlock()
	}()
	go func() {
		<-cctx.Done()
		ws.Close()
	}()
	welcomed := false
	helloGrant := false
	for {
		ws.SetReadDeadline(time.Now().Add(readTimeout))
		var raw string
		if err := websocket.Message.Receive(ws, &raw); err != nil {
			if !welcomed {
				return fmt.Errorf("closed before welcome (removed on the platform, or a wrong key?): %w", err)
			}
			return err
		}
		var m inMsg
		if json.Unmarshal([]byte(raw), &m) != nil {
			continue
		}
		switch m.Type {
		case "challenge":
			g, err := l.hello(ctx, m.Nonce)
			if err != nil {
				return err
			}
			helloGrant = g
		case "welcome":
			welcomed = true
			l.mu.Lock()
			l.welcomed = true
			curGrant := l.grantEnabledLocked()
			l.mu.Unlock()
			if curGrant != helloGrant {
				_ = l.send(map[string]any{"type": "config", "grantOk": curGrant})
			}
			l.state(true, nil)
			l.Log.Info("vcorp: connected", "account", m.Account, "origin", l.Cfg.Origin)
			go l.watchPhones(cctx)
		case "ping":
			l.send(map[string]any{"type": "pong"})
		case "probe":
			l.send(map[string]any{"type": "res", "id": m.ID, "ok": true, "data": map[string]any{}})
		case "cmd":
			go l.command(ctx, m)
		case "local_mcp":
			go l.localMCPCommand(ctx, m)
		case "job_end":
			l.endJob(m.JobID)
		case "revoked":
			return ErrRevoked
		}
	}
}

func (l *Link) state(connected bool, err error) {
	if l.OnState != nil {
		l.OnState(connected, err)
	}
}

func (l *Link) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	l.wmu.Lock()
	defer l.wmu.Unlock()
	if l.ws == nil {
		return net.ErrClosed
	}
	l.ws.SetWriteDeadline(time.Now().Add(30 * time.Second))
	return websocket.Message.Send(l.ws, string(b))
}

func (l *Link) grantEnabledLocked() bool {
	if !l.grantInit && l.Cfg != nil {
		l.grantOK = l.Cfg.GrantOK
		l.grantInit = true
	}
	return l.grantOK
}

func (l *Link) runtimeCfgLocked() Config {
	if !l.cfgInit {
		if l.Cfg != nil {
			l.liveCfg = *l.Cfg
		}
		l.cfgInit = true
	}
	return l.liveCfg
}

func (l *Link) runtimeCfg() Config {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.runtimeCfgLocked()
}

func (l *Link) machineID() string {
	if machineIDRe.MatchString(l.MachineID) {
		return l.MachineID
	}
	if id := l.runtimeCfg().MachineID; machineIDRe.MatchString(id) {
		return id
	}
	return ""
}

func (l *Link) desktopDisplayName() string {
	if s := strings.TrimSpace(l.DesktopName); s != "" {
		return s
	}
	if host, err := os.Hostname(); err == nil && strings.TrimSpace(host) != "" {
		return strings.TrimSpace(host) + " 桌面"
	}
	return "桌面"
}

func (l *Link) desktopService() *desktop.Service {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.Desktop != nil {
		return l.Desktop
	}
	var approver desktop.Approver
	if a, ok := l.Host.(desktop.Approver); ok {
		approver = a
	}
	l.Desktop = desktop.NewService(desktop.Options{
		Approver:    approver,
		AutoApprove: func() bool { return l.runtimeCfg().DesktopAuto },
		FullMode:    func() bool { return l.runtimeCfg().DesktopFull },
	})
	return l.Desktop
}

func (l *Link) localOpsService() *localops.Service {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.LocalOps != nil {
		return l.LocalOps
	}
	l.LocalOps = localops.NewService(func() localops.Config {
		return l.runtimeCfg().LocalOpsConfig()
	})
	return l.LocalOps
}

func (l *Link) localMCPProxy() *localmcp.Proxy {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.LocalMCP != nil {
		return l.LocalMCP
	}
	l.LocalMCP = localmcp.NewProxy(func() []localmcp.ServiceConfig {
		return append([]localmcp.ServiceConfig(nil), l.runtimeCfg().LocalMCP...)
	})
	return l.LocalMCP
}

func (l *Link) localMCPCommand(ctx context.Context, m inMsg) {
	var params map[string]any
	if len(m.Params) > 0 {
		_ = json.Unmarshal(m.Params, &params)
	}
	if params == nil {
		params = map[string]any{}
	}
	data, code := l.localMCPProxy().Execute(ctx, params)
	if code != "" {
		_ = l.send(map[string]any{"type": "res", "id": m.ID, "ok": false, "error": map[string]string{"code": code}})
		return
	}
	_ = l.send(map[string]any{"type": "res", "id": m.ID, "ok": true, "data": data})
}

// SyncConfig updates runtime-toggleable pairing options (phone grants, desktop
// GUI, localops modes, workspaces) and pushes an updated config frame if live.
func (l *Link) SyncConfig(c *Config) {
	if c == nil {
		return
	}
	l.SetGrantOK(c.GrantOK)
	l.mu.Lock()
	was := l.runtimeCfgLocked()
	next := *c
	next.Workspaces = append([]localops.Workspace(nil), c.Workspaces...)
	next.LocalMCP = append([]localmcp.ServiceConfig(nil), c.LocalMCP...)
	l.liveCfg = next
	l.cfgInit = true
	welcomed := l.welcomed
	deskSvc := l.Desktop
	mcpProxy := l.LocalMCP
	l.mu.Unlock()
	if mcpProxy != nil {
		mcpProxy.Clear()
	}
	if was.GrantDesk && !next.GrantDesk && deskSvc != nil {
		deskSvc.DropGrants()
	}
	if welcomed {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		devices := l.buildWireDevices(ctx)
		b, _ := json.Marshal(devices)
		l.mu.Lock()
		l.reported = string(b)
		l.mu.Unlock()
		_ = l.send(map[string]any{
			"type":      "config",
			"devices":   devices,
			"grantOk":   next.GrantOK,
			"grantDesk": next.GrantDesk,
			"localMcp":  1,
		})
	}
}

func (l *Link) grantEnabled() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.grantEnabledLocked()
}

// SetGrantOK updates whether organization members may use shared phones over
// this link. Turning it off immediately releases any active member sessions
// without disturbing the owner's own cloud tasks, and notifies the platform.
func (l *Link) SetGrantOK(on bool) {
	l.mu.Lock()
	was := l.grantEnabledLocked()
	l.grantOK = on
	welcomed := l.welcomed
	var drop []*jobSession
	if !on {
		for id, s := range l.sessions {
			if s.grantKey != "" {
				delete(l.sessions, id)
				drop = append(drop, s)
			}
		}
	}
	l.mu.Unlock()
	for _, s := range drop {
		l.releaseSession(s, "The phone's owner turned off organization access.")
	}
	if was != on && welcomed {
		_ = l.send(map[string]any{"type": "config", "grantOk": on})
	}
}

func (l *Link) hello(ctx context.Context, nonce string) (bool, error) {
	sig, err := Sign(l.Cfg.Key, l.Cfg.Origin, l.Cfg.DeviceID, nonce)
	if err != nil {
		return false, err
	}
	list := l.buildWireDevices(ctx)
	l.mu.Lock()
	b, _ := json.Marshal(list)
	l.reported = string(b)
	grantOK := l.grantEnabledLocked()
	rcfg := l.runtimeCfgLocked()
	l.mu.Unlock()
	msg := map[string]any{
		"type": "hello", "deviceId": l.Cfg.DeviceID, "sig": sig, "kind": "pinky",
		"version": l.Version, "name": l.Cfg.Name, "platform": l.Platform, "devices": list,
		"grantOk": grantOK, "localMcp": 1,
	}
	if rcfg.DesktopActive() || rcfg.GrantDesk {
		msg["grantDesk"] = rcfg.GrantDesk
	}
	err = l.send(msg)
	return grantOK, err
}

func (l *Link) buildWireDevices(ctx context.Context) []any {
	phones, _ := l.listPhones(ctx)
	out := make([]any, 0, len(phones)+1)
	rcfg := l.runtimeCfg()
	if mid := l.machineID(); mid != "" && rcfg.DesktopActive() {
		lo := rcfg.LocalOpsConfig()
		out = append(out, wireDesktop{
			Kind:    "desktop",
			ID:      DesktopID(mid),
			Machine: mid,
			Name:    l.desktopDisplayName(),
			Online:  true,
			Caps: wireDesktopCaps{
				Platform:   l.Platform,
				Version:    l.Version,
				GUI:        rcfg.DesktopOK,
				Shell:      lo.ShellMode,
				File:       lo.FileMode,
				Workspaces: lo.WireWorkspaces(),
			},
		})
	}
	for _, p := range phones {
		out = append(out, p)
	}
	return out
}

// listPhones asks Pinky for its phones and remembers which platform id is
// which phone.
func (l *Link) listPhones(ctx context.Context) ([]wirePhone, error) {
	if l.Host == nil {
		return nil, nil
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	phones, err := l.Host.Phones(cctx)
	if err != nil {
		return nil, err
	}
	out := make([]wirePhone, 0, len(phones))
	m := map[string]Phone{}
	for _, p := range phones {
		id := PhoneID(l.Cfg.DeviceID, p.ID)
		m[id] = p
		out = append(out, wirePhone{Kind: "mobile", ID: id, Name: p.Name, Platform: p.Platform, Model: p.Model, Online: p.Online})
	}
	slices.SortFunc(out, func(a, b wirePhone) int { return strings.Compare(a.ID, b.ID) })
	l.mu.Lock()
	l.phones = m
	l.mu.Unlock()
	return out, nil
}

// watchPhones tells the platform when a phone or desktop capability changes.
func (l *Link) watchPhones(ctx context.Context) {
	t := time.NewTicker(phonesEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		list := l.buildWireDevices(ctx)
		b, _ := json.Marshal(list)
		l.mu.Lock()
		same := string(b) == l.reported
		l.reported = string(b)
		l.mu.Unlock()
		if !same {
			l.send(map[string]any{"type": "config", "devices": list})
		}
	}
}

type cmdParams struct {
	Tool string         `json:"tool"`
	Args map[string]any `json:"args"`
}

type cmdError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func cleanGrantField(s string, maxRunes int) string {
	var b strings.Builder
	space := false
	n := 0
	for _, r := range strings.TrimSpace(s) {
		if r < 0x20 || r == 0x7f {
			continue
		}
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			if !space && n > 0 {
				space = true
			}
			continue
		}
		if space {
			if n+1 >= maxRunes {
				break
			}
			b.WriteByte(' ')
			n++
			space = false
		}
		if n >= maxRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

func parseGrant(j *inJob) (*jobGrant, *cmdError) {
	if j == nil || j.Grant == nil {
		return nil, nil
	}
	id := cleanGrantField(j.Grant.ID, 64)
	who := cleanGrantField(j.Grant.For, 40)
	if id == "" || who == "" {
		return nil, &cmdError{"CLOUD_DENIED", "grant task must include grant.id and grant.for"}
	}
	return &jobGrant{ID: id, For: who}, nil
}

func (l *Link) command(ctx context.Context, m inMsg) {
	targetID := ""
	if m.To != nil {
		targetID = m.To.Device
	}
	isDeskCmd := m.Cmd == "apps" || m.Cmd == "desktop" || m.Cmd == "shell" || m.Cmd == "file"
	fromKind := "mobile"
	if isDeskCmd {
		fromKind = "desktop"
		if targetID == "" {
			targetID = DesktopID(l.machineID())
		}
	}
	reply := func(ok bool, data any, e *cmdError) {
		r := map[string]any{"type": "res", "id": m.ID, "ok": ok, "from": map[string]string{"device": targetID, "kind": fromKind}}
		if data != nil {
			r["data"] = data
		}
		if e != nil {
			r["error"] = e
		}
		if err := l.send(r); err != nil {
			l.Log.Warn("vcorp: send result", "err", err)
		}
	}
	grant, gerr := parseGrant(m.Job)
	if gerr != nil {
		reply(false, nil, gerr)
		return
	}
	if isDeskCmd {
		if grant != nil && strings.HasPrefix(targetID, "ph_") {
			reply(false, nil, &cmdError{"GRANT_SCOPE", "organization member tasks on a phone can only use phone commands"})
			return
		}
		l.desktopCommand(ctx, m, targetID, grant, reply)
		return
	}
	if m.Cmd != "phone" {
		if grant != nil {
			reply(false, nil, &cmdError{"GRANT_SCOPE", "organization member tasks on Pinky can only use phone commands"})
			return
		}
		reply(false, nil, &cmdError{"CLOUD_DENIED", "Pinky does not support command " + m.Cmd})
		return
	}
	phoneID := targetID
	var p cmdParams
	if err := json.Unmarshal(m.Params, &p); err != nil || p.Tool == "" {
		reply(false, nil, &cmdError{"BAD_PARAMS", `phone takes {"tool":"phone_…","args":{…}}`})
		return
	}
	if !slices.Contains(Tools, p.Tool) {
		reply(false, nil, &cmdError{"CLOUD_DENIED", "not a Pinky phone tool: " + p.Tool})
		return
	}
	if grant != nil {
		if !l.grantEnabled() {
			reply(false, nil, &cmdError{"GRANT_OFF", "the phone's owner has not enabled organization member access in Pinky"})
			return
		}
		if !slices.Contains(GrantTools, p.Tool) {
			reply(false, nil, &cmdError{"GRANT_SCOPE", "organization member tasks on this phone can only interact with the screen (" + p.Tool + " is not allowed)"})
			return
		}
	}
	l.mu.Lock()
	phone, ok := l.phones[phoneID]
	l.mu.Unlock()
	if !ok {
		reply(false, nil, &cmdError{"NO_DEVICE", "Pinky does not have this phone right now"})
		return
	}
	if m.JobID == "" {
		reply(false, nil, &cmdError{"BAD_PARAMS", "no task id"})
		return
	}
	if p.Args == nil {
		p.Args = map[string]any{}
	}
	if grant != nil {
		// Never write files to the owner's computer for an organization member's task.
		switch p.Tool {
		case "phone_observe":
			delete(p.Args, "save")
		case "phone_release":
			delete(p.Args, "export")
		}
	}
	// The platform chose the phone; the task cannot point elsewhere.
	p.Args["device"] = phone.ID
	s, cerr := l.session(ctx, m.JobID, grant)
	if cerr != nil {
		reply(false, nil, cerr)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if grant != nil && !l.grantEnabled() {
		reply(false, nil, &cmdError{"GRANT_OFF", "the phone's owner turned off organization member access in Pinky"})
		return
	}
	s.last = time.Now()
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	res, err := s.cs.CallTool(cctx, &sdk.CallToolParams{Name: p.Tool, Arguments: p.Args})
	s.last = time.Now()
	if err != nil {
		// The session may be gone (Pinky restarted): drop it, so the next
		// call opens a new one, which continues the task.
		l.dropSession(m.JobID, s)
		reply(false, nil, &cmdError{"UNCERTAIN", "Pinky did not answer (" + err.Error() + "). The action may or may not have happened: observe before doing anything else."})
		return
	}
	data := resultData(res)
	if res.IsError {
		reply(false, data, &cmdError{"PHONE_ERROR", data["text"].(string)})
		return
	}
	reply(true, data, nil)
}

// resultData turns a tool result into what the platform passes on: the
// text, and a screenshot as a data URL.
func resultData(res *sdk.CallToolResult) map[string]any {
	var text []string
	data := map[string]any{}
	for _, c := range res.Content {
		switch c := c.(type) {
		case *sdk.TextContent:
			text = append(text, c.Text)
		case *sdk.ImageContent:
			if _, has := data["dataUrl"]; !has {
				mime := c.MIMEType
				if mime == "" {
					mime = "image/jpeg"
				}
				data["dataUrl"] = "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(c.Data)
			}
		}
	}
	t := strings.Join(text, "\n")
	if len(t) > maxTextBytes {
		t = t[:maxTextBytes] + "\n… (cut)"
	}
	data["text"] = t
	return data
}

func (l *Link) session(ctx context.Context, jobID string, grant *jobGrant) (*jobSession, *cmdError) {
	wantKey := ""
	name, title := clientName, clientTitle
	if grant != nil {
		wantKey = grant.ID + "\x00" + grant.For
		name = GrantClientPrefix + grant.For
		title = grantTitlePrefix + grant.For
	}
	l.mu.Lock()
	s := l.sessions[jobID]
	l.mu.Unlock()
	if s != nil {
		if s.grantKey != wantKey {
			return nil, &cmdError{"CLOUD_DENIED", "task identity changed mid-session"}
		}
		return s, nil
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	t, err := l.Host.Connect(cctx)
	if err != nil {
		return nil, &cmdError{"PINKY_OFFLINE", "could not reach Pinky on the computer: " + err.Error()}
	}
	client := sdk.NewClient(&sdk.Implementation{Name: name, Title: title, Version: l.Version}, nil)
	// The session outlives this command, so it is not bound to cctx.
	cs, err := client.Connect(context.WithoutCancel(ctx), t, nil)
	if err != nil {
		return nil, &cmdError{"PINKY_OFFLINE", "could not reach Pinky on the computer: " + err.Error()}
	}
	s = &jobSession{cs: cs, grantKey: wantKey, last: time.Now()}
	l.mu.Lock()
	if grant != nil && !l.grantEnabledLocked() {
		l.mu.Unlock()
		cs.Close()
		return nil, &cmdError{"GRANT_OFF", "the phone's owner turned off organization member access in Pinky"}
	}
	if had := l.sessions[jobID]; had != nil {
		l.mu.Unlock()
		cs.Close()
		if had.grantKey != wantKey {
			return nil, &cmdError{"CLOUD_DENIED", "task identity changed mid-session"}
		}
		return had, nil
	}
	l.sessions[jobID] = s
	l.mu.Unlock()
	return s, nil
}

func (l *Link) dropSession(jobID string, s *jobSession) {
	l.mu.Lock()
	if l.sessions[jobID] == s {
		delete(l.sessions, jobID)
	}
	l.mu.Unlock()
	go s.cs.Close()
}

// endJob ends the task's MCP session and cleans up any PC desktop/shell sessions.
func (l *Link) endJob(jobID string) {
	l.mu.Lock()
	s := l.sessions[jobID]
	delete(l.sessions, jobID)
	desk := l.Desktop
	lo := l.LocalOps
	l.mu.Unlock()
	if desk != nil {
		desk.EndJob(jobID)
	}
	if lo != nil {
		lo.EndJob(jobID)
	}
	if s == nil {
		return
	}
	l.Log.Info("vcorp: task ended", "job", jobID)
	l.releaseSession(s, "The cloud task ended without releasing the phone.")
}

func (l *Link) desktopCommand(ctx context.Context, m inMsg, targetID string, grant *jobGrant, sendReply func(bool, any, *cmdError)) {
	l.Log.Info("vcorp: desktop cmd", "cmd", m.Cmd, "job", m.JobID, "target", targetID, "grant", grant != nil)
	reply := func(ok bool, data any, e *cmdError) {
		if !ok && e != nil {
			l.Log.Warn("vcorp: desktop cmd failed", "cmd", m.Cmd, "job", m.JobID, "code", e.Code, "msg", e.Message)
		}
		sendReply(ok, data, e)
	}
	rcfg := l.runtimeCfg()
	myDeskID := DesktopID(l.machineID())
	if myDeskID == "" || !rcfg.DesktopActive() {
		reply(false, nil, &cmdError{"NO_DEVICE", "这台电脑上的 Pinky 没有开启电脑控制能力。请在 Pinky 设置中开启，或运行 pinky vcorp desktop on。"})
		return
	}
	if targetID != "" && targetID != myDeskID {
		reply(false, nil, &cmdError{"DEVICE_NOT_HERE", "设备 " + targetID + " 不在这台 Pinky 上"})
		return
	}
	var params map[string]any
	if len(m.Params) > 0 {
		if err := json.Unmarshal(m.Params, &params); err != nil {
			reply(false, nil, &cmdError{"BAD_PARAMS", "参数必须是 JSON 对象"})
			return
		}
	}
	if params == nil {
		params = map[string]any{}
	}
	jobID := m.JobID
	if jobID == "" && m.Job != nil {
		jobID = m.Job.ID
	}
	jobTitle := ""
	if m.Job != nil {
		jobTitle = m.Job.Title
	}

	if m.Cmd == "shell" || m.Cmd == "file" {
		if grant != nil {
			reply(false, nil, &cmdError{"GRANT_SCOPE", "组织成员授权任务不能使用 shell 或 file 命令"})
			return
		}
		lo := l.localOpsService()
		var (
			res map[string]any
			err error
		)
		if m.Cmd == "shell" {
			res, err = lo.RunShell(ctx, jobID, params)
		} else {
			res, err = lo.FileOp(ctx, params)
		}
		if err != nil {
			var le *localops.Error
			if errors.As(err, &le) {
				reply(false, nil, &cmdError{le.Code, le.Message})
			} else {
				reply(false, nil, &cmdError{"INTERNAL", err.Error()})
			}
			return
		}
		reply(true, res, nil)
		return
	}

	if !rcfg.DesktopOK {
		reply(false, nil, &cmdError{"NO_DEVICE", "这台电脑没有开启桌面 GUI 控制。请在 Pinky 设置中开启「桌面应用控制」，或运行 pinky vcorp desktop on。"})
		return
	}
	var deskGrant *desktop.Grant
	if grant != nil {
		if !rcfg.GrantDesk {
			reply(false, nil, &cmdError{"GRANT_OFF", "这台电脑的主人没有在 Pinky 里打开「允许组织成员操作这台电脑」"})
			return
		}
		deskGrant = &desktop.Grant{ID: grant.ID, For: grant.For}
	}
	svc := l.desktopService()
	var (
		res map[string]any
		err error
	)
	if m.Cmd == "apps" {
		res, err = svc.RequestApps(ctx, jobID, jobTitle, deskGrant, params)
	} else {
		res, err = svc.Run(ctx, jobID, jobTitle, deskGrant, params)
	}
	if err != nil {
		var de *desktop.Error
		if errors.As(err, &de) {
			reply(false, nil, &cmdError{de.Code, de.Message})
		} else {
			reply(false, nil, &cmdError{"INTERNAL", err.Error()})
		}
		return
	}
	reply(true, res, nil)
}

func (l *Link) releaseSession(s *jobSession, summary string) {
	go func() {
		// Closing alone would keep the phone a minute for a reconnect
		// that never comes: the task is over, so release it now. A task
		// that released already gets an error here, which is fine.
		s.mu.Lock()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		s.cs.CallTool(ctx, &sdk.CallToolParams{Name: "phone_release", Arguments: map[string]any{
			"outcome": "partial", "summary": summary}})
		cancel()
		s.mu.Unlock()
		s.cs.Close()
	}()
}

func (l *Link) sweep(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		l.mu.Lock()
		for id, s := range l.sessions {
			if s.mu.TryLock() {
				idle := time.Since(s.last) > sessionIdle
				s.mu.Unlock()
				if idle {
					delete(l.sessions, id)
					go s.cs.Close()
				}
			}
		}
		l.mu.Unlock()
	}
}

func (l *Link) closeSessions() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, s := range l.sessions {
		delete(l.sessions, id)
		s.cs.Close()
	}
}
