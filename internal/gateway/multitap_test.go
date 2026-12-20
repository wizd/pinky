package gateway

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/policy"
	"github.com/DIYgod/pinky/internal/screen"
)

// TestTapCountChecked: a tap goes once, twice or three times; anything
// else, a long press that would repeat, or a count on another tool is an
// invalid argument that does nothing.
func TestTapCountChecked(t *testing.T) {
	at := &screen.Point{X: 100, Y: 200}
	for _, c := range []struct {
		a  Action
		ok bool
	}{
		{Action{Tool: "tap", Point: at}, true},
		{Action{Tool: "tap", Point: at, Count: 1}, true},
		{Action{Tool: "tap", Point: at, Count: 2}, true},
		{Action{Tool: "tap", Point: at, Count: 3}, true},
		{Action{Tool: "tap", Point: at, Count: 4}, false},
		{Action{Tool: "tap", Point: at, Count: -1}, false},
		{Action{Tool: "tap", Point: at, LongPress: true, Count: 1}, true},
		{Action{Tool: "tap", Point: at, LongPress: true, Count: 2}, false},
		{Action{Tool: "swipe", Direction: "up", Count: 2}, false},
		{Action{Tool: "key", Key: "back", Count: 2}, false},
	} {
		res := c.a.check()
		if c.ok != (res == nil) {
			t.Errorf("%+v: check %+v", c.a, res)
		}
		if res != nil && res.Error != ErrInvalidArgument {
			t.Errorf("%+v: error %q", c.a, res.Error)
		}
	}
}

// TestTapCountBound: the approval binds the count, so an approval given for
// a single tap cannot be spent on a double tap at the same place, and the
// history and titles say which tap it was.
func TestTapCountBound(t *testing.T) {
	at := &screen.Point{X: 540, Y: 1200}
	one, two, three := Action{Tool: "tap", Point: at}, Action{Tool: "tap", Point: at, Count: 2}, Action{Tool: "tap", Point: at, Count: 3}
	if one.digest() != (Action{Tool: "tap", Point: at, Count: 1}).digest() {
		t.Error("count 1 is not a plain tap")
	}
	if one.digest() == two.digest() || two.digest() == three.digest() {
		t.Errorf("digests %q %q %q", one.digest(), two.digest(), three.digest())
	}
	if got := one.args(Call{}); strings.Contains(got, "count") {
		t.Errorf("a single tap records a count: %s", got)
	}
	if got := two.args(Call{}); !strings.Contains(got, `"count":2`) {
		t.Errorf("args %s", got)
	}
	for _, c := range []struct {
		a           Action
		target      *screen.Element
		title, step string
	}{
		{a: two, title: "Double-tap at 540,1200?", step: "Double-tapped at 540,1200"},
		{a: three, title: "Triple-tap at 540,1200?", step: "Triple-tapped at 540,1200"},
		{a: Action{Tool: "tap", Count: 2}, target: &screen.Element{Label: "Like"}, title: "Double-tap “Like”?", step: "Double-tapped “Like”"},
	} {
		p := &prep{target: c.target}
		p.desc = describe(c.a, p)
		if got := approvalTitle(c.a, p, policy.Verdict{}); got != c.title {
			t.Errorf("%s: the title %q, want %q", c.step, got, c.title)
		}
		if p.desc != c.step {
			t.Errorf("%s: history says %q", c.step, p.desc)
		}
	}
}

// TestDoubleTapAsksAsATap: a double tap on something a rule asks about asks
// once, as a single tap there would (with the rule's own title); the approval for it does not cover a
// single tap, and once allowed the phone gets the taps as one gesture.
func TestDoubleTapAsksAsATap(t *testing.T) {
	g, dev := newTestGateway(t, func(o *Options) { o.MaxBlock = 50 * time.Millisecond })
	s, _ := connect(t, g, "Lunch")
	cart := toCart(t, s)
	place := ref(t, cart, "Place order · $12.80")
	ctx := context.Background()
	double := Action{Tool: "tap", Ref: place, Count: 2}
	r := s.Act(ctx, Call{}, double)
	mustStatus(t, r, StatusPending)
	if n := len(g.Needs()); n != 1 {
		t.Fatalf("%d needs", n)
	}
	if need := g.Needs()[0]; need.Rule != "Payments" {
		t.Fatalf("need: %+v", need)
	}
	id := r.ApprovalID
	if err := g.Decide(id, AllowOnce, ""); err != nil {
		t.Fatal(err)
	}
	// The single tap the approval was not given for.
	if res := s.Act(ctx, Call{ApprovalID: id}, Action{Tool: "tap", Ref: place}); res.Error != ErrInvalidArgument {
		t.Fatalf("a single tap with the double tap's approval: %+v", res)
	}
	before := len(dev.Inputs())
	r = s.Act(ctx, Call{ApprovalID: id}, double)
	mustStatus(t, r, StatusSettled)
	in := dev.Inputs()[before:]
	if len(in) != 1 || in[0].Kind != "tap" || in[0].Count != 2 {
		t.Fatalf("inputs: %+v", in)
	}
	if dev.Current() != "done" {
		t.Fatalf("screen %q", dev.Current())
	}
}
