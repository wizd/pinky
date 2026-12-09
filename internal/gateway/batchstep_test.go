package gateway

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/demo"
	"github.com/DIYgod/pinky/internal/policy"
	"github.com/DIYgod/pinky/internal/screen"
)

// settingsGateway opens the demo phone's Settings, whose switch Wi-Fi is on
// and turns with a tap, and Bluetooth off, under the default preset
// (payments only), whose rules let a switch's tap through.
func settingsGateway(t *testing.T, opts ...func(*Options)) (*Gateway, *Session, *demo.Device, *Result) {
	t.Helper()
	g, dev := newTestGateway(t, append([]func(*Options){func(o *Options) {
		if err := o.Policy.SetPreset(policy.PresetPayments); err != nil {
			t.Fatal(err)
		}
	}}, opts...)...)
	s, _ := connect(t, g, "Settings")
	res := s.Act(context.Background(), Call{}, Action{Tool: "launch", App: "Settings"})
	mustStatus(t, res, StatusSettled)
	return g, s, dev, res
}

// switchOn reports whether the switch with this label is on in a result's
// screen.
func switchOn(t *testing.T, res *Result, label string) bool {
	t.Helper()
	if res.Screen == nil {
		t.Fatalf("no screen in %+v", res)
	}
	for _, e := range res.Screen.Elements {
		if e.Role == screen.RoleSwitch && e.Label == label {
			return e.Has(screen.StateChecked)
		}
	}
	t.Fatalf("no switch %q:\n%s", label, res.Screen.Render())
	return false
}

// countInputs counts the demo phone's inputs of a kind.
func countInputs(dev *demo.Device, kind string) int {
	n := 0
	for _, in := range dev.Inputs() {
		if in.Kind == kind {
			n++
		}
	}
	return n
}

// stepTexts are the texts of a session's steps in Activity.
func stepTexts(g *Gateway, s *Session) []string {
	var out []string
	for _, st := range taskSteps(g, s) {
		out = append(out, st.Text)
	}
	return out
}

// scrollRows makes each swipe on the demo phone show another row, as a
// list scrolls, and from the swipe numbered from on (never when 0) show
// among them, too. It counts the swipes. The rows lie below the apps of the
// home screen, one of which Pinky hides (a blocked app's card).
func scrollRows(dev *demo.Device, show string, from int32) *atomic.Int32 {
	n := new(atomic.Int32)
	row := func(label string, y int) screen.Element {
		return screen.Element{Role: screen.RoleText, Label: label, Path: "list", Source: screen.SourceTree,
			Bounds: screen.Rect{X: 40, Y: y, W: 1000, H: 100}}
	}
	dev.OnInput(func(in demo.Input) {
		if in.Kind != "swipe" {
			return
		}
		k := n.Add(1)
		els := []screen.Element{row(fmt.Sprintf("Row %d", k), 1600)}
		if from > 0 && k >= from {
			els = append(els, row(show, 1800))
		}
		dev.SetOverlay(els)
	})
	return n
}

