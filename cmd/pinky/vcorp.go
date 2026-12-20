package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DIYgod/pinky/internal/api"
	"github.com/DIYgod/pinky/internal/demo"
	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/gateway"
	"github.com/DIYgod/pinky/internal/localmcp"
	"github.com/DIYgod/pinky/internal/localops"
	"github.com/DIYgod/pinky/internal/mcp"
	"github.com/DIYgod/pinky/internal/policy"
	"github.com/DIYgod/pinky/internal/vcorplink"
	"github.com/DIYgod/pinky/ui"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// runVcorp pairs this Pinky with a VCorp Super Agent account and relays the
// account's cloud tasks to the phones and this computer (internal/vcorplink).
//
//	pinky vcorp pair <code> --origin https://maker.example.com
//	pinky vcorp run
//	pinky vcorp status
//	pinky vcorp grant [on|off]
//	pinky vcorp desktop [on|off|auto on|auto off|full on|full off|grant on|grant off]
//	pinky vcorp localops [off|workspace|full]
//	pinky vcorp workspace add <path> [--name <name>] | list | remove <id-or-name>
//	pinky vcorp mcp add <id> <url> [--name <name>] [--key <key>] [--header bearer|x-api-key] [--tools t1,t2] | list | remove <id>
//	pinky vcorp unpair
func runVcorp(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: pinky vcorp pair <code> --origin <url> | run | status | grant [on|off] | desktop [...] | localops [...] | workspace [...] | mcp [...] | unpair")
	}
	dirs, err := api.DefaultDirs()
	if err != nil {
		return err
	}
	file := vcorplink.File(dirs.Config)
	if f := os.Getenv("PINKY_VCORP_CONFIG"); f != "" {
		file = f // tests pair a second time without touching the real pairing
	}
	switch args[0] {
	case "pair":
		return vcorpPair(dirs.Config, file, args[1:])
	case "run":
		return vcorpRun(dirs, file, args[1:])
	case "status":
		c, err := vcorplink.Load(file)
		if errors.Is(err, fs.ErrNotExist) {
			fmt.Println("not paired")
			return nil
		}
		if err != nil {
			return err
		}
		grant := "off"
		if c.GrantOK {
			grant = "on"
		}
		desk := "off"
		if c.DesktopOK {
			desk = "on"
			if c.DesktopFull {
				desk = "on (full)"
			} else if c.DesktopAuto {
				desk = "on (auto)"
			}
		}
		lo := c.LocalOpsConfig()
		fmt.Printf("paired with %s on %s as %s (%s)\n", c.Account, c.Origin, c.Name, c.DeviceID)
		fmt.Printf("  phone org sharing: %s\n", grant)
		fmt.Printf("  desktop GUI: %s (org sharing: %v)\n", desk, c.GrantDesk)
		fmt.Printf("  local ops: shell=%s, file=%s, workspaces=%d\n", lo.ShellMode, lo.FileMode, len(lo.Workspaces))
		for _, w := range lo.Workspaces {
			fmt.Printf("    - %s  %s  (%s)\n", w.ID, w.Name, w.Path)
		}
		fmt.Printf("  local MCP services: %d\n", len(c.LocalMCP))
		for _, s := range c.LocalMCP {
			fmt.Printf("    - %s  %s  (%s)\n", s.ID, s.Name, s.URL)
		}
		return nil
	case "grant":
		return vcorpGrant(file, args[1:])
	case "desktop":
		return vcorpDesktop(dirs.Config, file, args[1:])
	case "localops":
		return vcorpLocalOps(dirs.Config, file, args[1:])
	case "workspace":
		return vcorpWorkspace(dirs.Config, file, args[1:])
	case "mcp":
		return vcorpLocalMCP(file, args[1:])
	case "unpair":
		if err := vcorplink.Remove(file); err != nil {
			return err
		}
		fmt.Println("unpaired here; remove it on the platform's device page too")
		return nil
	}
	return fmt.Errorf("unknown: pinky vcorp %s", args[0])
}

func parseBoolArg(s string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "on", "true", "1":
		return true, true
	case "off", "false", "0":
		return false, true
	default:
		return false, false
	}
}

