package gateway

import (
	"context"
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
// on its own elements is meant for it.

// overlayWait bounds the look before a tap. A look that takes longer lets
// the tap go ahead, as before.
const overlayWait = 2 * time.Second

// coveredTap returns a stale result, with the screen now, when a system
// window has come over the point a tap is aimed at since the read; nil when
// the tap may go out.
func (g *Gateway) coveredTap(ctx context.Context, l *lease, a Action, p *prep) *Result {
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
	octx, cancel := context.WithTimeout(ctx, overlayWait)
	over, err := oc.NewOverlays(octx)
	cancel()
	if err != nil {
		return nil
	}
	r, covered := overlayOn(over, p.point)
	if !covered {
		return nil
	}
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
