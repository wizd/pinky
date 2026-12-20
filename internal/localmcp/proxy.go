// Package localmcp implements Pinky's local Streamable HTTP MCP gateway proxy.
//
// It lets Maker cloud tasks call local MCP servers (such as WeChat or local
// tools on 127.0.0.1) directly through Pinky's authenticated WSS link, without
// keeping Chrome open. Endpoints, API keys, and upstream MCP Session IDs stay
// strictly local and are never returned to the cloud.
package localmcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	protocolVersion = "2025-11-25"
	maxServices     = 8
	maxTools        = 64
	maxSessions     = 24
	maxReplyBytes   = 192 * 1024
	httpTimeout     = 15 * time.Second
	sessionIdleTTL  = 10 * time.Minute
)

var serviceIDRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// ServiceConfig describes one locally registered Streamable HTTP MCP server.
type ServiceConfig struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	URL          string   `json:"url"`
	AuthType     string   `json:"authType,omitempty"`     // "" | "bearer" | "x-api-key"
	APIKey       string   `json:"apiKey,omitempty"`       // kept local only
	AllowedTools []string `json:"allowedTools,omitempty"` // empty => allow all tools
}

// Validate checks a ServiceConfig before saving or calling it.
func (s ServiceConfig) Validate() error {
	if !serviceIDRe.MatchString(s.ID) {
		return fmt.Errorf("invalid service id %q (must match ^[a-z][a-z0-9_-]{0,31}$)", s.ID)
	}
	u, err := url.Parse(strings.TrimSpace(s.URL))
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid MCP URL: %q", s.URL)
	}
	if u.User != nil {
		return errors.New("MCP URL must not embed credentials")
	}
	switch u.Scheme {
	case "https":
	case "http":
		h := u.Hostname()
		if h != "127.0.0.1" && h != "::1" && h != "localhost" {
			return fmt.Errorf("HTTP MCP endpoints are only allowed on loopback (127.0.0.1 / ::1), got %q", h)
		}
	default:
		return fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
	switch strings.ToLower(strings.TrimSpace(s.AuthType)) {
	case "", "bearer", "x-api-key":
	default:
		return fmt.Errorf("unsupported authType %q (use bearer or x-api-key)", s.AuthType)
	}
	return nil
}

type upstreamSession struct {
	service   ServiceConfig
	sessionID string
	nextID    int
	last      time.Time
	mu        sync.Mutex
}

// Proxy dispatches cloud `local_mcp` operations to configured local MCP servers.
type Proxy struct {
	getServices func() []ServiceConfig
	client      *http.Client

	mu       sync.Mutex
	sessions map[string]*upstreamSession // key: lease + "\x00" + serviceID
}

// NewProxy creates a local MCP proxy backed by a dynamic ServiceConfig getter.
func NewProxy(getServices func() []ServiceConfig) *Proxy {
	if getServices == nil {
		getServices = func() []ServiceConfig { return nil }
	}
	return &Proxy{
		getServices: getServices,
		client:      &http.Client{Timeout: httpTimeout},
		sessions:    map[string]*upstreamSession{},
	}
}

// Clear drops all cached upstream sessions (e.g. on disconnect or config change).
func (p *Proxy) Clear() {
	p.mu.Lock()
	p.sessions = map[string]*upstreamSession{}
	p.mu.Unlock()
}

func (p *Proxy) findService(id string) (ServiceConfig, bool) {
	for _, s := range p.getServices() {
		if s.ID == id && s.Validate() == nil {
			return s, true
		}
	}
	return ServiceConfig{}, false
}

