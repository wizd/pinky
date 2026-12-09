package tailnet

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Serve is what `tailscale serve` shares from this computer with the
// tailnet over HTTP or HTTPS, and Tailscale Funnel with the internet.
type Serve struct {
	Web []ServeWeb // by URL
}

// ServeWeb is one name, port and path `tailscale serve` answers at.
type ServeWeb struct {
	// URL is where devices on the tailnet reach it, without a final slash:
	// "https://macbook.tail1234.ts.net", or with the path it is served at,
	// "https://macbook.tail1234.ts.net/pinky".
	URL string
	// Mount is the path it is served at, as Tailscale keeps it: "/" or
	// "/pinky".
	Mount string
	// Proxy is where it forwards the requests, as Tailscale keeps it:
	// "http://127.0.0.1:7465", "localhost:7465" or "7465"; "" when it
	// serves something else, such as a folder.
	Proxy string
	// Funnel is set when Tailscale Funnel (`tailscale funnel`) gives it to
	// the whole internet too: anyone can reach it at URL, not only the
	// tailnet.
	Funnel bool
	// Foreground is set when a `tailscale serve` or `tailscale funnel`
	// command running in a terminal (without --bg) serves it, until that
	// command stops.
	Foreground bool
}

// FunnelOff returns the command that has Tailscale Funnel stop giving w to
// the internet, "" when Funnel does not, or when a command running in a
// terminal serves it (Foreground), which only stopping that command
// turns off. The command stops serving w to the tailnet too.
func (w ServeWeb) FunnelOff() string {
	if !w.Funnel || w.Foreground {
		return ""
	}
	u, err := url.Parse(w.URL)
	if err != nil || u.Scheme != "https" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	cmd := "tailscale funnel --https=" + port
	if w.Mount != "" && w.Mount != "/" {
		// Only w's path, not the others the port serves; Funnel goes off
		// with the last of them.
		cmd += " --set-path=" + shellWord(w.Mount)
	}
	return cmd + " off"
}