// A step can name its element by its text (find), on the screen it starts
// from: one match is acted on; none, or several, stop the batch with
// nothing done.
func TestBatchFind(t *testing.T) {
	ctx := context.Background()
	t.Run("one", func(t *testing.T) {
		g, s, _, _ := settingsGateway(t)
		res := s.Batch(ctx, BatchRequest{Steps: []Action{{Tool: "tap", Find: "wi-fi", Role: screen.RoleSwitch}}})
		mustStatus(t, res, StatusSettled)
		if switchOn(t, res, "Wi-Fi") {
			t.Fatalf("Wi-Fi is still on: %q", res.Steps[0].Message)
		}
		texts := stepTexts(g, s)
		if len(texts) == 0 || texts[len(texts)-1] != "Tapped “Wi-Fi”" {
			t.Fatalf("steps: %q", texts)
		}
	})
	t.Run("none", func(t *testing.T) {
		_, s, dev, _ := settingsGateway(t)
		for _, c := range []struct {
			a    Action
			want string
		}{
			// Whole words only, as phone_wait_for matches: "Blue" is not
			// "Bluetooth".
			{Action{Tool: "tap", Find: "Blue"}, "No element labelled “Blue” is on the screen. Nothing was done."},
			{Action{Tool: "tap", Find: "Wi-Fi", Role: screen.RoleButton},
				"No element labelled “Wi-Fi” with role button is on the screen. Nothing was done."},
		} {
			res := s.Batch(ctx, BatchRequest{Steps: []Action{c.a, {Tool: "key", Key: "back"}}})
			if res.Error != ErrNotFound || len(res.Steps) != 1 || res.Message != "Stopped at step 1 of 2." ||
				res.Steps[0].Message != c.want {
				t.Fatalf("find %q: error %q, %d steps, %q / %q", c.a.Find, res.Error, len(res.Steps), res.Message, res.Steps[0].Message)
			}
		}
		if n := countInputs(dev, "tap") + countInputs(dev, "key"); n != 0 || dev.Current() != "settings" {
			t.Fatalf("%d inputs, on %q", n, dev.Current())
		}
	})
	t.Run("several", func(t *testing.T) {
		_, s, dev, _ := settingsGateway(t)
		dev.Show("orders")
		seen := s.Observe(ctx, ObserveRequest{})
		res := s.Batch(ctx, BatchRequest{Steps: []Action{{Tool: "tap", Find: "reorder"}}})
		msg := res.Steps[0].Message
		if res.Error != ErrInvalidArgument || !strings.HasPrefix(msg, "2 elements labelled “reorder” are on the screen") ||
			!strings.Contains(msg, "Nothing was done.") {
			t.Fatalf("error %q: %q", res.Error, msg)
		}
		for _, label := range []string{"Reorder · Chicken rice bowl", "Reorder · Beef noodles"} {
			if want := fmt.Sprintf("[%d] button %q", ref(t, seen, label), label); !strings.Contains(msg, want) {
				t.Fatalf("%q misses %s", msg, want)
			}
		}
		if dev.Cart() != 0 {
			t.Fatal("a reorder was tapped")
		}
		res = s.Batch(ctx, BatchRequest{Steps: []Action{{Tool: "tap", Find: "Reorder · Beef noodles"}}})
		mustStatus(t, res, StatusSettled)
		if dev.Cart() != 1 {
			t.Fatalf("cart %d", dev.Cart())
		}
	})
	t.Run("text read from the picture", func(t *testing.T) {
		_, s, dev, _ := settingsGateway(t)
		// Below the rows, text only OCR reads; and OCR's reading of the
		// switch Wi-Fi's label, which is that switch again.
		dev.SetOverlay([]screen.Element{
			{Role: screen.RoleText, Label: "Battery saver", Bounds: screen.Rect{X: 40, Y: 1000, W: 400, H: 60}, Source: screen.SourceOCR},
			{Role: screen.RoleText, Label: "Wi-Fi", Bounds: screen.Rect{X: 60, Y: 340, W: 150, H: 60}, Source: screen.SourceOCR},
		})
		res := s.Batch(ctx, BatchRequest{Steps: []Action{{Tool: "tap", Find: "Battery saver"}, {Tool: "tap", Find: "Wi-Fi"}}})
		mustStatus(t, res, StatusSettled)
		var taps []screen.Point
		for _, in := range dev.Inputs() {
			if in.Kind == "tap" {
				taps = append(taps, in.P)
			}
		}
		if len(taps) != 2 || taps[0] != (screen.Point{X: 240, Y: 1030}) {
			t.Fatalf("taps at %v", taps)
		}
		if switchOn(t, res, "Wi-Fi") {
			t.Fatal("Wi-Fi is still on")
		}
		// Text read from the picture has no ref, which a type step needs.
		res = s.Batch(ctx, BatchRequest{Steps: []Action{{Tool: "type", Find: "Battery saver", Text: "x"}}})
		if res.Error != ErrNotFound || !strings.Contains(res.Steps[0].Message, "has no ref") {
			t.Fatalf("type: %q %q", res.Error, res.Steps[0].Message)
		}
	})
}

