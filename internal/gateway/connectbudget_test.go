package gateway

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
)

// shortReserve shortens switchReserve for a test, so that a call's budget
// of a second leaves the first read some of it.
func shortReserve(t *testing.T) {
	t.Helper()
	old := switchReserve
	switchReserve = 300 * time.Millisecond
	t.Cleanup(func() { switchReserve = old })
}

// phone_connect on a phone the device service lost answers within the
// call's budget, leaving switchReserve for the first read, when the
// restart of the service does not bring the phone back at once: it waited
// lostBackWait after the restart before, however little of the budget was
// left (GitHub issue #291, where a phone_connect answered after about 58 s
// and MCP clients give up after about a minute). The restart still runs,
// and the result says to look again in a little while.
func TestConnectRestartAnswersInTime(t *testing.T) {
	shortReserve(t)
	budget := time.Second
	g, p := lostGatewayWith(t, true, false, func(o *Options) { o.CallBudget = budget })
	p.stuck.Store(true)
	s := g.OpenSession(agent)
	defer s.Close()
	start := time.Now()
	res := s.Connect(context.Background(), ConnectRequest{Task: "Check the weather"})
	if took := time.Since(start); took > budget {
		t.Fatalf("connecting took %v with a budget of %v", took, budget)
	}
	if res.Status != StatusNeedsSetup || res.Setup != driver.SetupDeviceService || p.quiet.Load() != 1 {
		t.Fatalf("%d restarts: %+v", p.quiet.Load(), res)
	}
	if !strings.Contains(res.Message, "the phone is not back yet") || !strings.Contains(res.Message, "call phone_observe again in a little while") {
		t.Fatalf("the message: %s", res.Message)
	}
}

// phone_connect waits for a phone Pinky opens again only within the call's
// budget, leaving switchReserve for the first read: an open may take up to
// connectWait, again for each one after an open that failed. The result
// says that the phone is connecting.
func TestConnectOpenAnswersInTime(t *testing.T) {
	shortReserve(t)
	budget := time.Second
	g, p := lostGatewayWith(t, false, false, func(o *Options) { o.DiscoverEvery = time.Hour; o.CallBudget = budget })
	ctx := context.Background()
	s := g.OpenSession(agent)
	defer s.Close()
	// What phone_connect did with the phone lost, before its first read
	// (TestConnectWaitsForOpen).
	g.mu.Lock()
	d := g.devices["iphone"]
	l := g.newLeaseLocked(s, d, "Check the weather", nil)
	l.inflight++
	g.mu.Unlock()
	defer s.done(l)

	p.mu.Lock()
	p.openDelay = 3 * time.Second
	p.mu.Unlock()
	p.lost.Store(false)
	refreshed := make(chan struct{})
	go func() {
		defer close(refreshed)
		g.Refresh(ctx)
	}()
	defer func() { <-refreshed }()
	waitFor(t, "Pinky opening the iPhone", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return d.opening
	})
	start := time.Now()
	res := g.firstScreen(g.withBudget(ctx), l)
	if took := time.Since(start); took > budget {
		t.Fatalf("the first read took %v with a budget of %v", took, budget)
	}
	mustError(t, res, ErrDeviceOffline, "is offline (Connecting)")
}
