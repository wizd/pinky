package vcorplink

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"time"

	"github.com/DIYgod/pinky/internal/localmcp"
	"github.com/DIYgod/pinky/internal/localops"
)

// Feature is what a gateway that keeps the link itself says in its hello
// (api.HelloReply.Features), so `pinky vcorp run` does not open a second
// connection for the same pairing: the platform keeps only the newest, and
// two would push each other off.
const Feature = "vcorp"

var superviseEvery = 5 * time.Second // a var for tests

// Supervise keeps a link to the platform while this computer is paired:
// it reads the pairing at file every few seconds, connects when there is
// one, connects again when it changes (paired anew with `pinky vcorp
// pair`), and disconnects when it goes away (`pinky vcorp unpair`). When
// the platform removes this Pinky the pairing is forgotten. mk makes the
// link for a pairing. It returns when ctx ends.
func Supervise(ctx context.Context, file string, mk func(*Config) *Link, log *slog.Logger) {
	if log == nil {
		log = slog.Default()
	}
	type running struct {
		cfg    Config
		link   *Link
		cancel context.CancelFunc
		done   chan error
	}
	var cur *running
	stop := func() {
		if cur == nil {
			return
		}
		cur.cancel()
		<-cur.done
		cur = nil
	}
	defer stop()
	t := time.NewTicker(superviseEvery)
	defer t.Stop()
	for {
		c, err := Load(file)
		switch {
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			log.Warn("vcorp: pairing unreadable", "file", file, "err", err)
		case err != nil:
			if cur != nil {
				log.Info("vcorp: unpaired; disconnecting")
				stop()
			}
		case cur == nil || !samePairing(cur.cfg, *c):
			stop()
			lctx, cancel := context.WithCancel(ctx)
			l := mk(c)
			r := &running{cfg: *c, link: l, cancel: cancel, done: make(chan error, 1)}
			go func() { r.done <- l.Run(lctx) }()
			cur = r
			log.Info("vcorp: linking to the platform", "origin", c.Origin, "account", c.Account)
		case cur.cfg.GrantOK != c.GrantOK || !sameRuntimeConfig(cur.cfg, *c):
			cur.cfg.GrantOK = c.GrantOK
			cur.cfg.DesktopOK = c.DesktopOK
			cur.cfg.DesktopAuto = c.DesktopAuto
			cur.cfg.DesktopFull = c.DesktopFull
			cur.cfg.GrantDesk = c.GrantDesk
			cur.cfg.ShellMode = c.ShellMode
			cur.cfg.FileMode = c.FileMode
			cur.cfg.Workspaces = append([]localops.Workspace(nil), c.Workspaces...)
			cur.cfg.LocalMCP = append([]localmcp.ServiceConfig(nil), c.LocalMCP...)
			cur.link.SyncConfig(c)
		}
		if cur != nil {
			select {
			case err := <-cur.done:
				// The link only ends by itself when the platform removed the
				// pairing. Forget it, unless it was paired anew meanwhile.
				if errors.Is(err, ErrRevoked) {
					if now, lerr := Load(file); lerr == nil && now.DeviceID == cur.cfg.DeviceID {
						Remove(file)
					}
					log.Warn("vcorp: the platform removed this Pinky; pair again to reconnect")
				}
				cur.cancel()
				cur = nil
				// Do not connect again with the same pairing until it changes.
				if lerr := waitChange(ctx, file, c, t); lerr != nil {
					return
				}
				continue
			default:
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// samePairing reports whether a and b are the same platform pairing,
// ignoring runtime-toggleable options such as GrantOK.
func samePairing(a, b Config) bool {
	return a.Origin == b.Origin && a.DeviceID == b.DeviceID && a.Account == b.Account && a.Key == b.Key && a.Name == b.Name
}

func sameRuntimeConfig(a, b Config) bool {
	if a.DesktopOK != b.DesktopOK || a.DesktopAuto != b.DesktopAuto || a.DesktopFull != b.DesktopFull ||
		a.GrantDesk != b.GrantDesk || a.ShellMode != b.ShellMode || a.FileMode != b.FileMode ||
		len(a.Workspaces) != len(b.Workspaces) || len(a.LocalMCP) != len(b.LocalMCP) {
		return false
	}
	for i := range a.Workspaces {
		if a.Workspaces[i] != b.Workspaces[i] {
			return false
		}
	}
	for i := range a.LocalMCP {
		x, y := a.LocalMCP[i], b.LocalMCP[i]
		if x.ID != y.ID || x.Name != y.Name || x.URL != y.URL || x.AuthType != y.AuthType || x.APIKey != y.APIKey || len(x.AllowedTools) != len(y.AllowedTools) {
			return false
		}
		for j := range x.AllowedTools {
			if x.AllowedTools[j] != y.AllowedTools[j] {
				return false
			}
		}
	}
	return true
}

// waitChange waits for the pairing at file to differ from c.
func waitChange(ctx context.Context, file string, c *Config, t *time.Ticker) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
		now, err := Load(file)
		if err != nil || c == nil || !samePairing(*now, *c) || now.GrantOK != c.GrantOK || !sameRuntimeConfig(*now, *c) {
			return nil
		}
	}
}