// A step with a condition runs only when the screen it starts from meets
// it. Otherwise it is skipped, says why, keeps no step in history, and the
// batch goes on.
func TestBatchConditions(t *testing.T) {
	ctx := context.Background()
	t.Run("skipped", func(t *testing.T) {
		g, s, dev, first := settingsGateway(t)
		res := s.Batch(ctx, BatchRequest{Steps: []Action{
			{Tool: "tap", Find: "Wi-Fi", If: Cond{Off: "Wi-Fi"}}, // it is on
			{Tool: "launch", App: "Dinely", If: Cond{NotShown: "Settings"}},
			{Tool: "swipe", Direction: "up", Until: "Battery", If: Cond{Shown: "Airplane mode"}},
			{Tool: "wait_for", Text: "Wi-Fi", If: Cond{On: "bluetooth"}}, // it is off
			{Tool: "key", Key: "back"},
		}})
		mustStatus(t, res, StatusSettled)
		if len(res.Steps) != 5 || res.Message != "" {
			t.Fatalf("ran %d steps: %q", len(res.Steps), res.Message)
		}
		for i, want := range []string{
			fmt.Sprintf("Skipped: the switch [%d] “Wi-Fi” is on.", ref(t, first, "Wi-Fi")),
			"Skipped: “Settings” is on the screen.",
			"Skipped: “Airplane mode” is not on the screen.",
			fmt.Sprintf("Skipped: the switch [%d] “Bluetooth” is off.", ref(t, first, "Bluetooth")),
		} {
			if st := res.Steps[i]; !st.Skipped || st.IsError() || st.Status != StatusSettled || st.Message != want {
				t.Fatalf("step %d: skipped %v, %q %q %q", i+1, st.Skipped, st.Error, st.Status, st.Message)
			}
		}
		if res.Steps[4].Skipped || dev.Current() != "home" {
			t.Fatalf("the last step did not run: on %q", dev.Current())
		}
		if n := countInputs(dev, "tap") + countInputs(dev, "swipe"); n != 0 || countInputs(dev, "launch") != 1 {
			t.Fatalf("inputs: %+v", dev.Inputs())
		}
		for _, text := range stepTexts(g, s) {
			if strings.HasPrefix(text, "Tapped") || strings.HasPrefix(text, "Swiped") || strings.HasPrefix(text, "Waited") ||
				strings.Contains(text, "Dinely") {
				t.Fatalf("history keeps a skipped step: %q", stepTexts(g, s))
			}
		}
	})
	t.Run("met", func(t *testing.T) {
		_, s, dev, _ := settingsGateway(t)
		res := s.Batch(ctx, BatchRequest{Steps: []Action{
			{Tool: "tap", Find: "Wi-Fi", Role: screen.RoleSwitch, If: Cond{On: "Wi-Fi"}},
			{Tool: "tap", Find: "Wi-Fi", Role: screen.RoleSwitch, If: Cond{On: "Wi-Fi"}}, // off now
			{Tool: "key", Key: "back", If: Cond{Shown: "About phone"}},
		}})
		mustStatus(t, res, StatusSettled)
		if len(res.Steps) != 3 || res.Steps[0].Skipped || !res.Steps[1].Skipped || res.Steps[2].Skipped {
			t.Fatalf("steps: %d, %q", len(res.Steps), res.Message)
		}
		if countInputs(dev, "tap") != 1 || dev.Current() != "home" {
			t.Fatalf("inputs: %+v, on %q", dev.Inputs(), dev.Current())
		}
	})
	t.Run("no such switch", func(t *testing.T) {
		_, s, dev, _ := settingsGateway(t)
		res := s.Batch(ctx, BatchRequest{Steps: []Action{
			{Tool: "key", Key: "back", If: Cond{On: "Airplane mode"}},
			{Tool: "key", Key: "home"},
		}})
		if res.Error != ErrNotFound || len(res.Steps) != 1 || res.Message != "Stopped at step 1 of 2." ||
			!strings.HasPrefix(res.Steps[0].Message, "No switch labelled “Airplane mode” is on the screen, so the step's condition cannot be checked.") {
			t.Fatalf("error %q, %d steps, %q / %q", res.Error, len(res.Steps), res.Message, res.Steps[0].Message)
		}
		if countInputs(dev, "key") != 0 || dev.Current() != "settings" {
			t.Fatalf("inputs: %+v", dev.Inputs())
		}
	})
}

