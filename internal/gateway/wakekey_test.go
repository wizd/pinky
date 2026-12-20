package gateway

import (
	"context"
	"slices"
	"testing"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/screen"
)

// personInControl reports whether the gateway has the person in control
// of the phone.
func personInControl(g *Gateway) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.devices["pixel"].person
}

// taskState is the state of the task running on the phone.
func taskState(g *Gateway) TaskState {
	for _, t := range g.Tasks() {
		if t.DeviceID == "pixel" && t.Ended.IsZero() {
			return t.State
		}
	}
	return ""
}

// TestHomeWakesLockedPhoneWithoutTakingOver: Home pressed on the mirror of
// a locked phone a task holds wakes it and leaves the agent in control.
// Its next action still finds the phone locked, as phone_observe does, and
// goes on once the phone is unlocked (GitHub issue #379).
func TestHomeWakesLockedPhoneWithoutTakingOver(t *testing.T) {
	g, x := newLockGateway(t)
	s, first := connect(t, g, "Lunch")
	dinely := ref(t, first, "Dinely")
	lockedThenCached(t, g, x, s, dinely)
	if err := g.Key("pixel", driver.KeyHome); err != nil {
		t.Fatal(err)
	}
	if keys := x.keysPressed(); !slices.Equal(keys, []driver.Key{driver.KeyHome}) {
		t.Fatalf("keys pressed on the phone: %v", keys)
	}
	if personInControl(g) {
		t.Fatal("Home on a locked phone took over")
	}
	if st := taskState(g); st != TaskWorking {
		t.Fatalf("task state %q after Home on a locked phone", st)
	}
	mustStatus(t, tap(s, dinely), StatusLocked)
	mustStatus(t, s.Observe(context.Background(), ObserveRequest{}), StatusLocked)
	x.SetLocked(false) // the person unlocked it, with their face or on the phone
	if res := tap(s, dinely); res.IsError() || res.Status == StatusLocked || res.Status == StatusTookOver || res.Status == StatusPaused {
		t.Fatalf("the action after the unlock: %+v", res)
	}
}

// center is a point on the demo phone's screen.
var center = screen.Point{X: 540, Y: 1200}

// TestMirrorInputOnLockedPhoneStillTakesOver: Home on a phone unlocked
// since the gateway last saw it locked, other keys, and touches on the
// mirror take over as before.
func TestMirrorInputOnLockedPhoneStillTakesOver(t *testing.T) {
	cases := []struct {
		name  string
		input func(g *Gateway, x *lockDev) error
	}{
		{"home after an unlock not yet seen", func(g *Gateway, x *lockDev) error {
			x.SetLocked(false) // unlocked on the phone; no poll runs
			return g.Key("pixel", driver.KeyHome)
		}},
		{"back", func(g *Gateway, _ *lockDev) error { return g.Key("pixel", driver.KeyBack) }},
		{"touch", func(g *Gateway, _ *lockDev) error {
			if err := g.Touch("pixel", driver.TouchDown, center); err != nil {
				return err
			}
			return g.Touch("pixel", driver.TouchUp, center)
		}},
		{"text", func(g *Gateway, _ *lockDev) error { return g.Text("pixel", "1234") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, x := newLockGateway(t)
			s, first := connect(t, g, "Lunch")
			dinely := ref(t, first, "Dinely")
			lockedThenCached(t, g, x, s, dinely)
			if err := tc.input(g, x); err != nil {
				t.Fatal(err)
			}
			if !personInControl(g) {
				t.Fatal("the person's input did not take over")
			}
			mustStatus(t, tap(s, dinely), StatusTookOver)
		})
	}
}

// TestHomeOnUnlockedPhoneTakesOver: Home on the mirror of an unlocked
// phone leaves the agent's app, so it takes over without asking the phone
// for its lock state.
func TestHomeOnUnlockedPhoneTakesOver(t *testing.T) {
	g, x := newLockGateway(t)
	s, first := connect(t, g, "Lunch")
	x.setAnswer(nil)
	if err := g.Key("pixel", driver.KeyHome); err != nil {
		t.Fatal(err)
	}
	if n := x.askCount(); n != 0 {
		t.Fatalf("Home on an unlocked phone read the lock %d times", n)
	}
	mustStatus(t, tap(s, ref(t, first, "Dinely")), StatusTookOver)
}