func vcorpDesktop(configDir, file string, args []string) error {
	c, err := vcorplink.Load(file)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("not paired: run pinky vcorp pair first")
	}
	if err != nil {
		return err
	}
	if c.MachineID == "" {
		c.MachineID = vcorplink.EnsureMachineID(configDir)
	}
	if len(args) == 0 {
		fmt.Printf("desktop GUI: %v (auto=%v, full=%v, grantDesk=%v, machine=%s)\n", c.DesktopOK, c.DesktopAuto, c.DesktopFull, c.GrantDesk, c.MachineID)
		return nil
	}
	switch strings.ToLower(args[0]) {
	case "on", "off", "true", "false", "1", "0":
		v, _ := parseBoolArg(args[0])
		c.DesktopOK = v
	case "auto":
		if len(args) < 2 {
			return errors.New("usage: pinky vcorp desktop auto on|off")
		}
		v, ok := parseBoolArg(args[1])
		if !ok {
			return errors.New("usage: pinky vcorp desktop auto on|off")
		}
		c.DesktopAuto = v
	case "full":
		if len(args) < 2 {
			return errors.New("usage: pinky vcorp desktop full on|off")
		}
		v, ok := parseBoolArg(args[1])
		if !ok {
			return errors.New("usage: pinky vcorp desktop full on|off")
		}
		c.DesktopFull = v
		if v {
			c.DesktopOK = true
		}
	case "grant":
		if len(args) < 2 {
			return errors.New("usage: pinky vcorp desktop grant on|off")
		}
		v, ok := parseBoolArg(args[1])
		if !ok {
			return errors.New("usage: pinky vcorp desktop grant on|off")
		}
		c.GrantDesk = v
	default:
		return errors.New("usage: pinky vcorp desktop [on|off|auto on|off|full on|off|grant on|off]")
	}
	if err := vcorplink.Save(file, c); err != nil {
		return err
	}
	fmt.Printf("desktop GUI: %v (auto=%v, full=%v, grantDesk=%v)\n", c.DesktopOK, c.DesktopAuto, c.DesktopFull, c.GrantDesk)
	return nil
}

func vcorpLocalOps(configDir, file string, args []string) error {
	c, err := vcorplink.Load(file)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("not paired: run pinky vcorp pair first")
	}
	if err != nil {
		return err
	}
	if c.MachineID == "" {
		c.MachineID = vcorplink.EnsureMachineID(configDir)
	}
	if len(args) == 0 {
		lo := c.LocalOpsConfig()
		fmt.Printf("local ops: shell=%s, file=%s\n", lo.ShellMode, lo.FileMode)
		return nil
	}
	if !strings.HasPrefix(args[0], "-") {
		if !localops.ValidMode(args[0]) {
			return errors.New("usage: pinky vcorp localops off|workspace|full")
		}
		m := localops.NormalizeMode(args[0])
		c.ShellMode = m
		c.FileMode = m
	} else {
		fl := flag.NewFlagSet("pinky vcorp localops", flag.ContinueOnError)
		sh := fl.String("shell", "", "off|workspace|full")
		fi := fl.String("file", "", "off|workspace|full")
		if err := fl.Parse(args); err != nil {
			return err
		}
		if *sh != "" {
			if !localops.ValidMode(*sh) {
				return errors.New("--shell must be off, workspace, or full")
			}
			c.ShellMode = localops.NormalizeMode(*sh)
		}
		if *fi != "" {
			if !localops.ValidMode(*fi) {
				return errors.New("--file must be off, workspace, or full")
			}
			c.FileMode = localops.NormalizeMode(*fi)
		}
	}
	if err := vcorplink.Save(file, c); err != nil {
		return err
	}
	lo := c.LocalOpsConfig()
	fmt.Printf("local ops: shell=%s, file=%s\n", lo.ShellMode, lo.FileMode)
	return nil
}