// A swipe with until swipes until the text shows, max_swipes times at most,
// and stops the batch when it does not.
func TestBatchSwipeUntil(t *testing.T) {
	ctx := context.Background()
	t.Run("found", func(t *testing.T) {
		g, s, dev, _ := settingsGateway(t)
		swipes := scrollRows(dev, "Battery", 3)
		res := s.Batch(ctx, BatchRequest{Steps: []Action{
			{Tool: "swipe", Direction: "up", Until: "battery"},
			{Tool: "tap", Find: "Battery"},
		}})
		mustStatus(t, res, StatusSettled)
		st := res.Steps[0]
		if len(res.Steps) != 2 || st.Matched == nil || !*st.Matched ||
			!strings.HasPrefix(st.Message, "Swiped up 3 times; “battery” is on the screen now.") {
			t.Fatalf("%d steps: %q", len(res.Steps), st.Message)
		}
		if swipes.Load() != 3 || countInputs(dev, "tap") != 1 {
			t.Fatalf("inputs: %+v", dev.Inputs())
		}
		// The step shows what changed since the screen before it: the last
		// row, not the ones it swiped past.
		diff := strings.Join(st.Diff, "\n")
		if !strings.Contains(diff, `"Row 3"`) || strings.Contains(diff, `"Row 2"`) || !strings.Contains(diff, `"Battery"`) {
			t.Fatalf("diff:\n%s", diff)
		}
		n := 0
		for _, text := range stepTexts(g, s) {
			if text == "Swiped up" {
				n++
			}
		}
		if n != 3 {
			t.Fatalf("history: %q", stepTexts(g, s))
		}
	})
	t.Run("not within max_swipes", func(t *testing.T) {
		_, s, dev, _ := settingsGateway(t)
		swipes := scrollRows(dev, "", 0)
		res := s.Batch(ctx, BatchRequest{Steps: []Action{
			{Tool: "swipe", Direction: "up", Until: "Battery", MaxSwipes: 3},
			{Tool: "key", Key: "back"},
		}})
		mustStatus(t, res, StatusSettled)
		st := res.Steps[0]
		if len(res.Steps) != 1 || st.Matched == nil || *st.Matched ||
			!strings.HasPrefix(st.Message, "Swiped up 3 times, the most this step allows; “Battery” has not appeared.") ||
			res.Message != "Stopped at step 1 of 2: its swipes did not bring “Battery” onto the screen. Not done: step 2." {
			t.Fatalf("%d steps: %q / %q", len(res.Steps), st.Message, res.Message)
		}
		if swipes.Load() != 3 || dev.Current() != "settings" {
			t.Fatalf("%d swipes, on %q", swipes.Load(), dev.Current())
		}
	})
	t.Run("end of the list", func(t *testing.T) {
		_, s, dev, _ := settingsGateway(t)
		res := s.Batch(ctx, BatchRequest{Steps: []Action{{Tool: "swipe", Direction: "up", Until: "Battery"}}})
		st := res.Steps[0]
		if st.Matched == nil || *st.Matched || !strings.Contains(st.Message, "Swiped up once; the last swipe moved nothing") {
			t.Fatalf("%q", st.Message)
		}
		if n := countInputs(dev, "swipe"); n != 1 {
			t.Fatalf("%d swipes", n)
		}
	})
	t.Run("there already", func(t *testing.T) {
		_, s, dev, _ := settingsGateway(t)
		res := s.Batch(ctx, BatchRequest{Steps: []Action{{Tool: "swipe", Direction: "up", Until: "Bluetooth"}}})
		mustStatus(t, res, StatusSettled)
		st := res.Steps[0]
		if st.Matched == nil || !*st.Matched || st.Message != "“Bluetooth” is on the screen already, so it did not swipe." {
			t.Fatalf("%q", st.Message)
		}
		if n := countInputs(dev, "swipe"); n != 0 {
			t.Fatalf("%d swipes", n)
		}
	})
	t.Run("out of time", func(t *testing.T) {
		// Each swipe counts against the call's budget as a step does: with
		// 1 s, no second swipe starts.
		s, dev, _ := budgetGateway(t, time.Second)
		swipes := scrollRows(dev.Device, "", 0)
		res := s.Batch(ctx, BatchRequest{Steps: []Action{
			{Tool: "swipe", Direction: "up", Until: "Battery"},
			{Tool: "key", Key: "home"},
		}})
		st := res.Steps[0]
		if len(res.Steps) != 1 || st.Matched == nil || *st.Matched ||
			!strings.HasPrefix(st.Message, "Swiped up once; “Battery” has not appeared yet.") {
			t.Fatalf("%d steps: %q", len(res.Steps), st.Message)
		}
		if want := "Ran part of step 1 of 2, then stopped: the call's 1 s were running out. " +
			"Not done: the rest of step 1, then step 2; continue with it in a new call."; res.Message != want {
			t.Fatalf("message: %q", res.Message)
		}
		if swipes.Load() != 1 || countInputs(dev.Device, "key") != 0 {
			t.Fatalf("inputs: %+v", dev.Inputs())
		}
	})
}

