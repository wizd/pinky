package gateway

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/screen"
)

// A tap is aimed on a read, and a system window may come over its target
// before the touch goes out: a notification banner that arrived after the
// read took a tap on an app's Back button and opened the notification, and
// the call said settled (GitHub issue #330). Just before a tap, the gateway
// asks a driver that can tell (driver.OverlayChecker) where such windows
// have come since the read. A tap whose point lies in one is not sent: the
// call returns stale with the screen as it is now. A window the read showed
// does not count: the read left out the app's elements under it, and a tap
// on its own elements is meant for it. A look that could not tell no longer
// lets every tap go: on 2026.1214.5 a recent failed look made the check
// pass at once, and a banner took a Back button's tap again.

// overlayWait bounds the look before a tap.
const overlayWait = 2 * time.Second

// uncheckedRetry is how long, after a tap returned stale because the look
// could not tell, taps go ahead when it cannot tell again: the agent was
// told, and a look that keeps failing must not stop every other tap.
const uncheckedRetry = 30 * time.Second

// coveredTap returns a stale result, with the screen now, when a system
// window has come over the point a tap is aimed at since the read; nil when
// the tap may go out. cur is the screen the tap was aimed on.
//
// When the look cannot tell in time, a tap in the top quarter of the screen,
// where banners come down, returns stale once, saying so; a tap there again
// within uncheckedRetry goes ahead. A tap lower down goes ahead, as does
// any tap when the driver has no way to look (driver.ErrNoOverlayLook).
// Every check is logged, so that a report shows what it found.
func (g *Gateway) coveredTap(ctx context.Context, l *lease, a Action, p *prep, cur *screen.Screen) *Result {
	if a.Tool != "tap" || !p.hasPt {
		return nil
	}
	g.mu.Lock()
	dev, onBG := g.screenOfLocked(l.dev)
	g.mu.Unlock()
	oc, ok := dev.(driver.OverlayChecker)
	if !ok || onBG {
		return nil
	}
	pt := fmt.Sprintf("%d,%d", p.point.X, p.point.Y)
	begun := time.Now()
	octx, cancel := context.WithTimeout(ctx, overlayWait)
	over, err := oc.NewOverlays(octx)
	cancel()
	took := time.Since(begun).Milliseconds()
	if err != nil {
		why := ""
		switch {
		case ctx.Err() != nil:
			why = "the call ended"
		case errors.Is(err, driver.ErrNoOverlayLook):
			why = "no way to look"
		case cur == nil || cur.Height <= 0 || p.point.Y >= cur.Height/4:
			why = "below the top of the screen"
		}
		if why == "" {
			now := time.Now()
			g.mu.Lock()
			recent := !l.uncheckedAt.IsZero() && now.Sub(l.uncheckedAt) < uncheckedRetry
			if !recent {
				l.uncheckedAt = now
			}
			g.mu.Unlock()
			if recent {
				why = "tapped again after an unchecked stale"
			} else {
				g.log.Info("tap: overlay check", "device", l.dev.id, "result", "unchecked", "point", pt, "took_ms", took, "err", err)
				return g.withCurrentScreen(l, statusResult(StatusStale,
					"Nothing was done: Pinky could not check in time whether a notification or alert came over %d,%d after the screen was read, "+
						"and one there would take the tap instead. The screen now is below: if nothing covers that place, tap again; "+
						"for the next %d seconds taps go ahead even if the check fails again.",
					p.point.X, p.point.Y, int(uncheckedRetry/time.Second)))
			}
		}
		g.log.Info("tap: overlay check", "device", l.dev.id, "result", "skipped", "point", pt, "took_ms", took, "why", why, "err", err)
		return nil
	}
	r, covered := overlayOn(over, p.point)
	if !covered {
		g.log.Info("tap: overlay check", "device", l.dev.id, "result", "clear", "point", pt, "took_ms", took, "new_overlays", len(over))
		return nil
	}
	g.log.Info("tap: overlay check", "device", l.dev.id, "result", "covered", "point", pt, "took_ms", took,
		"overlay", fmt.Sprintf("%d,%d %dx%d", r.X, r.Y, r.W, r.H))
	return g.withCurrentScreen(l, statusResult(StatusStale,
		"Nothing was done: a notification or alert came over %d,%d after the screen was read (at %d,%d, %dx%d), "+
			"and the tap would have gone to it instead. The screen now is below: wait for it to go, or act on it.",
		p.point.X, p.point.Y, r.X, r.Y, r.W, r.H))
}

// overlayOn returns the place of over that holds pt, if one does.
func overlayOn(over []screen.Rect, pt screen.Point) (screen.Rect, bool) {
	for _, r := range over {
		if r.Contains(pt) {
			return r, true
		}
	}
	return screen.Rect{}, false
}