func vcorpWorkspace(configDir, file string, args []string) error {
	c, err := vcorplink.Load(file)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("not paired: run pinky vcorp pair first")
	}
	if err != nil {
		return err
	}
	if c.MachineID == "" {
		c.MachineID = vcorplink.EnsureMachineID(configDir)
	}
	if len(args) == 0 || args[0] == "list" {
		if len(c.Workspaces) == 0 {
			fmt.Println("no workspaces configured (use: pinky vcorp workspace add <path>)")
			return nil
		}
		for _, w := range c.Workspaces {
			fmt.Printf("%s  %s  %s\n", w.ID, w.Name, w.Path)
		}
		return nil
	}
	switch args[0] {
	case "add":
		fl := flag.NewFlagSet("pinky vcorp workspace add", flag.ContinueOnError)
		name := fl.String("name", "", "display name for the workspace")
		rawPath := ""
		rest := args[1:]
		if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
			rawPath, rest = rest[0], rest[1:]
		}
		if err := fl.Parse(rest); err != nil {
			return err
		}
		if rawPath == "" && fl.NArg() > 0 {
			rawPath = fl.Arg(0)
		}
		if rawPath == "" {
			return errors.New("usage: pinky vcorp workspace add <path> [--name <name>]")
		}
		abs, err := filepath.Abs(rawPath)
		if err != nil {
			return err
		}
		st, err := os.Stat(abs)
		if err != nil || !st.IsDir() {
			return fmt.Errorf("not an existing directory: %s", abs)
		}
		id := vcorplink.EnsureWorkspace(c, abs, *name)
		if err := vcorplink.Save(file, c); err != nil {
			return err
		}
		fmt.Printf("workspace ready: %s (%s)\n", id, abs)
		return nil
	case "remove", "rm":
		if len(args) < 2 {
			return errors.New("usage: pinky vcorp workspace remove <id-or-name>")
		}
		target := strings.TrimSpace(args[1])
		next := make([]localops.Workspace, 0, len(c.Workspaces))
		removed := false
		for _, w := range c.Workspaces {
			if w.ID == target || strings.EqualFold(w.Name, target) {
				removed = true
				continue
			}
			next = append(next, w)
		}
		if !removed {
			return fmt.Errorf("workspace not found: %s", target)
		}
		c.Workspaces = next
		if err := vcorplink.Save(file, c); err != nil {
			return err
		}
		fmt.Printf("removed workspace %s\n", target)
		return nil
	default:
		return errors.New("usage: pinky vcorp workspace add <path> [--name <name>] | list | remove <id-or-name>")
	}
}

func vcorpLocalMCP(file string, args []string) error {
	c, err := vcorplink.Load(file)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("not paired: run pinky vcorp pair first")
	}
	if err != nil {
		return err
	}
	if len(args) == 0 || args[0] == "list" {
		if len(c.LocalMCP) == 0 {
			fmt.Println("no local MCP services configured (use: pinky vcorp mcp add <id> <url>)")
			return nil
		}
		for _, s := range c.LocalMCP {
			auth := s.AuthType
			if auth == "" {
				auth = "none"
			}
			fmt.Printf("%s  %s  %s  auth=%s\n", s.ID, s.Name, s.URL, auth)
		}
		return nil
	}
	switch args[0] {
	case "add":
		fl := flag.NewFlagSet("pinky vcorp mcp add", flag.ContinueOnError)
		name := fl.String("name", "", "display name")
		apiKey := fl.String("key", "", "optional API key (kept local)")
		header := fl.String("header", "", "auth header type: bearer | x-api-key")
		tools := fl.String("tools", "", "comma-separated tool allowlist (empty = all)")
		var pos []string
		rest := args[1:]
		for len(rest) > 0 && !strings.HasPrefix(rest[0], "-") && len(pos) < 2 {
			pos = append(pos, rest[0])
			rest = rest[1:]
		}
		if err := fl.Parse(rest); err != nil {
			return err
		}
		pos = append(pos, fl.Args()...)
		if len(pos) < 2 {
			return errors.New("usage: pinky vcorp mcp add <id> <url> [--name <name>] [--key <key>] [--header bearer|x-api-key] [--tools t1,t2]")
		}
		id, rawURL := strings.TrimSpace(pos[0]), strings.TrimSpace(pos[1])
		label := strings.TrimSpace(*name)
		if label == "" {
			label = id
		}
		authType := strings.ToLower(strings.TrimSpace(*header))
		if *apiKey != "" && authType == "" {
			authType = "bearer"
		}
		var allow []string
		for _, t := range strings.Split(*tools, ",") {
			if t = strings.TrimSpace(t); t != "" {
				allow = append(allow, t)
			}
		}
		svc := localmcp.ServiceConfig{
			ID:           id,
			Name:         label,
			URL:          rawURL,
			AuthType:     authType,
			APIKey:       *apiKey,
			AllowedTools: allow,
		}
		if err := svc.Validate(); err != nil {
			return err
		}
		replaced := false
		for i := range c.LocalMCP {
			if c.LocalMCP[i].ID == id {
				c.LocalMCP[i] = svc
				replaced = true
				break
			}
		}
		if !replaced {
			c.LocalMCP = append(c.LocalMCP, svc)
		}
		if err := vcorplink.Save(file, c); err != nil {
			return err
		}
		fmt.Printf("local MCP service saved: %s (%s)\n", svc.ID, svc.URL)
		return nil
	case "remove", "rm":
		if len(args) < 2 {
			return errors.New("usage: pinky vcorp mcp remove <id>")
		}
		target := strings.TrimSpace(args[1])
		next := make([]localmcp.ServiceConfig, 0, len(c.LocalMCP))
		removed := false
		for _, s := range c.LocalMCP {
			if s.ID == target {
				removed = true
				continue
			}
			next = append(next, s)
		}
		if !removed {
			return fmt.Errorf("local MCP service not found: %s", target)
		}
		c.LocalMCP = next
		if err := vcorplink.Save(file, c); err != nil {
			return err
		}
		fmt.Printf("removed local MCP service %s\n", target)
		return nil
	default:
		return errors.New("usage: pinky vcorp mcp add <id> <url> [--name <name>] [--key <key>] [--header bearer|x-api-key] [--tools t1,t2] | list | remove <id>")
	}
}