// A wait_for step waits as phone_wait_for does, within the call's budget,
// and stops the batch when what it waited for does not come.
func TestBatchWaitFor(t *testing.T) {
	ctx := context.Background()
	t.Run("comes", func(t *testing.T) {
		g, s, dev, _ := settingsGateway(t)
		res := s.Batch(ctx, BatchRequest{Steps: []Action{
			{Tool: "wait_for", Text: "Airplane mode", Gone: true},
			{Tool: "wait_for", Any: []string{"Download complete", "about phone"}},
			{Tool: "key", Key: "back"},
		}})
		mustStatus(t, res, StatusSettled)
		if len(res.Steps) != 3 || *res.Steps[0].Matched != true || *res.Steps[1].Matched != true || dev.Current() != "home" {
			t.Fatalf("%d steps: %q, on %q", len(res.Steps), res.Message, dev.Current())
		}
		texts := stepTexts(g, s)
		if !strings.Contains(strings.Join(texts, "\n"), "Waited for “Download complete / about phone”") {
			t.Fatalf("history: %q", texts)
		}
	})
	t.Run("times out", func(t *testing.T) {
		_, s, dev, _ := settingsGateway(t)
		res := s.Batch(ctx, BatchRequest{Steps: []Action{
			{Tool: "wait_for", Text: "Download complete", TimeoutMS: 300},
			{Tool: "key", Key: "back"},
		}})
		mustStatus(t, res, StatusSettled)
		st := res.Steps[0]
		if len(res.Steps) != 1 || st.Matched == nil || *st.Matched ||
			res.Message != "Stopped at step 1 of 2: the wait ended without what it waited for. Not done: step 2." {
			t.Fatalf("%d steps: %q / %q", len(res.Steps), st.Message, res.Message)
		}
		if dev.Current() != "settings" {
			t.Fatalf("on %q", dev.Current())
		}
	})
	t.Run("out of time", func(t *testing.T) {
		s, dev, _ := budgetGateway(t, time.Second)
		start := time.Now()
		res := s.Batch(ctx, BatchRequest{Steps: []Action{
			{Tool: "wait_for", Text: "Download complete", TimeoutMS: 5000},
			{Tool: "key", Key: "home"},
			{Tool: "key", Key: "back"},
		}})
		if took := time.Since(start); took > 2*time.Second {
			t.Fatalf("the call took %v", took)
		}
		st := res.Steps[0]
		if len(res.Steps) != 1 || st.Matched == nil || *st.Matched ||
			!strings.HasSuffix(st.Message, "The call's 1 s ran out before the wait's 5 s did.") {
			t.Fatalf("%d steps: %q", len(res.Steps), st.Message)
		}
		if want := "Ran part of step 1 of 3, then stopped: the call's 1 s were running out. " +
			"Not done: the rest of step 1, then steps 2-3; continue with it in a new call."; res.Message != want {
			t.Fatalf("message: %q", res.Message)
		}
		if countInputs(dev.Device, "key") != 0 {
			t.Fatalf("inputs: %+v", dev.Inputs())
		}
	})
}

