package gateway

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
)

// bgTask starts a task on pixel's background display, with app open there
// unless it is "", and the phone's own screen off, as it may be during
// background work. A handoff call waits for at most 300 ms.
func bgTask(t *testing.T, app string, opts ...func(*Options)) (*extraDev, *Gateway, *Session, *bgDisplay) {
	t.Helper()
	x := newExtraDev("pixel", "Pixel 9")
	opts = append([]func(*Options){func(o *Options) { o.MaxBlock = 300 * time.Millisecond }}, opts...)
	g := newExtraGateway(t, x, opts...)
	if err := g.SetBackground("pixel", true); err != nil {
		t.Fatal(err)
	}
	s, _ := connect(t, g, "Lunch")
	bgs := x.backgrounds()
	if len(bgs) != 1 {
		t.Fatalf("%d background displays opened", len(bgs))
	}
	if app != "" {
		mustStatus(t, s.Act(context.Background(), Call{}, Action{Tool: "launch", App: app}), StatusSettled)
	}
	x.setScreen(false)
	return x, g, s, bgs[0]
}

// taskDisplay returns the background display pixel's task works on, nil
// on the phone's own screen, and whether the task left its display for
// good.
func taskDisplay(g *Gateway) (driver.Device, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	l := g.devices["pixel"].lease
	return l.bg, l.bgOff
}

func wakesOf(x *extraDev) int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.wakes
}

// TestHandoffMovesBackgroundApps (GitHub issue #289): a handoff opened
// while the agent works on a background display, which the person cannot
// reach, first moves the apps open there to the phone's own screen and
// turns that screen on. The task goes on there, and its display closes.
// The agent hears so when the handoff opens and again when it ends; the
// calls that wait for the same handoff move nothing again.
func TestHandoffMovesBackgroundApps(t *testing.T) {
	ctx := context.Background()
	x, g, s, bg := bgTask(t, "Dinely")
	const reason = "Confirm the order in Dinely"
	res := s.Handoff(ctx, HandoffRequest{Reason: reason})
	mustStatus(t, res, StatusPending)
	if !strings.Contains(res.Message, handoffMovedNote) {
		t.Errorf("the agent was not told where the apps went: %q", res.Message)
	}
	if x.Current() != "dinely" || bg.Current() != "home" {
		t.Fatalf("phone %q, background display %q", x.Current(), bg.Current())
	}
	if cur, off := taskDisplay(g); cur != nil || !off {
		t.Fatalf("the task did not leave its display: %v, left %v", cur, off)
	}
	waitUntil(t, "the background display to close", bg.isClosed)
	if n := wakesOf(x); n != 1 {
		t.Errorf("woke the phone %d times", n)
	}

	res = s.Handoff(ctx, HandoffRequest{Call: Call{ApprovalID: res.ApprovalID}, Reason: reason})
	mustStatus(t, res, StatusPending)
	if strings.Contains(res.Message, handoffMovedNote) {
		t.Errorf("told again while the handoff is open: %q", res.Message)
	}
	if err := g.HandBack("pixel", "Ordered"); err != nil {
		t.Fatal(err)
	}
	res = s.Handoff(ctx, HandoffRequest{Call: Call{ApprovalID: res.ApprovalID}, Reason: reason})
	mustStatus(t, res, StatusSettled)
	if res.Note != "Ordered" || !strings.Contains(res.Message, handoffMovedNote) {
		t.Fatalf("handed back: %+v", res)
	}
	if n := bg.moveCount(); n != 1 {
		t.Errorf("moved the apps %d times", n)
	}

	// The rest of the task works on the phone's own screen.
	mustStatus(t, s.Act(ctx, Call{}, Action{Tool: "key", Key: "back"}), StatusSettled)
	if x.Current() != "home" || len(x.backgrounds()) != 1 {
		t.Fatalf("phone %q, %d background displays", x.Current(), len(x.backgrounds()))
	}
}