func vcorpGrant(file string, args []string) error {
	c, err := vcorplink.Load(file)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("not paired: run pinky vcorp pair first")
	}
	if err != nil {
		return err
	}
	if len(args) == 0 {
		if c.GrantOK {
			fmt.Println("organization sharing: on")
		} else {
			fmt.Println("organization sharing: off")
		}
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "on", "true", "1":
		c.GrantOK = true
	case "off", "false", "0":
		c.GrantOK = false
	default:
		return errors.New("usage: pinky vcorp grant [on|off]")
	}
	if err := vcorplink.Save(file, c); err != nil {
		return err
	}
	if c.GrantOK {
		fmt.Println("organization sharing: on")
	} else {
		fmt.Println("organization sharing: off")
	}
	return nil
}

func vcorpPair(configDir, file string, args []string) error {
	fs := flag.NewFlagSet("pinky vcorp pair", flag.ContinueOnError)
	origin := fs.String("origin", "", "the platform's address, https://…")
	name := fs.String("name", "", "the name the platform shows (default: this computer's name)")
	yes := fs.Bool("yes", false, "pair without asking to confirm the account")
	code := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		code, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if code == "" && fs.NArg() > 0 {
		code = fs.Arg(0)
	}
	if code == "" || *origin == "" {
		return errors.New("usage: pinky vcorp pair <code> --origin https://…")
	}
	o, err := vcorplink.NormOrigin(*origin)
	if err != nil {
		return err
	}
	ctx := context.Background()
	account, err := vcorplink.Claim(ctx, o, code)
	if err != nil {
		return err
	}
	if !*yes {
		fmt.Printf("Pair Pinky with %s on %s? Its cloud tasks will be able to use your phones (approvals stay in Pinky). [y/N] ", account, o)
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return errors.New("not paired")
		}
	}
	n := *name
	if n == "" {
		host, _ := os.Hostname()
		n = "Pinky · " + host
	}
	c, err := vcorplink.Pair(ctx, o, code, n)
	if err != nil {
		return err
	}
	c.MachineID = vcorplink.EnsureMachineID(configDir)
	if err := vcorplink.Save(file, c); err != nil {
		return err
	}
	fmt.Printf("paired with %s as %s; Pinky links to the platform while it runs\n", c.Account, c.DeviceID)
	return nil
}