// When the call's budget runs out between steps, the result names the
// steps not done, whatever kind the steps are.
func TestBatchBudgetNamesStepsNotDone(t *testing.T) {
	s, dev, _ := budgetGateway(t, time.Second)
	res := s.Batch(context.Background(), BatchRequest{Steps: []Action{
		{Tool: "wait_for", Text: "Dinely"},
		{Tool: "tap", Find: "Dinely"},
		{Tool: "key", Key: "home", If: Cond{Shown: "Dinely"}},
	}})
	mustStatus(t, res, StatusSettled)
	if want := "Ran step 1 of 3, then stopped: the phone is answering slowly and the call's 1 s were running out. " +
		"Not done: steps 2-3; continue with it in a new call."; len(res.Steps) != 1 || res.Message != want {
		t.Fatalf("%d steps: %q", len(res.Steps), res.Message)
	}
	if n := countInputs(dev.Device, "tap"); n != 0 {
		t.Fatalf("%d taps", n)
	}
}

// What only a phone_batch step takes is checked before anything runs.
func TestBatchStepArguments(t *testing.T) {
	pt := &screen.Point{X: 10, Y: 10}
	for _, c := range []struct {
		a    Action
		want string // "" for a valid step
	}{
		{Action{Tool: "tap", Find: "OK", Role: screen.RoleButton, If: Cond{Off: "Wi-Fi"}}, ""},
		{Action{Tool: "type", Find: "Search", Text: "noodles"}, ""},
		{Action{Tool: "swipe", Find: "Results", Direction: "up", Until: "Beef", MaxSwipes: MaxUntilSwipes}, ""},
		{Action{Tool: "drag", Find: "Calculator", To: pt}, ""},
		{Action{Tool: "launch", App: "Dinely", If: Cond{NotShown: "Dinely"}}, ""},
		{Action{Tool: "wait_for", Any: []string{"Done", "Failed"}, Gone: true, TimeoutMS: 45000}, ""},
		{Action{Tool: "tap", Find: "OK", If: Cond{Shown: "A", Off: "B"}}, "one condition"},
		{Action{Tool: "tap", Find: " "}, "not blank"},
		{Action{Tool: "key", Key: "back", If: Cond{Shown: "\t"}}, "not blank"},
		{Action{Tool: "tap", Ref: 3, Role: screen.RoleButton}, "role goes with find"},
		{Action{Tool: "tap", Find: "OK", Role: "slider"}, "unknown role"},
		{Action{Tool: "tap", Ref: 3, Until: "OK"}, "until and max_swipes go with swipe steps only"},
		{Action{Tool: "swipe", Direction: "up", MaxSwipes: 3}, "max_swipes goes with until"},
		{Action{Tool: "swipe", Direction: "up", Until: "OK", MaxSwipes: MaxUntilSwipes + 1}, "max_swipes must be between 1 and"},
		{Action{Tool: "tap", Ref: 3, TimeoutMS: 100}, "go with wait_for steps only"},
		{Action{Tool: "key", Key: "back", Find: "OK"}, "find goes with tap, type, swipe, pinch and drag steps"},
		{Action{Tool: "tap", Find: "OK", Ref: 3}, "find or ref"},
		{Action{Tool: "tap", Find: "OK", Point: pt}, "find or x and y"},
		{Action{Tool: "drag", Find: "OK", From: pt, To: pt}, "find or from"},
		{Action{Tool: "swipe", Find: "List"}, "needs a direction"},
		{Action{Tool: "wait_for"}, "text is required"},
		{Action{Tool: "wait_for", Text: "OK", Ref: 3}, "wait_for takes text, any, gone, area and timeout_ms"},
		{Action{Tool: "wait_for", Text: "OK", TimeoutMS: 46000}, "timeout_ms must be between 0 and 45000"},
	} {
		res := c.a.check()
		switch {
		case c.want == "" && res != nil:
			t.Errorf("%+v: %q", c.a, res.Message)
		case c.want != "" && (res == nil || res.Error != ErrInvalidArgument || !strings.Contains(res.Message, c.want)):
			t.Errorf("%+v: want %q, got %+v", c.a, c.want, res)
		}
	}

	_, s, dev, _ := settingsGateway(t)
	ctx := context.Background()
	res := s.Batch(ctx, BatchRequest{Steps: []Action{{Tool: "key", Key: "back"}, {Tool: "tap", Find: " "}}})
	if res.Error != ErrInvalidArgument || !strings.HasPrefix(res.Message, "step 2: ") || dev.Current() != "settings" {
		t.Fatalf("batch: %q %q, on %q", res.Error, res.Message, dev.Current())
	}
	// The tools of their own take none of it.
	for _, a := range []Action{{Tool: "tap", Find: "Wi-Fi"}, {Tool: "key", Key: "back", If: Cond{Shown: "Wi-Fi"}}, {Tool: "wait_for", Text: "Wi-Fi"}} {
		if res := s.Act(ctx, Call{}, a); res.Error != ErrInvalidArgument || !strings.Contains(res.Message, "phone_batch steps only") {
			t.Fatalf("act %+v: %q %q", a, res.Error, res.Message)
		}
	}
	if len(dev.Inputs()) != 1 { // the launch
		t.Fatalf("inputs: %+v", dev.Inputs())
	}
}