// TestHandoffMovedNoteWhenDeclined: a handoff that the person declines,
// or lets time out, also ends with where the apps went.
func TestHandoffMovedNoteWhenDeclined(t *testing.T) {
	ctx := context.Background()
	const reason = "Sign in to Dinely"
	t.Run("declined", func(t *testing.T) {
		_, g, s, _ := bgTask(t, "Dinely")
		res := s.Handoff(ctx, HandoffRequest{Reason: reason})
		mustStatus(t, res, StatusPending)
		if err := g.Decide(waitNeedKind(t, g, NeedHandoff).ID, Deny, ""); err != nil {
			t.Fatal(err)
		}
		res = s.Handoff(ctx, HandoffRequest{Call: Call{ApprovalID: res.ApprovalID}, Reason: reason})
		mustStatus(t, res, StatusDenied)
		if !strings.Contains(res.Message, handoffMovedNote) {
			t.Errorf("declined: %q", res.Message)
		}
	})
	t.Run("timed out", func(t *testing.T) {
		_, _, s, _ := bgTask(t, "Dinely", func(o *Options) { o.HandoffTimeout = 500 * time.Millisecond })
		res := s.Handoff(ctx, HandoffRequest{Reason: reason})
		for i := 0; res.Status == StatusPending && i < 20; i++ {
			res = s.Handoff(ctx, HandoffRequest{Call: Call{ApprovalID: res.ApprovalID}, Reason: reason})
		}
		mustStatus(t, res, StatusDenied)
		if !strings.Contains(res.Message, handoffMovedNote) {
			t.Errorf("timed out: %q", res.Message)
		}
	})
}

// TestHandoffMovesNothing: the apps stay on the background display, and
// the task with them, for a handoff that asks only for the unlock, while
// the person holds the phone (Take over, which during background work is
// how they use their own apps, which the agent's would cover), and when
// no app is open there.
func TestHandoffMovesNothing(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name, app, reason string
		setup             func(*testing.T, *Gateway, *extraDev)
		asked             int // MoveAppsToMain calls
	}{
		{name: "unlock only", app: "Dinely", reason: "Please unlock the phone", setup: func(t *testing.T, g *Gateway, x *extraDev) {
			lockPhone(t, g, x)
		}},
		{name: "taken over", app: "Dinely", reason: "Hand the phone back when you are done", setup: func(t *testing.T, g *Gateway, _ *extraDev) {
			if err := g.TakeOver("pixel"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "no app open", reason: "Sign in to your Google account in Settings", asked: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			x, g, s, bg := bgTask(t, c.app)
			if c.setup != nil {
				c.setup(t, g, x)
			}
			res := s.Handoff(ctx, HandoffRequest{Reason: c.reason})
			mustStatus(t, res, StatusPending)
			if strings.Contains(res.Message, "background display") {
				t.Errorf("message %q", res.Message)
			}
			if n := bg.moveCount(); n != c.asked {
				t.Errorf("MoveAppsToMain called %d times, want %d", n, c.asked)
			}
			if cur, off := taskDisplay(g); cur != bg || off || bg.isClosed() {
				t.Fatalf("the task left its display: %v, left %v, closed %v", cur, off, bg.isClosed())
			}
			want := "home"
			if c.app != "" {
				want = strings.ToLower(c.app)
			}
			if x.Current() != "home" || bg.Current() != want {
				t.Errorf("phone %q, background display %q", x.Current(), bg.Current())
			}
		})
	}
}

