package mcp

import (
	"context"
	"crypto/subtle"
	"net"
	"net/http"
	"net/netip"
	"path"
	"strings"
	"sync/atomic"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// HTTPPath is where the Streamable HTTP endpoint is served.
const HTTPPath = "/mcp"

// httpSessionTimeout ends HTTP sessions that sent nothing for this long,
// and with them their leases; stdio sessions end when the agent exits.
const httpSessionTimeout = time.Hour

// HTTP serves MCP over Streamable HTTP (round three, decision 6), for
// agents that cannot start `pinky mcp`: on another machine, in a
// container, or a client that speaks only HTTP. Every request needs the
// agent token as a bearer token. Each MCP session is one gateway session,
// with the same first-connection approval and scopes as over stdio, under
// a name of its own (RemoteSuffix). The SDK refuses requests to a loopback
// address that name another host (DNS rebinding), but for this computer's
// own names (OwnNames), and cross-origin browser requests are refused too.
// Upload links (UploadPath) take files
// for phone_files, and download links (DownloadPath) give saved files,
// without the agent token: each link's own token is the key, for one
// file, once.
type HTTP struct {
	s       *Server
	srv     *sdk.Server
	handler http.Handler
	token   atomic.Pointer[string] // the agent token requests present
	sl      *sessionless           // clients that send no session id (sessionless.go)

	// OwnNames, when set, returns this computer's own DNS names that a
	// tunnel on this computer may forward requests under: its tailnet
	// name, such as "mac.tail1234.ts.net", for `tailscale serve` or
	// `tailscale funnel` in front of Pinky. Set it before serving.
	OwnNames func(ctx context.Context) []string
}

// HTTP returns the Streamable HTTP endpoint for the server's tools, at
// HTTPPath, accepting token.
func (s *Server) HTTP(token string) *HTTP {
	// A server of its own, so turning HTTP off can end exactly its
	// sessions, and its agents are named apart from local ones.
	srv := s.newSDK(true)
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return srv },
		&sdk.StreamableHTTPOptions{SessionTimeout: httpSessionTimeout, MaxRequestBodyBytes: maxMessage})
	mux := http.NewServeMux()
	mux.Handle(HTTPPath, http.NewCrossOriginProtection().Handler(h))
	mux.Handle(UploadPath, http.NewCrossOriginProtection().Handler(http.HandlerFunc(s.serveUpload)))
	mux.Handle(DownloadPath, http.HandlerFunc(s.serveDownload))
	web := &HTTP{s: s, srv: srv, handler: mux, sl: newSessionless()}
	web.token.Store(&token)
	return web
}

// SetToken makes every request present tok from now on, as after the
// person made a new agent token, and ends the sessions agents started with
// the old one (CloseSessions): an agent needs the new token to go on.
func (h *HTTP) SetToken(tok string) {
	h.token.Store(&tok)
	h.CloseSessions()
}

// ServeHTTP checks the bearer token, then serves MCP. Upload and download
// links need none.
func (h *HTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p := path.Clean(r.URL.Path); strings.HasPrefix(p, UploadPath) || strings.HasPrefix(p, DownloadPath) {
		h.handler.ServeHTTP(w, r)
		return
	}
	if !h.authorized(r) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="pinky"`)
		http.Error(w, "Pinky needs the agent token: send Authorization: Bearer <token>.", http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodGet && r.Header.Get(sessionIDHeader) == "" {
		// No session, no stream to offer: 405 tells a client that keeps
		// no session id to go on with POST alone, where the SDK's 400
		// would read as a failure.
		w.Header().Set("Allow", "POST")
		http.Error(w, "Pinky offers a GET stream only within a session (Mcp-Session-Id); send requests with POST.", http.StatusMethodNotAllowed)
		return
	}
	if base := linkBase(r); base != "" {
		r.Header.Set(linkBaseHeader, base)
	} else {
		r.Header.Del(linkBaseHeader)
	}
	h.ownHost(r)
	if r.Method == http.MethodPost {
		if sid := r.Header.Get(sessionIDHeader); sid != "" {
			h.sl.claim(sid)
		} else if h.serveWithoutID(w, r) {
			return
		}
	}
	h.handler.ServeHTTP(w, r)
}

// ownHost lets a request that a tunnel on this computer forwarded under one
// of this computer's own names (OwnNames) past the SDK's DNS rebinding
// check, by serving it as a request to localhost. The check refuses
// requests that reach a loopback address under another host's name, as a
// browser sends them once a page's DNS name was rebound to 127.0.0.1; but
// `tailscale serve` forwards requests to Pinky on 127.0.0.1 with the Host
// they had, this computer's tailnet name, and cannot change it.
//
// Taking that one name keeps the protection: a page can make a browser
// send a Host only for a name whose DNS its author controls, and this
// computer's tailnet name is Tailscale's (ts.net), which resolves to this
// computer's own Tailscale address only, on the tailnet only. Tailscale
// Funnel is the exception the person makes: the name then resolves on the
// internet too, to Tailscale's relays, and anyone there can send requests
// under it, which Settings shows by marking the URL as public. Every other
// name is still refused, and the request still needs the agent token.
// Links in answers use the name, from linkBase, worked out before.
func (h *HTTP) ownHost(r *http.Request) {
	if h.OwnNames == nil || !reachedLoopback(r) || loopbackHost(r.Host) {
		return
	}
	name := r.Host
	if host, _, err := net.SplitHostPort(r.Host); err == nil {
		name = host
	}
	name = strings.TrimSuffix(name, ".")
	if name == "" {
		return
	}
	for _, own := range h.OwnNames(r.Context()) {
		if own = strings.TrimSuffix(own, "."); own != "" && strings.EqualFold(name, own) {
			r.Host = "localhost"
			return
		}
	}
}

// reachedLoopback reports whether r came in at a loopback address, as the
// SDK's check sees it.
func reachedLoopback(r *http.Request) bool {
	a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	return ok && a != nil && loopbackHost(a.String())
}

// loopbackHost reports whether a host, with a port or without one, is
// localhost or a loopback address, as the SDK's check takes it.
func loopbackHost(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = strings.Trim(hostport, "[]")
	}
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

func (h *HTTP) authorized(r *http.Request) bool {
	auth := r.Header.Get("Authorization")
	scheme, tok, ok := strings.Cut(auth, " ")
	want := *h.token.Load()
	if !ok || !strings.EqualFold(scheme, "Bearer") || want == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.TrimSpace(tok)), []byte(want)) == 1
}

// CloseSessions ends every HTTP session, with their leases and approvals,
// as when the person turns remote agents off: at once, also the leases
// kept for an agent's next session.
func (h *HTTP) CloseSessions() {
	var all []*sdk.ServerSession
	for ss := range h.srv.Sessions() {
		all = append(all, ss)
	}
	for _, ss := range all {
		h.s.mu.Lock()
		gs := h.s.sessions[ss]
		h.s.mu.Unlock()
		if gs != nil {
			gs.CloseNow()
		}
		ss.Close()
	}
	h.s.g.EndKeptLeases()
	h.s.forgetDownloads()
	h.sl.reset()
}