// A step that names its element by text asks as any other when the rules
// say so. The batch's message says to repeat it from that step on, with the
// approval_id on it; so repeated, the step finds its element by text again
// and runs, the steps after it run too, and the ones before it do not run
// again.
func TestBatchFindAsks(t *testing.T) {
	g, dev := newTestGateway(t, func(o *Options) { o.MaxBlock = 20 * time.Millisecond })
	s, _ := connect(t, g, "Lunch")
	toCart(t, s)
	ctx := context.Background()
	steps := []Action{
		{Tool: "type", Find: "Note for the restaurant", Text: "No onions"},
		{Tool: "tap", Find: "Place order"},
		{Tool: "key", Key: "home"},
	}
	res := s.Batch(ctx, BatchRequest{Steps: steps})
	if res.Status != StatusPending || res.ApprovalID == "" || res.Rule != "Payments" || len(res.Steps) != 2 {
		t.Fatalf("batch: %+v", res)
	}
	want := fmt.Sprintf("Stopped at step 2 of 3, which waits for the person: to go on, repeat the batch from step 2 on, with approval_id %q on that step.", res.ApprovalID)
	if res.Message != want {
		t.Fatalf("message %q, want %q", res.Message, want)
	}
	if err := g.Decide(waitNeed(t, g).ID, AllowOnce, ""); err != nil {
		t.Fatal(err)
	}
	steps = steps[1:]
	steps[0].ApprovalID = res.ApprovalID
	res = s.Batch(ctx, BatchRequest{Steps: steps})
	mustStatus(t, res, StatusSettled)
	if len(res.Steps) != 2 || res.Steps[0].Screen == nil || !strings.Contains(res.Steps[0].Screen.Render(), "Order placed") {
		t.Fatalf("the approved step did not run: %+v", res)
	}
	if dev.Current() != "home" || countInputs(dev, "type") != 1 {
		t.Fatalf("on %q after %+v", dev.Current(), dev.Inputs())
	}
}