func vcorpRun(dirs api.Dirs, file string, args []string) error {
	fl := flag.NewFlagSet("pinky vcorp run", flag.ContinueOnError)
	verbose := fl.Bool("v", false, "log more")
	fake := fl.Bool("fake", false, "relay to a private gateway with fake phones instead of the running Pinky")
	if err := fl.Parse(args); err != nil {
		return err
	}
	c, err := vcorplink.Load(file)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("not paired: run pinky vcorp pair first")
	}
	if err != nil {
		return err
	}
	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	var host vcorplink.Host
	if *fake {
		providers, _ := demo.World()
		pol := policy.Default()
		for cat, e := range demo.PolicyApps() {
			pol.AddApps(cat, e)
		}
		g, err := gateway.New(gateway.Options{Providers: providers, Policy: pol, Logger: log, TrustNewAgents: true})
		if err != nil {
			return err
		}
		defer g.Close()
		host = &vcorplink.GatewayHost{G: g, MCP: mcp.New(g, version)}
	} else {
		// A Pinky that keeps the link itself already connects: a second
		// connection would push it off the platform.
		if ctl, err := api.DialControl(dirs); err == nil {
			own := slices.Contains(ctl.Reply.Features, vcorplink.Feature)
			ctl.Close()
			if own {
				return errors.New("the Pinky app already links to the platform while it runs; nothing to start (see pinky vcorp status)")
			}
		}
		tok, err := api.EnsureToken(dirs.TokenFile())
		if err != nil {
			return err
		}
		host = &socketHost{dirs: dirs, token: tok}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	l := &vcorplink.Link{Cfg: c, Host: host, MachineID: vcorplink.EnsureMachineID(dirs.Config), Version: version, Platform: hostPlatform(), Log: log}
	err = l.Run(ctx)
	if errors.Is(err, vcorplink.ErrRevoked) {
		vcorplink.Remove(file)
		return errors.New("the platform removed this Pinky; pair again to reconnect")
	}
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// StartVcorp keeps this gateway linked to the VCorp account it is paired
// with (`pinky vcorp pair`), in the background until ctx ends. Fake phones
// are never offered to the platform.
func (r *runningGateway) StartVcorp(ctx context.Context) {
	if r.fake {
		return
	}
	file := vcorplink.File(r.Dirs.Config)
	host := &vcorplink.GatewayHost{G: r.G, MCP: r.MCP}
	machineID := vcorplink.EnsureMachineID(r.Dirs.Config)
	go vcorplink.Supervise(ctx, file, func(c *vcorplink.Config) *vcorplink.Link {
		id := c.DeviceID
		l := &vcorplink.Link{Cfg: c, Host: host, MachineID: machineID, Version: version, Platform: hostPlatform(), Log: r.log,
			OnState: func(connected bool, err error) { r.vcorp.set(id, connected, err) }}
		r.vcorp.setLink(id, l)
		return l
	}, r.log)
}

// vcorpState is what the link last said of itself, for the pairing it was
// made for.
type vcorpState struct {
	mu        sync.Mutex
	device    string
	link      *vcorplink.Link
	connected bool
	err       string
}

func (s *vcorpState) setLink(device string, l *vcorplink.Link) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.device, s.link, s.connected, s.err = device, l, false, ""
}

func (s *vcorpState) set(device string, connected bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.device != device {
		return
	}
	s.connected, s.err = connected, ""
	if err != nil {
		s.err = err.Error()
	}
}

func (s *vcorpState) syncConfig(c *vcorplink.Config) {
	if c == nil {
		return
	}
	s.mu.Lock()
	var l *vcorplink.Link
	if s.device == c.DeviceID {
		l = s.link
	}
	s.mu.Unlock()
	if l != nil {
		l.SyncConfig(c)
	}
}

func (s *vcorpState) setGrantOK(device string, on bool) {
	s.mu.Lock()
	var l *vcorplink.Link
	if s.device == device {
		l = s.link
	}
	s.mu.Unlock()
	if l != nil {
		l.SetGrantOK(on)
	}
}

func (s *vcorpState) get(device string) (connected bool, err string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.device != device {
		return false, ""
	}
	return s.connected, s.err
}

// vcorpUI pairs from Settings › Agents › VCorp (ui.Vcorp), as `pinky vcorp
// pair` does; the gateway's supervisor then links by itself.
type vcorpUI struct {
	rg   *runningGateway
	file string
}

func newVcorpUI(rg *runningGateway) ui.Vcorp {
	if rg.fake {
		return nil
	}
	return &vcorpUI{rg: rg, file: vcorplink.File(rg.Dirs.Config)}
}

func (v *vcorpUI) Status() ui.VcorpStatus {
	c, err := vcorplink.Load(v.file)
	if err != nil {
		return ui.VcorpStatus{}
	}
	connected, why := v.rg.vcorp.get(c.DeviceID)
	lo := c.LocalOpsConfig()
	return ui.VcorpStatus{
		Paired:         true,
		Account:        c.Account,
		Origin:         c.Origin,
		Name:           c.Name,
		Connected:      connected,
		GrantOK:        c.GrantOK,
		DesktopOK:      c.DesktopOK,
		DesktopAuto:    c.DesktopAuto,
		LocalOpsMode:   string(lo.ShellMode),
		WorkspaceCount: len(lo.Workspaces),
		Err:            why,
	}
}

