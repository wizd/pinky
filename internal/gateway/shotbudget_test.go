package gateway

import (
	"context"
	"errors"
	"image"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/demo"
	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/screen"
)

// shotDev is a demo phone whose screenshots and reads take as long as a
// test says. A screenshot waits until its context ends (heed), or until
// the test lets it go whatever its context says (stuck), as an iPhone's
// waits for a busy service; or fails with shotErr. Reads take readDelay,
// and with slowCheck, those after a screenshot wait until their context
// ends.
type shotDev struct {
	*demo.Device
	mu        sync.Mutex
	shots     int
	heed      bool
	stuck     chan struct{}
	shotErr   error
	shot      bool // a screenshot was taken
	readDelay time.Duration
	slowCheck bool
}

func (d *shotDev) Screenshot(ctx context.Context) (image.Image, error) {
	d.mu.Lock()
	d.shots++
	d.shot = true
	heed, stuck, err := d.heed, d.stuck, d.shotErr
	d.mu.Unlock()
	switch {
	case stuck != nil:
		<-stuck
		return d.Device.Screenshot(context.Background()) // too late to be used
	case heed:
		<-ctx.Done()
		return nil, ctx.Err()
	case err != nil:
		return nil, err
	}
	return d.Device.Screenshot(ctx)
}

func (d *shotDev) Observe(ctx context.Context, opt driver.ObserveOptions) (*screen.Screen, error) {
	d.mu.Lock()
	delay, block := d.readDelay, d.slowCheck && d.shot
	d.mu.Unlock()
	if block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return d.Device.Observe(ctx, opt)
}

func (d *shotDev) set(f func(d *shotDev)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f(d)
}

func (d *shotDev) shotCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.shots
}

// shortShots shortens what a screenshot and the read that checks it need
// at least, for the test.
func shortShots(t *testing.T, shot, check time.Duration) {
	t.Helper()
	oldShot, oldCheck := minShotTime, minCheckRead
	minShotTime, minCheckRead = shot, check
	t.Cleanup(func() { minShotTime, minCheckRead = oldShot, oldCheck })
}

func slowShotGateway(t *testing.T, budget time.Duration) (*Gateway, *Session, *shotDev) {
	t.Helper()
	base := demo.NewDevice("pixel", "Pixel 9", driver.Android)
	dev := &shotDev{Device: base}
	g := newDevGateway(t, base, dev, func(o *Options) {
		o.CallBudget = budget
		o.DataDir = t.TempDir()
	})
	s, _ := connect(t, g, "Shots")
	return g, s, dev
}