// A step the person approved runs only on the screen they were asked
// about. When, repeated with the approval_id, its text finds another
// element than the one they were asked about (with another label, or
// elsewhere), or its condition no longer holds, it is stale and nothing is
// done, nor are the steps after it.
func TestBatchApprovedStepStale(t *testing.T) {
	pay := func(label string, y int) []screen.Element {
		return []screen.Element{{Role: screen.RoleButton, Label: label, Source: screen.SourceTree,
			Bounds: screen.Rect{X: 40, Y: y, W: 1000, H: 140}}}
	}
	// Text read from the screen's picture only: the screen's text, which the
	// approval compares, leaves it out while the tree has elements, so only
	// the step's condition sees it.
	changed := []screen.Element{{Role: screen.RoleText, Label: "Price changed", Source: screen.SourceOCR,
		Bounds: screen.Rect{X: 40, Y: 1800, W: 600, H: 60}}}
	for _, tc := range []struct {
		name          string
		step          Action
		before, after []screen.Element
	}{
		{"another label", Action{Tool: "tap", Find: "Pay now"}, pay("Pay now · $12.80", 1500), pay("Pay now · $18.40", 1500)},
		{"elsewhere", Action{Tool: "tap", Find: "Pay now"}, pay("Pay now · $12.80", 1500), pay("Pay now · $12.80", 1800)},
		{"condition", Action{Tool: "tap", Find: "Place order", If: Cond{NotShown: "Price changed"}}, nil, changed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, dev := newTestGateway(t, func(o *Options) { o.MaxBlock = 20 * time.Millisecond })
			s, _ := connect(t, g, "Lunch")
			toCart(t, s)
			dev.SetOverlay(tc.before)
			ctx := context.Background()
			s.Observe(ctx, ObserveRequest{})
			taps := countInputs(dev, "tap")
			steps := []Action{tc.step, {Tool: "key", Key: "home"}}
			res := s.Batch(ctx, BatchRequest{Steps: steps})
			if res.Status != StatusPending || res.ApprovalID == "" || len(res.Steps) != 1 {
				t.Fatalf("batch: %+v", res)
			}
			if err := g.Decide(waitNeed(t, g).ID, AllowOnce, ""); err != nil {
				t.Fatal(err)
			}
			dev.SetOverlay(tc.after)
			steps[0].ApprovalID = res.ApprovalID
			res = s.Batch(ctx, BatchRequest{Steps: steps})
			if res.Status != StatusStale || len(res.Steps) != 1 || !strings.Contains(res.Steps[0].Message, "changed while the approval waited") {
				t.Fatalf("repeated: %+v", res)
			}
			if countInputs(dev, "tap") != taps || countInputs(dev, "key") != 0 || dev.Current() != "cart" {
				t.Fatalf("on %q after %+v", dev.Current(), dev.Inputs())
			}
		})
	}
}

// A step that taps a key of a passcode keypad the person cannot see by its
// text keeps which key out of history, as a tap by ref there does, whether
// the rules refuse the tap or the text matches more than one element.
func TestBatchFindHiddenKeypad(t *testing.T) {
	g, dev := newTestGateway(t)
	s, _ := connect(t, g, "Bookkeeping")
	keys := []screen.Element{{Role: screen.RoleText, Label: "Step 5 of 6", Source: screen.SourceTree,
		Bounds: screen.Rect{X: 100, Y: 1000, W: 750, H: 100}}}
	for i, l := range []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "FaceID", "0", "Delete"} {
		keys = append(keys, screen.Element{Role: screen.RoleButton, Label: l, Source: screen.SourceTree,
			States: []string{screen.StateNotInScreenshot}, Bounds: screen.Rect{X: 100 + i%3*250, Y: 1300 + i/3*160, W: 250, H: 160}})
	}
	dev.SetOverlay(keys)
	ctx := context.Background()
	s.Observe(ctx, ObserveRequest{})
	res := s.Batch(ctx, BatchRequest{Steps: []Action{{Tool: "tap", Find: "5", Role: screen.RoleButton}}})
	if len(res.Steps) != 1 || res.Steps[0].Status != StatusBlocked || res.Steps[0].Rule != policy.RuleCredentials {
		t.Fatalf("the key: %+v", res)
	}
	res = s.Batch(ctx, BatchRequest{Steps: []Action{{Tool: "tap", Find: "5"}}}) // the key and the text above it
	if res.Error != ErrInvalidArgument || !strings.HasPrefix(res.Steps[0].Message, "2 elements labelled “5”") {
		t.Fatalf("two matches: %+v", res.Steps[0])
	}
	if countInputs(dev, "tap") != 0 {
		t.Fatalf("a key was tapped: %+v", dev.Inputs())
	}
	steps := taskSteps(g, s)
	if len(steps) < 2 {
		t.Fatalf("steps: %+v", steps)
	}
	for _, st := range steps[len(steps)-2:] {
		if !strings.HasSuffix(st.Text, ": Tapped “•”") || strings.Contains(st.Args, "find") || strings.Contains(st.Args, `"5"`) {
			t.Fatalf("step %q %s", st.Text, st.Args)
		}
	}
}