// Execute runs one local_mcp operation (`services`, `list`, `call`, `close`)
// and returns either (data, "") or (nil, fixedErrorCode).
func (p *Proxy) Execute(ctx context.Context, params map[string]any) (map[string]any, string) {
	op := strOf(params["op"])
	switch op {
	case "services":
		all := p.getServices()
		ids := make([]string, 0, min(len(all), maxServices))
		svcs := make([]map[string]string, 0, min(len(all), maxServices))
		for _, s := range all {
			if len(ids) >= maxServices {
				break
			}
			if s.Validate() != nil {
				continue
			}
			name := strings.TrimSpace(s.Name)
			if name == "" {
				name = s.ID
			}
			ids = append(ids, s.ID)
			svcs = append(svcs, map[string]string{"id": s.ID, "name": name})
		}
		return map[string]any{"ids": ids, "services": svcs}, ""

	case "close":
		lease := strOf(params["lease"])
		svcID := strOf(params["service"])
		if lease != "" && svcID != "" {
			p.dropSession(lease + "\x00" + svcID)
		}
		return map[string]any{"closed": true}, ""

	case "list":
		lease := strOf(params["lease"])
		svcID := strOf(params["service"])
		if lease == "" || !serviceIDRe.MatchString(svcID) {
			return nil, "not_configured"
		}
		svc, ok := p.findService(svcID)
		if !ok {
			return nil, "not_configured"
		}
		sess, code := p.getOrOpen(ctx, lease, svc)
		if code != "" {
			return nil, code
		}
		tools, code := p.listTools(ctx, sess)
		if code != "" {
			return nil, code
		}
		return map[string]any{"tools": tools}, ""

	case "call":
		lease := strOf(params["lease"])
		svcID := strOf(params["service"])
		toolName := strOf(params["name"])
		if lease == "" || !serviceIDRe.MatchString(svcID) || toolName == "" {
			return nil, "not_configured"
		}
		svc, ok := p.findService(svcID)
		if !ok {
			return nil, "not_configured"
		}
		if len(svc.AllowedTools) > 0 && !slices.Contains(svc.AllowedTools, toolName) {
			return nil, "tool_not_allowed"
		}
		sess, code := p.getOrOpen(ctx, lease, svc)
		if code != "" {
			return nil, code
		}
		args, _ := params["args"].(map[string]any)
		if args == nil {
			args = map[string]any{}
		}
		res, code := p.callTool(ctx, sess, toolName, args)
		if code != "" {
			return nil, code
		}
		return res, ""

	default:
		return nil, "upstream_protocol"
	}
}

func (p *Proxy) dropSession(key string) {
	p.mu.Lock()
	delete(p.sessions, key)
	p.mu.Unlock()
}

func (p *Proxy) getOrOpen(ctx context.Context, lease string, svc ServiceConfig) (*upstreamSession, string) {
	key := lease + "\x00" + svc.ID
	p.mu.Lock()
	now := time.Now()
	for k, s := range p.sessions {
		if now.Sub(s.last) > sessionIdleTTL {
			delete(p.sessions, k)
		}
	}
	if s, ok := p.sessions[key]; ok {
		if s.service.URL == svc.URL && s.service.APIKey == svc.APIKey && s.service.AuthType == svc.AuthType {
			s.last = now
			p.mu.Unlock()
			return s, ""
		}
		delete(p.sessions, key)
	}
	if len(p.sessions) >= maxSessions {
		p.mu.Unlock()
		return nil, "busy"
	}
	s := &upstreamSession{service: svc, nextID: 1, last: now}
	p.sessions[key] = s
	p.mu.Unlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if code := p.initializeLocked(ctx, s); code != "" {
		p.dropSession(key)
		return nil, code
	}
	return s, ""
}

func (p *Proxy) initializeLocked(ctx context.Context, s *upstreamSession) string {
	initParams := map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "pinky-local-mcp", "version": "1.0.0"},
	}
	_, status, code := p.rpcLocked(ctx, s, "initialize", initParams, true)
	if code != "" {
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return "upstream_auth"
		}
		return code
	}
	// Fire notifications/initialized (best effort).
	_ = p.notifyLocked(ctx, s, "notifications/initialized")
	return ""
}

func (p *Proxy) listTools(ctx context.Context, s *upstreamSession) ([]any, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last = time.Now()
	var all []any
	cursor := ""
	for page := 0; page < 8; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		res, status, code := p.rpcLocked(ctx, s, "tools/list", params, false)
		if status == http.StatusNotFound {
			s.sessionID = ""
			if ic := p.initializeLocked(ctx, s); ic != "" {
				return nil, ic
			}
			res, _, code = p.rpcLocked(ctx, s, "tools/list", params, false)
		}
		if code != "" {
			return nil, code
		}
		tools, _ := res["tools"].([]any)
		for _, item := range tools {
			tm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			name := strOf(tm["name"])
			if name == "" {
				continue
			}
			if len(s.service.AllowedTools) > 0 && !slices.Contains(s.service.AllowedTools, name) {
				continue
			}
			all = append(all, tm)
			if len(all) >= maxTools {
				return all, ""
			}
		}
		cursor = strOf(res["nextCursor"])
		if cursor == "" {
			break
		}
	}
	return all, ""
}