// A screenshot for an agent fits in the call's budget, with the read that
// checks it (GitHub issue #291: phone_observe with a screenshot answered
// after 48 s that "the call's time ran out"). A phone too slow for both
// gets a screenshot cut off in time, or none, and the agent is told so in
// plain words; it never gets a picture the read after it did not check.
func TestScreenshotWithinTheCallsBudget(t *testing.T) {
	const budget = 2 * time.Second
	const tooSlow = "No screenshot: the phone answered too slowly to take one within the call's 2 s."
	observe := func(t *testing.T, s *Session, req ObserveRequest) (*Result, time.Duration) {
		t.Helper()
		start := time.Now()
		res := s.Observe(context.Background(), req)
		return res, time.Since(start)
	}
	t.Run("the driver heeds the deadline", func(t *testing.T) {
		shortShots(t, 200*time.Millisecond, 500*time.Millisecond)
		_, s, dev := slowShotGateway(t, budget)
		dev.set(func(d *shotDev) { d.heed = true })
		res, took := observe(t, s, ObserveRequest{Screenshot: true, Save: "screen.png"})
		if took >= budget {
			t.Fatalf("the call took %v of its %v", took, budget)
		}
		mustStatus(t, res, StatusSettled)
		if res.Screenshot != nil || len(res.Saved) != 0 {
			t.Fatalf("a screenshot that was cut off was given: %+v", res)
		}
		if !strings.Contains(res.Message, tooSlow+" Observe again to get one. Nothing was saved.") {
			t.Fatalf("message: %q", res.Message)
		}
		if strings.Contains(res.Message, "time ran out") || strings.Contains(res.Message, "failed") {
			t.Fatalf("message: %q", res.Message)
		}
		if n := dev.shotCount(); n != 1 {
			t.Fatalf("%d screenshots", n)
		}
	})
	t.Run("the driver does not stop", func(t *testing.T) {
		shortShots(t, 200*time.Millisecond, 500*time.Millisecond)
		_, s, dev := slowShotGateway(t, budget)
		stuck := make(chan struct{})
		dev.set(func(d *shotDev) { d.stuck = stuck })
		t.Cleanup(func() { close(stuck) }) // before the gateway closes
		res, took := observe(t, s, ObserveRequest{Screenshot: true})
		if took >= budget {
			t.Fatalf("the call took %v of its %v", took, budget)
		}
		mustStatus(t, res, StatusSettled)
		if res.Screenshot != nil || !strings.Contains(res.Message, tooSlow) {
			t.Fatalf("result: %v %q", res.Screenshot != nil, res.Message)
		}
	})
	t.Run("after a wait", func(t *testing.T) {
		shortShots(t, 200*time.Millisecond, 500*time.Millisecond)
		_, s, dev := slowShotGateway(t, budget)
		dev.set(func(d *shotDev) { d.heed = true })
		res, took := observe(t, s, ObserveRequest{Screenshot: true, WaitMS: 100})
		if took >= budget {
			t.Fatalf("the call took %v of its %v", took, budget)
		}
		if res.Screenshot != nil || !strings.Contains(res.Message, tooSlow+" Observe again without wait_ms to get one.") {
			t.Fatalf("result: %v %q", res.Screenshot != nil, res.Message)
		}
	})
	t.Run("no time left after a slow read", func(t *testing.T) {
		// The read takes 800 ms, and the one after a screenshot would take
		// as long: 400 ms would be left for the screenshot, which needs 500.
		shortShots(t, 500*time.Millisecond, 100*time.Millisecond)
		_, s, dev := slowShotGateway(t, budget)
		dev.set(func(d *shotDev) { d.readDelay = 800 * time.Millisecond })
		res, took := observe(t, s, ObserveRequest{Screenshot: true})
		if took >= budget {
			t.Fatalf("the call took %v of its %v", took, budget)
		}
		mustStatus(t, res, StatusSettled)
		if res.Screenshot != nil || !strings.Contains(res.Message, tooSlow) {
			t.Fatalf("result: %v %q", res.Screenshot != nil, res.Message)
		}
		if n := dev.shotCount(); n != 0 {
			t.Fatalf("took %d screenshots without the time for them", n)
		}
	})
	t.Run("the read that checks it is too slow", func(t *testing.T) {
		shortShots(t, 200*time.Millisecond, 300*time.Millisecond)
		_, s, dev := slowShotGateway(t, budget)
		dev.set(func(d *shotDev) { d.slowCheck = true })
		res, took := observe(t, s, ObserveRequest{Screenshot: true})
		dev.set(func(d *shotDev) { d.slowCheck = false })
		if took > budget+time.Second {
			t.Fatalf("the call took %v of its %v", took, budget)
		}
		mustStatus(t, res, StatusSettled)
		if res.Screenshot != nil {
			t.Fatal("a screenshot no read checked was given")
		}
		if !strings.Contains(res.Message, tooSlow) || strings.Contains(res.Message, "time ran out") {
			t.Fatalf("message: %q", res.Message)
		}
		if n := dev.shotCount(); n != 1 {
			t.Fatalf("%d screenshots", n)
		}
	})
	t.Run("the driver fails", func(t *testing.T) {
		shortShots(t, 200*time.Millisecond, 300*time.Millisecond)
		_, s, dev := slowShotGateway(t, budget)
		dev.set(func(d *shotDev) { d.shotErr = errors.New("the screenshot service broke") })
		res, _ := observe(t, s, ObserveRequest{Screenshot: true})
		if res.Screenshot != nil || !strings.Contains(res.Message, "The screenshot failed: the screenshot service broke.") {
			t.Fatalf("result: %v %q", res.Screenshot != nil, res.Message)
		}
	})
	t.Run("a quick phone", func(t *testing.T) {
		shortShots(t, 200*time.Millisecond, 300*time.Millisecond)
		_, s, dev := slowShotGateway(t, budget)
		res, _ := observe(t, s, ObserveRequest{Screenshot: true})
		if res.Screenshot == nil || strings.Contains(res.Message, "No screenshot") || strings.Contains(res.Message, "failed") {
			t.Fatalf("result: %v %q", res.Screenshot != nil, res.Message)
		}
		if n := dev.shotCount(); n != 1 {
			t.Fatalf("%d screenshots", n)
		}
	})
}

// The approval panel's screenshot ends before the wait for the decision
// would (approvalReserve), so a slow phone does not hold the call past its
// budget before the panel even opens; the panel then has no picture.
func TestApprovalScreenshotWithinTheCallsBudget(t *testing.T) {
	shortShots(t, 200*time.Millisecond, 300*time.Millisecond)
	g, _, dev := slowShotGateway(t, 45*time.Second)
	stuck := make(chan struct{})
	dev.set(func(d *shotDev) { d.stuck = stuck })
	t.Cleanup(func() { close(stuck) })
	g.mu.Lock()
	d := g.devices["pixel"]
	last := d.last
	g.mu.Unlock()
	budgetEnds := func(in time.Duration) context.Context {
		return context.WithValue(context.Background(), budgetKey{}, time.Now().Add(approvalReserve+in))
	}
	start := time.Now()
	if img := g.rawShot(budgetEnds(time.Second), d, last); img != nil {
		t.Fatal("a picture that came too late was used")
	}
	if took := time.Since(start); took > 1500*time.Millisecond {
		t.Fatalf("the screenshot took %v", took)
	}
	if n := dev.shotCount(); n != 1 {
		t.Fatalf("%d screenshots", n)
	}
	// With less than minShotTime left, none is taken.
	if img := g.rawShot(budgetEnds(100*time.Millisecond), d, last); img != nil {
		t.Fatal("a picture without the time for it")
	}
	if n := dev.shotCount(); n != 1 {
		t.Fatalf("%d screenshots", n)
	}
}
