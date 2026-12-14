package gateway

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/DIYgod/pinky/internal/demo"
	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/screen"
)

// placeDev is a demo phone whose reads give the elements with chosen
// labels without a position, as an iPhone's read through the
// accessibility inspector gives those OCR does not place.
type placeDev struct {
	*demo.Device
	mu    sync.Mutex
	blank map[string]bool
}

func (d *placeDev) Observe(ctx context.Context, opt driver.ObserveOptions) (*screen.Screen, error) {
	s, err := d.Device.Observe(ctx, opt)
	if err != nil {
		return s, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range s.Elements {
		if d.blank[s.Elements[i].Label] {
			s.Elements[i].Bounds = screen.Rect{}
		}
	}
	return s, nil
}

// unplace makes reads give the elements with these labels without a
// position, and every other with its own.
func (d *placeDev) unplace(labels ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.blank = map[string]bool{}
	for _, l := range labels {
		d.blank[l] = true
	}
}

func placeGateway(t *testing.T) (*Gateway, *placeDev) {
	t.Helper()
	base := demo.NewDevice("iphone", "iPhone 17", driver.IOS)
	dev := &placeDev{Device: base}
	g := newDevGateway(t, base, dev, func(o *Options) {
		o.Providers = []driver.Provider{videoProvider{demo.NewProvider(driver.IOS, base), dev}}
	})
	return g, dev
}

// iphoneUnplaced is the note on elements without a position on an iPhone.
var iphoneUnplaced = fmt.Sprintf(unplacedAppleNote, "iPhone")

// unplacedNotes counts the notes on elements without a position in a
// result and its steps.
func unplacedNotes(res *Result) int {
	n := strings.Count(res.Message, "Elements without @x,y have no position")
	for _, st := range res.Steps {
		n += unplacedNotes(st)
	}
	return n
}

// A read with elements without a position says why, once (GitHub issue
// #291: an agent saw [27] button "Exit" without @x,y in some reads of a
// screen and with it in others, and nothing told it why): not with the
// reads after it that list some too, again after a read without any.
func TestUnplacedElementsSaidOnce(t *testing.T) {
	ctx := context.Background()
	g, dev := placeGateway(t)
	dev.unplace("Chatter")
	s, res := connect(t, g, "Read the screen")
	if !strings.Contains(res.Message, iphoneUnplaced) || unplacedNotes(res) != 1 {
		t.Fatalf("connect: %q", res.Message)
	}
	if !strings.Contains(res.Screen.Render(), `button "Chatter"`+"\n") {
		t.Fatalf("screen:\n%s", res.Screen.Render())
	}
	observe := func(want int) *Result {
		t.Helper()
		res := s.Observe(ctx, ObserveRequest{})
		mustStatus(t, res, StatusSettled)
		if n := unplacedNotes(res); n != want {
			t.Fatalf("%d notes, want %d: %q", n, want, res.Message)
		}
		return res
	}
	observe(0) // the same screen
	dev.unplace("Chatter", "Settings")
	observe(0) // another one
	dev.unplace("Settings")
	observe(0)
	dev.unplace()
	observe(0)
	dev.unplace("Chatter")
	observe(1) // after a read without any
	// A client that connects again hears of them again.
	res = s.Connect(ctx, ConnectRequest{Task: "Read the screen"})
	mustStatus(t, res, StatusSettled)
	if unplacedNotes(res) != 1 {
		t.Fatalf("connect again: %q", res.Message)
	}
}

// An action's result, a diff, says it when it brings an element without a
// position; a phone_batch says it once, with the step whose screen first
// lists it.
func TestUnplacedElementsAfterActions(t *testing.T) {
	ctx := context.Background()
	g, dev := placeGateway(t)
	s, res := connect(t, g, "Reorder lunch")
	if unplacedNotes(res) != 0 {
		t.Fatalf("connect: %q", res.Message)
	}
	res = s.Act(ctx, Call{}, Action{Tool: "launch", App: "Dinely"})
	mustStatus(t, res, StatusSettled)
	if unplacedNotes(res) != 0 {
		t.Fatalf("launch: %q", res.Message)
	}
	orders := ref(t, res, "Orders")
	dev.unplace("Account")
	res = s.Act(ctx, Call{}, Action{Tool: "swipe", Direction: "up"})
	mustStatus(t, res, StatusSettled)
	if res.Full || !strings.Contains(strings.Join(res.Diff, "\n"), `"Account"`) ||
		unplacedNotes(res) != 1 || !strings.Contains(res.Message, iphoneUnplaced) {
		t.Fatalf("swipe (full %v, diff %q): %q", res.Full, res.Diff, res.Message)
	}
	dev.unplace()
	if res = s.Observe(ctx, ObserveRequest{}); unplacedNotes(res) != 0 {
		t.Fatalf("observe: %q", res.Message)
	}
	dev.unplace("Last week")
	res = s.Batch(ctx, BatchRequest{Steps: []Action{
		{Tool: "wait_for", Text: "Search dishes"},
		{Tool: "tap", Ref: orders},
		{Tool: "wait_for", Text: "Beef noodles"},
	}})
	mustStatus(t, res, StatusSettled)
	if len(res.Steps) != 3 || unplacedNotes(res) != 1 || unplacedNotes(res.Steps[1]) != 1 {
		var msgs []string
		for _, st := range res.Steps {
			msgs = append(msgs, st.Message)
		}
		t.Fatalf("batch: %q, steps %q", res.Message, msgs)
	}
}

// Neither OCR's lines nor AssistiveTouch's open menu, which the iOS driver
// lists without a position on purpose, count.
func TestUnplacedElementsLeaveOut(t *testing.T) {
	ctx := context.Background()
	g, dev := placeGateway(t)
	s, _ := connect(t, g, "Read the screen")
	dev.SetOverlay([]screen.Element{
		{Role: screen.RoleText, Label: "Lens", Source: screen.SourceOCR},
		{Role: screen.RoleOther, Label: "AssistiveTouch menu", Path: assistiveTouchPath, Source: screen.SourceTree},
	})
	res := s.Observe(ctx, ObserveRequest{})
	mustStatus(t, res, StatusSettled)
	if !strings.Contains(res.Screen.Render(), `"AssistiveTouch menu"`) || unplacedNotes(res) != 0 {
		t.Fatalf("%q:\n%s", res.Message, res.Screen.Render())
	}
}

// Nor does what Pinky hid of a blocked app without a place, its card in
// recent apps or its banner, whose line says what it is, nor another app's
// banner whose frames are another process's: reading the screen again
// places none of them. An element without a position besides them still
// brings the note.
func TestUnplacedElementsLeaveOutHidden(t *testing.T) {
	ctx := context.Background()
	g, dev := placeGateway(t)
	s, _ := connect(t, g, "Read the screen")
	// Wallet is blocked by default; its name in the app switcher is too
	// small to be its card.
	dev.SetOverlay([]screen.Element{
		{Role: screen.RoleText, Label: "Wallet", Path: "com.apple.springboard/AppSwitcher", Source: screen.SourceTree,
			Bounds: screen.Rect{X: 200, Y: 300, W: 300, H: 50}},
		{Role: screen.RoleButton, Label: "Wallet, Apple Card, $12.00 at Café Lumen", ID: screen.NotificationID("com.apple.Passbook"),
			Path: "com.apple.springboard", Source: screen.SourceTree},
		{Role: screen.RoleButton, Label: "Messages, Anna, Lunch?", ID: screen.NotificationID("com.apple.MobileSMS"),
			Path: "com.apple.springboard", Source: screen.SourceTree},
		{Role: screen.RoleText, Label: "Lens", Source: screen.SourceOCR},
	})
	res := s.Observe(ctx, ObserveRequest{})
	mustStatus(t, res, StatusSettled)
	text := res.Screen.Render()
	if !strings.Contains(text, `other "`+hiddenCard+`"`+"\n") || !strings.Contains(text, `other "`+hiddenNotification+`"`+"\n") ||
		!strings.Contains(text, `button "Messages, Anna, Lunch?"`+"\n") || strings.Contains(text, "Café") || unplacedNotes(res) != 0 {
		t.Fatalf("%q:\n%s", res.Message, text)
	}
	dev.unplace("Chatter")
	res = s.Observe(ctx, ObserveRequest{})
	mustStatus(t, res, StatusSettled)
	if unplacedNotes(res) != 1 || !strings.Contains(res.Message, iphoneUnplaced) {
		t.Fatalf("with a button without a position: %q:\n%s", res.Message, res.Screen.Render())
	}
}

// The note names an iPad as one, and another phone without speaking of
// iOS's accessibility service.
func TestUnplacedNoteNamesTheDevice(t *testing.T) {
	g := &Gateway{}
	s := &screen.Screen{Elements: []screen.Element{{Role: screen.RoleButton, Label: "Exit", Source: screen.SourceTree}}}
	for _, c := range []struct {
		info driver.Info
		want string
	}{
		{driver.Info{Platform: driver.IOS, Model: "iPad Pro (11-inch)"}, fmt.Sprintf(unplacedAppleNote, "iPad")},
		{driver.Info{Platform: driver.IOS, Model: "iPhone 17"}, iphoneUnplaced},
		{driver.Info{Platform: driver.Android, Model: "Pixel 9"}, unplacedNote},
	} {
		l := &lease{dev: &device{info: c.info}}
		if got := g.unplacedNoteLocked(l, s); got != c.want {
			t.Errorf("%s: %q", c.info.Model, got)
		}
	}
}

// A swipe with until shows only its last read: the note that went with a
// read before it goes with the step, while its last read lists such an
// element. On a phone other than an iPhone the note does not speak of one.
func TestUnplacedElementsSwipedPast(t *testing.T) {
	ctx := context.Background()
	_, s, dev, _ := settingsGateway(t)
	var n atomic.Int32
	dev.OnInput(func(in demo.Input) {
		if in.Kind != "swipe" {
			return
		}
		k := n.Add(1)
		els := []screen.Element{
			{Role: screen.RoleText, Label: fmt.Sprintf("Row %d", k), Path: "list", Source: screen.SourceTree,
				Bounds: screen.Rect{X: 40, Y: 1600, W: 1000, H: 100}},
			{Role: screen.RoleButton, Label: "More", Path: "list", Source: screen.SourceTree},
		}
		if k >= 3 {
			els = append(els, screen.Element{Role: screen.RoleText, Label: "Battery", Path: "list", Source: screen.SourceTree,
				Bounds: screen.Rect{X: 40, Y: 1800, W: 1000, H: 100}})
		}
		dev.SetOverlay(els)
	})
	res := s.Batch(ctx, BatchRequest{Steps: []Action{{Tool: "swipe", Direction: "up", Until: "Battery"}}})
	mustStatus(t, res, StatusSettled)
	st := res.Steps[0]
	if st.Matched == nil || !*st.Matched || n.Load() != 3 {
		t.Fatalf("%d swipes: %q", n.Load(), st.Message)
	}
	if unplacedNotes(res) != 1 || !strings.Contains(st.Message, unplacedNote) {
		t.Fatalf("batch %q, step %q", res.Message, st.Message)
	}
	// Not again with the next read.
	res = s.Observe(ctx, ObserveRequest{})
	if unplacedNotes(res) != 0 {
		t.Fatalf("observe: %q", res.Message)
	}
}

// An iPhone read without its accessibility service lists the rows scrolled
// out of view too, without a position. A swipe with until swipes to such a
// row, which the next step could not act on where it is, instead of taking
// it as on the screen.
func TestSwipeUntilRowOutOfView(t *testing.T) {
	ctx := context.Background()
	_, s, dev, _ := settingsGateway(t)
	row := func(label string, y int) screen.Element {
		e := screen.Element{Role: screen.RoleButton, Label: label, Path: "list", Source: screen.SourceTree}
		if y > 0 {
			e.Bounds = screen.Rect{X: 40, Y: y, W: 1000, H: 100}
		}
		return e
	}
	var n atomic.Int32
	dev.OnInput(func(in demo.Input) {
		if in.Kind != "swipe" {
			return
		}
		switch n.Add(1) {
		case 1:
			dev.SetOverlay([]screen.Element{row("Display", 1700), row("Battery", 0), row("Privacy", 0)})
		case 2:
			dev.SetOverlay([]screen.Element{row("Display", 1500), row("Battery", 1700), row("Privacy", 0)})
		}
	})
	dev.SetOverlay([]screen.Element{row("Display", 0), row("Battery", 0), row("Privacy", 0)})
	res := s.Batch(ctx, BatchRequest{Steps: []Action{
		{Tool: "swipe", Direction: "up", Until: "Battery"},
		{Tool: "tap", Find: "Battery"},
	}})
	mustStatus(t, res, StatusSettled)
	if st := res.Steps[0]; n.Load() != 2 || st.Matched == nil || !*st.Matched ||
		!strings.HasPrefix(st.Message, "Swiped up 2 times; “Battery” is on the screen now.") {
		t.Fatalf("%d swipes: %q", n.Load(), st.Message)
	}
	if len(res.Steps) != 2 || countInputs(dev, "tap") != 1 {
		t.Fatalf("%d steps, inputs %+v", len(res.Steps), dev.Inputs())
	}
}

// An icon has no position in such a read though it is in view: a swipe
// with until does not find it, and says that the read lists it. A read that
// places nothing cannot tell what is in view, and the text counts.
func TestSwipeUntilWithoutPosition(t *testing.T) {
	ctx := context.Background()
	_, s, dev, _ := settingsGateway(t)
	share := screen.Element{Role: screen.RoleButton, Label: "Share", Path: "bar", Source: screen.SourceTree}
	title := screen.Element{Role: screen.RoleText, Label: "Photo", Path: "bar", Source: screen.SourceTree,
		Bounds: screen.Rect{X: 40, Y: 300, W: 400, H: 80}}
	until := BatchRequest{Steps: []Action{{Tool: "swipe", Direction: "up", Until: "Share"}}}

	dev.SetOverlay([]screen.Element{title, share})
	st := s.Batch(ctx, until).Steps[0]
	if st.Matched == nil || *st.Matched || countInputs(dev, "swipe") == 0 ||
		!strings.Contains(st.Message, "“Share” has not appeared. The read lists it without a position") {
		t.Fatalf("an icon: %q", st.Message)
	}

	for _, c := range []struct {
		els  []screen.Element
		want bool
	}{
		{[]screen.Element{title, share}, false},
		{[]screen.Element{{Role: screen.RoleText, Label: "Photo", Source: screen.SourceTree}, share}, true},
		{[]screen.Element{title, share, {Role: screen.RoleText, Label: "Share", Source: screen.SourceOCR}}, true},
	} {
		if got, _ := untilShows(&screen.Screen{Elements: c.els}, "Share"); got != c.want {
			t.Errorf("%+v: %v", c.els, got)
		}
	}
}