// TestHandoffWhenAppsCannotMove: when the app in front cannot be moved,
// the display stays open, as closing it would close the app, and the
// handoff opens all the same. The agent hears that the person may not
// reach the app and how to avoid that, when the handoff opens and again
// when it ends; the calls that wait for it do not try again, and the task
// goes on on its display.
func TestHandoffWhenAppsCannotMove(t *testing.T) {
	ctx := context.Background()
	x, g, s, bg := bgTask(t, "Dinely")
	bg.failMoves(errors.New("the apps on display 98 could not be listed"))
	const reason = "Confirm the order in Dinely"
	res := s.Handoff(ctx, HandoffRequest{Reason: reason})
	mustStatus(t, res, StatusPending)
	for _, want := range []string{"could not move", "could not be listed", "own_screen: true"} {
		if !strings.Contains(res.Message, want) {
			t.Errorf("message %q lacks %q", res.Message, want)
		}
	}
	if cur, off := taskDisplay(g); cur != bg || off || bg.isClosed() {
		t.Fatalf("the display did not stay: %v, left %v, closed %v", cur, off, bg.isClosed())
	}
	if x.Current() != "home" || bg.Current() != "dinely" {
		t.Fatalf("phone %q, background display %q", x.Current(), bg.Current())
	}

	res = s.Handoff(ctx, HandoffRequest{Call: Call{ApprovalID: res.ApprovalID}, Reason: reason})
	mustStatus(t, res, StatusPending)
	if strings.Contains(res.Message, "own_screen") {
		t.Errorf("told again while the handoff is open: %q", res.Message)
	}
	if err := g.HandBack("pixel", ""); err != nil {
		t.Fatal(err)
	}
	res = s.Handoff(ctx, HandoffRequest{Call: Call{ApprovalID: res.ApprovalID}, Reason: reason})
	mustStatus(t, res, StatusSettled)
	if !strings.Contains(res.Message, "own_screen: true") {
		t.Errorf("handed back: %q", res.Message)
	}
	if n := bg.moveCount(); n != 1 {
		t.Errorf("tried to move the apps %d times", n)
	}
	mustStatus(t, s.Act(ctx, Call{}, Action{Tool: "key", Key: "back"}), StatusSettled)
	if bg.Current() != "home" || x.Current() != "home" {
		t.Fatalf("background display %q, phone %q", bg.Current(), x.Current())
	}
}

// TestSetupHandoffMovesNothing: a handoff for the step a phone waits for
// (device_needs_setup) moves nothing; the background display went with
// the phone.
func TestSetupHandoffMovesNothing(t *testing.T) {
	ctx := context.Background()
	x := newExtraDev("px", "Pixel 8a")
	p := &stepProvider{dev: x.Device, open: x}
	online := driver.Info{ID: "px", Platform: driver.Android, Name: "Pixel 8a", Connection: "usb", Backend: "scrcpy",
		State: driver.StateOnline}
	p.list(&online)
	g := stepGateway(t, p)
	waitOnline(t, g, "px")
	if err := g.SetBackground("px", true); err != nil {
		t.Fatal(err)
	}
	s := g.OpenSession(agent)
	defer s.Close()
	mustStatus(t, s.Connect(ctx, ConnectRequest{Task: "Lunch"}), StatusSettled)
	mustStatus(t, s.Act(ctx, Call{}, Action{Tool: "launch", App: "Dinely"}), StatusSettled)
	bgs := x.backgrounds()
	if len(bgs) != 1 || bgs[0].Current() != "dinely" {
		t.Fatalf("%d background displays", len(bgs))
	}

	allow := online
	allow.State, allow.Detail = driver.StateUnauthorized, "Unlock the phone and allow USB debugging for this computer."
	p.list(&allow)
	viewUntil(t, g, "px", "the step", func(v DeviceView) bool { return v.Status == DeviceNeedsSetup })
	done := make(chan *Result, 1)
	go func() { done <- s.Handoff(ctx, HandoffRequest{Reason: "Allow USB debugging on the phone"}) }()
	needsUntil(t, g, "the handoff", func(n NeedView) bool { return n.Kind == NeedHandoff && n.DeviceID == "px" })
	p.list(&online)
	select {
	case r := <-done:
		if r.Status != StatusSettled || r.Note != "The phone is ready." || strings.Contains(r.Message, handoffMovedNote) ||
			strings.Contains(r.Message, "could not move") {
			t.Fatalf("the handoff once the phone was ready: %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the handoff did not end once the phone was ready")
	}
	if n := bgs[0].moveCount(); n != 0 {
		t.Errorf("MoveAppsToMain called %d times", n)
	}
}
