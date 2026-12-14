package gateway

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/demo"
	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/screen"
)

// overlayDev is a demo phone over which system windows come that its reads
// do not show, as a notification banner that arrives after a read does on
// an iPhone (GitHub issue #330).
type overlayDev struct {
	*demo.Device
	mu    sync.Mutex
	over  []screen.Rect
	err   error
	looks int
}

func (o *overlayDev) NewOverlays(context.Context) ([]screen.Rect, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.looks++
	return append([]screen.Rect(nil), o.over...), o.err
}

func (o *overlayDev) set(over []screen.Rect, err error) {
	o.mu.Lock()
	o.over, o.err = over, err
	o.mu.Unlock()
}

func (o *overlayDev) lookCount() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.looks
}

func newOverlayGateway(t *testing.T) (*Gateway, *overlayDev) {
	t.Helper()
	dev := demo.NewDevice("pixel", "Pixel 9", driver.Android)
	od := &overlayDev{Device: dev}
	g, err := New(Options{
		Providers: []driver.Provider{checkerProvider{demo.NewProvider(driver.Android, dev), od}}, Policy: testPolicy(t),
		TrustNewAgents: true, ApprovalTimeout: 3 * time.Second, MaxBlock: 2 * time.Second, SettleMax: 200 * time.Millisecond,
		PollInterval: 5 * time.Millisecond, DiscoverEvery: 20 * time.Millisecond, NoScreenshots: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })
	return g, od
}

func boundsOf(t *testing.T, res *Result, label string) screen.Rect {
	t.Helper()
	for _, e := range res.Screen.Elements {
		if e.Label == label {
			return e.Bounds
		}
	}
	t.Fatalf("no %q on %+v", label, res.Screen)
	return screen.Rect{}
}

// A banner that came over a button after the read the tap was aimed on
// takes no touch: the tap returns stale with the screen now, and once the
// banner has gone the same tap goes through.
func TestTapUnderNewBannerIsStale(t *testing.T) {
	g, dev := newOverlayGateway(t)
	s := inDinely(t, g)
	res := s.Observe(context.Background(), ObserveRequest{})
	account := ref(t, res, "Account")
	b := boundsOf(t, res, "Account")
	banner := screen.Rect{X: 0, Y: b.Y - 10, W: res.Screen.Width, H: b.H + 20}
	dev.set([]screen.Rect{banner}, nil)
	before := len(dev.Inputs())

	res = tap(s, account)
	mustStatus(t, res, StatusStale)
	if !strings.Contains(res.Message, "Nothing was done") || !strings.Contains(res.Message, "notification or alert came over") {
		t.Fatalf("message %q", res.Message)
	}
	if res.Screen == nil {
		t.Fatalf("no screen with the stale result")
	}
	if n := len(dev.Inputs()); n != before {
		t.Fatalf("input sent: %+v", dev.Inputs()[before:])
	}
	if dev.Current() != "dinely" {
		t.Fatalf("on %q", dev.Current())
	}

	dev.set(nil, nil)
	mustStatus(t, tap(s, account), StatusSettled)
	if dev.Current() != "account" {
		t.Fatalf("on %q", dev.Current())
	}
}

// A banner beside the point a tap is aimed at lets it go out; so does a
// look that cannot tell what has come over the app.
func TestTapBesideBannerAndNoLook(t *testing.T) {
	g, dev := newOverlayGateway(t)
	s := inDinely(t, g)
	res := s.Observe(context.Background(), ObserveRequest{})
	account := ref(t, res, "Account")
	b := boundsOf(t, res, "Account")
	dev.set([]screen.Rect{{X: 0, Y: 0, W: res.Screen.Width, H: b.Y - 5}}, nil)
	mustStatus(t, tap(s, account), StatusSettled)
	if dev.Current() != "account" {
		t.Fatalf("on %q", dev.Current())
	}

	res = s.Observe(context.Background(), ObserveRequest{})
	back := ref(t, res, "Back")
	dev.set([]screen.Rect{{X: 0, Y: 0, W: res.Screen.Width, H: res.Screen.Height}}, errors.New("no look"))
	looks := dev.lookCount()
	mustStatus(t, tap(s, back), StatusSettled)
	if dev.Current() != "dinely" || dev.lookCount() == looks {
		t.Fatalf("on %q, looks %d then %d", dev.Current(), looks, dev.lookCount())
	}
}