// shellWord quotes s for a shell when it holds more than letters, digits
// and the punctuation of a plain path.
func shellWord(s string) string {
	plain := strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-~", r))
	}) < 0
	if plain {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Forwarding returns the URL at which `tailscale serve` forwards requests
// to a plain HTTP server on this computer listening at addr (such as
// "127.0.0.1:7465"), "" when it does not. An HTTPS URL comes first.
func (s Serve) Forwarding(addr string) string {
	w, _ := s.forwarding(addr, false)
	return w.URL
}

// ForwardingWeb is Forwarding's ServeWeb, and whether there is one; one
// Tailscale Funnel gives to the internet comes first, so that whoever
// shows it can say the server is public.
func (s Serve) ForwardingWeb(addr string) (ServeWeb, bool) {
	return s.forwarding(addr, true)
}

func (s Serve) forwarding(addr string, funnelFirst bool) (ServeWeb, bool) {
	lhost, lport, err := net.SplitHostPort(addr)
	if err != nil {
		return ServeWeb{}, false
	}
	var found ServeWeb
	best := 0 // found's rank: 0 none, 1 any, 2 HTTPS, 3 Funnel
	for _, w := range s.Web {
		host, port, ok := proxyTarget(w.Proxy)
		if !ok || port != lport || !sameHost(host, lhost) {
			continue
		}
		rank := 1
		if strings.HasPrefix(w.URL, "https://") {
			rank = 2
		}
		if funnelFirst && w.Funnel {
			rank = 3
		}
		if rank > best {
			found, best = w, rank
		}
	}
	return found, best > 0
}

// proxyTarget returns the host and port a serve handler's Proxy forwards
// to over plain HTTP: "7465" (Tailscale's shorthand for 127.0.0.1),
// "localhost:7465" or "http://127.0.0.1:7465", at the root path.
func proxyTarget(p string) (host, port string, ok bool) {
	if p == "" {
		return "", "", false
	}
	if n, err := strconv.Atoi(p); err == nil && n > 0 && n < 65536 {
		return "127.0.0.1", p, true
	}
	if !strings.Contains(p, "://") {
		p = "http://" + p
	}
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "http" || u.Port() == "" || (u.Path != "" && u.Path != "/") {
		return "", "", false
	}
	return u.Hostname(), u.Port(), true
}

// sameHost reports whether a proxy forwarding to host reaches a server
// listening on lhost: the same host, or a loopback one for a server on
// loopback or on every address.
func sameHost(host, lhost string) bool {
	if strings.EqualFold(host, lhost) {
		return true
	}
	if !loopback(host) {
		return false
	}
	if lhost == "" || loopback(lhost) {
		return true
	}
	ip, err := netip.ParseAddr(lhost)
	return err == nil && ip.IsUnspecified()
}

func loopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// ReadServe returns what `tailscale serve` shares from this computer, with
// Default's command line. It only reads; Pinky never changes it.
func ReadServe(ctx context.Context) (Serve, error) { return Default.Serve(ctx) }

// Serve returns what `tailscale serve` shares from this computer: nothing
// when it shares nothing, or Tailscale does not run.
func (r *Reader) Serve(ctx context.Context) (Serve, error) {
	find := r.Find
	if find == nil {
		find = findCommand
	}
	path, err := find()
	if err != nil {
		return Serve{}, err
	}
	run := r.Run
	if run == nil {
		run = runCommand
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, err := run(ctx, path, "serve", "status", "--json")
	if err != nil {
		return Serve{}, fmt.Errorf("tailscale serve status: %s", commandError(err, out))
	}
	return ParseServe(out)
}

// rawServe is the part of `tailscale serve status --json` (ipn.ServeConfig)
// Pinky reads. Foreground has what `tailscale serve` or `tailscale funnel`
// without --bg serves while it runs. AllowFunnel has the "name:port"s
// Tailscale Funnel gives to the internet.
type rawServe struct {
	TCP map[string]*struct {
		HTTPS bool
		HTTP  bool
	}
	Web map[string]*struct {
		Handlers map[string]*struct{ Proxy string }
	}
	AllowFunnel map[string]bool
	Foreground  map[string]*rawServe
}

// ParseServe reads the output of `tailscale serve status --json`.
func ParseServe(b []byte) (Serve, error) {
	var raw rawServe
	if err := json.Unmarshal(b, &raw); err != nil {
		return Serve{}, err
	}
	// Tailscale lets the internet in at a name and port when the config or
	// any foreground one allows it (ipn.ServeConfig.HasFunnelForTarget).
	funnel := map[string]bool{}
	raw.funnel(funnel)
	for _, fg := range raw.Foreground {
		if fg != nil {
			fg.funnel(funnel)
		}
	}
	var s Serve
	raw.add(&s, funnel, false)
	for _, fg := range raw.Foreground {
		if fg != nil {
			fg.add(&s, funnel, true)
		}
	}
	slices.SortFunc(s.Web, func(a, b ServeWeb) int { return strings.Compare(a.URL, b.URL) })
	return s, nil
}

// funnel adds the names and ports raw lets the internet in at to on.
func (raw *rawServe) funnel(on map[string]bool) {
	for hostport, allow := range raw.AllowFunnel {
		if host, port, err := net.SplitHostPort(hostport); err == nil && allow {
			on[funnelKey(host, port)] = true
		}
	}
}

// funnelKey is how ParseServe looks up whether Funnel is on at a name and
// port: the name in lower case, without a final dot.
func funnelKey(host, port string) string {
	return net.JoinHostPort(strings.ToLower(strings.TrimSuffix(host, ".")), port)
}

func (raw *rawServe) add(s *Serve, funnel map[string]bool, foreground bool) {
	for hostport, web := range raw.Web {
		host, port, err := net.SplitHostPort(hostport)
		if err != nil || web == nil {
			continue
		}
		tcp := raw.TCP[port]
		if tcp == nil {
			continue
		}
		base := ""
		switch {
		case tcp.HTTPS && port == "443":
			base = "https://" + host
		case tcp.HTTPS:
			base = "https://" + net.JoinHostPort(host, port)
		case tcp.HTTP && port == "80":
			base = "http://" + host
		case tcp.HTTP:
			base = "http://" + net.JoinHostPort(host, port)
		default:
			continue
		}
		public := tcp.HTTPS && funnel[funnelKey(host, port)] // Funnel takes only HTTPS
		for mount, h := range web.Handlers {
			if h == nil || !strings.HasPrefix(mount, "/") {
				continue
			}
			s.Web = append(s.Web, ServeWeb{URL: base + strings.TrimSuffix(mount, "/"), Mount: mount, Proxy: h.Proxy,
				Funnel: public, Foreground: foreground})
		}
	}
}