func (p *Proxy) callTool(ctx context.Context, s *upstreamSession, name string, args map[string]any) (map[string]any, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last = time.Now()
	params := map[string]any{"name": name, "arguments": args}
	res, status, code := p.rpcLocked(ctx, s, "tools/call", params, false)
	if status == http.StatusNotFound {
		s.sessionID = ""
		if ic := p.initializeLocked(ctx, s); ic != "" {
			return nil, ic
		}
		res, _, code = p.rpcLocked(ctx, s, "tools/call", params, false)
	}
	if code != "" {
		return nil, code
	}
	return res, ""
}

func (p *Proxy) notifyLocked(ctx context.Context, s *upstreamSession, method string) error {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.service.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	p.applyHeaders(req, s)
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	return nil
}

func (p *Proxy) applyHeaders(req *http.Request, s *upstreamSession) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", protocolVersion)
	if s.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", s.sessionID)
	}
	if s.service.APIKey != "" {
		switch strings.ToLower(strings.TrimSpace(s.service.AuthType)) {
		case "x-api-key":
			req.Header.Set("X-API-Key", s.service.APIKey)
		default:
			req.Header.Set("Authorization", "Bearer "+s.service.APIKey)
		}
	}
}

func (p *Proxy) rpcLocked(ctx context.Context, s *upstreamSession, method string, params map[string]any, captureSession bool) (map[string]any, int, string) {
	id := s.nextID
	s.nextID++
	payload := map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, "upstream_protocol"
	}
	if len(body) > 64*1024 {
		return nil, 0, "too_large"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.service.URL, bytes.NewReader(body))
	if err != nil {
		return nil, 0, "upstream_unreachable"
	}
	p.applyHeaders(req, s)

	resp, err := p.client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || strings.Contains(strings.ToLower(err.Error()), "timeout") {
			return nil, 0, "upstream_timeout"
		}
		return nil, 0, "upstream_unreachable"
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, resp.StatusCode, "upstream_auth"
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, resp.StatusCode, "upstream_session"
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, resp.StatusCode, "upstream_protocol"
	}
	if captureSession {
		if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
			s.sessionID = sid
		}
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReplyBytes+1))
	if err != nil {
		return nil, resp.StatusCode, "upstream_protocol"
	}
	if len(raw) > maxReplyBytes {
		return nil, resp.StatusCode, "too_large"
	}

	// Refuse accidental echo of local secret credentials or long session IDs.
	if leaksSecret(raw, s.service.APIKey, s.sessionID) {
		return nil, resp.StatusCode, "upstream_protocol"
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	var msg map[string]any
	if strings.Contains(ct, "text/event-stream") {
		msg = parseSSEForID(raw, id)
	} else {
		_ = json.Unmarshal(raw, &msg)
	}
	if msg == nil {
		return nil, resp.StatusCode, "upstream_protocol"
	}
	if msg["error"] != nil {
		return nil, resp.StatusCode, "upstream_protocol"
	}
	result, ok := msg["result"].(map[string]any)
	if !ok {
		return nil, resp.StatusCode, "upstream_protocol"
	}
	return result, resp.StatusCode, ""
}

func parseSSEForID(raw []byte, wantID int) map[string]any {
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), maxReplyBytes+1024)
	var dataLines []string
	var matched map[string]any
	flush := func() {
		if len(dataLines) == 0 {
			return
		}
		joined := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		var obj map[string]any
		if json.Unmarshal([]byte(joined), &obj) == nil && obj != nil {
			if fid, ok := obj["id"].(float64); ok && int(fid) == wantID {
				matched = obj
			}
		}
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			flush()
			if matched != nil {
				return matched
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	flush()
	return matched
}

func leaksSecret(raw []byte, apiKey, sessionID string) bool {
	if len(apiKey) >= 8 && bytes.Contains(raw, []byte(apiKey)) {
		return true
	}
	if len(sessionID) >= 16 && bytes.Contains(raw, []byte(sessionID)) {
		return true
	}
	return false
}

func strOf(v any) string {
	s, _ := v.(string)
	return s
}