func (v *vcorpUI) Claim(ctx context.Context, origin, code string) (string, string, error) {
	o, err := vcorplink.NormOrigin(origin)
	if err != nil {
		return "", "", err
	}
	account, err := vcorplink.Claim(ctx, o, strings.TrimSpace(code))
	return account, o, err
}

func (v *vcorpUI) Pair(ctx context.Context, origin, code string) error {
	host, _ := os.Hostname()
	c, err := vcorplink.Pair(ctx, origin, strings.TrimSpace(code), "Pinky · "+host)
	if err != nil {
		return err
	}
	c.MachineID = vcorplink.EnsureMachineID(v.rg.Dirs.Config)
	return vcorplink.Save(v.file, c)
}

func (v *vcorpUI) Unpair() error { return vcorplink.Remove(v.file) }

func (v *vcorpUI) SetGrantOK(on bool) error {
	c, err := vcorplink.Load(v.file)
	if err != nil {
		return err
	}
	c.GrantOK = on
	if err := vcorplink.Save(v.file, c); err != nil {
		return err
	}
	v.rg.vcorp.setGrantOK(c.DeviceID, on)
	return nil
}

func (v *vcorpUI) SetDesktopOK(on bool) error {
	c, err := vcorplink.Load(v.file)
	if err != nil {
		return err
	}
	if c.MachineID == "" {
		c.MachineID = vcorplink.EnsureMachineID(v.rg.Dirs.Config)
	}
	c.DesktopOK = on
	if err := vcorplink.Save(v.file, c); err != nil {
		return err
	}
	v.rg.vcorp.syncConfig(c)
	return nil
}

func (v *vcorpUI) SetDesktopAuto(on bool) error {
	c, err := vcorplink.Load(v.file)
	if err != nil {
		return err
	}
	c.DesktopAuto = on
	if err := vcorplink.Save(v.file, c); err != nil {
		return err
	}
	v.rg.vcorp.syncConfig(c)
	return nil
}

func (v *vcorpUI) SetLocalOpsMode(mode string) error {
	c, err := vcorplink.Load(v.file)
	if err != nil {
		return err
	}
	if c.MachineID == "" {
		c.MachineID = vcorplink.EnsureMachineID(v.rg.Dirs.Config)
	}
	m := localops.NormalizeMode(mode)
	c.ShellMode = m
	c.FileMode = m
	if err := vcorplink.Save(v.file, c); err != nil {
		return err
	}
	v.rg.vcorp.syncConfig(c)
	return nil
}

func hostPlatform() string {
	switch runtime.GOOS {
	case "darwin":
		return "macos"
	default:
		return runtime.GOOS
	}
}

// socketHost reaches the running gateway (the Pinky app, or pinky daemon)
// through its per-user socket, as `pinky mcp` does.
type socketHost struct {
	dirs  api.Dirs
	token string

	mu  sync.Mutex
	ctl *api.Control
}

func (h *socketHost) Phones(ctx context.Context) ([]vcorplink.Phone, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ctl == nil {
		ctl, err := api.DialControl(h.dirs)
		if err != nil {
			return nil, fmt.Errorf("Pinky is not running: %w", err)
		}
		h.ctl = ctl
	}
	var devs []gateway.DeviceView
	if err := h.ctl.Call("devices", nil, &devs); err != nil {
		h.ctl.Close()
		h.ctl = nil
		return nil, err
	}
	out := make([]vcorplink.Phone, 0, len(devs))
	for _, d := range devs {
		out = append(out, vcorplink.Phone{ID: d.Info.ID, Name: d.Info.Name, Platform: string(d.Info.Platform), Model: d.Info.Model,
			Online: d.Info.State == driver.StateOnline && !d.Paused})
	}
	return out, nil
}

func (h *socketHost) Connect(ctx context.Context) (sdk.Transport, error) {
	conn, err := api.Dial(h.dirs)
	if err != nil {
		return nil, fmt.Errorf("Pinky is not running: %w", err)
	}
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	}
	br, _, err := api.Greet(conn, api.Hello{Role: api.RoleMCP, Token: h.token})
	conn.SetDeadline(time.Time{})
	if err != nil {
		conn.Close()
		return nil, err
	}
	return &sdk.IOTransport{Reader: readCloser{br, conn}, Writer: conn}, nil
}

type readCloser struct {
	io.Reader
	c net.Conn
}

func (r readCloser) Close() error { return r.c.Close() }
