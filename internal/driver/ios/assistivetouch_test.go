package ios

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/policy"
	"github.com/DIYgod/pinky/internal/screen"
)

// XCUIElementType values in assistivetouchd's tree that the driver has no
// name for.
const (
	xcApplicationType = 2
	xcWindowType      = 4
)

// atSim is the screen of the iOS 27 Simulator's iPhone, in points, which
// the trees below come from (WebDriverAgent's reads of assistivetouchd).
var atSim = axpRect{0, 0, 390, 844}

// atEl is an element of assistivetouchd's tree (process 88), in points.
func atEl(id uint64, parent, typ int, label string, visible bool, f axpRect) raxElement {
	return raxElement{Object: &axpObject{PID: 88, ID: id}, Parent: parent, Type: typ, Label: label,
		Frame: f, HasFrame: true, IsElement: typ == xcButton, Visible: visible, Enabled: true}
}

// atApp is assistivetouchd's application element, of frame f.
func atApp(f axpRect) raxElement {
	app := atEl(1, -1, xcApplicationType, "", true, f)
	app.Object.IsApp = true
	return app
}

// atButtonTree is assistivetouchd's tree with its button at b: two windows
// of the screen's size (the second hidden), containers of the screen's
// size, shown or not, and the button in containers of its own size.
func atButtonTree(b axpRect) []raxElement {
	return []raxElement{
		atApp(atSim),
		atEl(2, 0, xcWindowType, "", true, atSim),
		atEl(3, 1, xcOther, "", true, atSim),
		atEl(4, 2, xcOther, "", false, atSim),
		atEl(5, 2, xcOther, "", true, b),
		atEl(6, 4, xcOther, "", true, b),
		atEl(7, 5, xcOther, "", false, b),
		atEl(8, 6, xcButton, "", true, b),
		atEl(9, 0, xcWindowType, "", false, atSim),
	}
}

// atMenuTree is assistivetouchd's tree with its menu open: the 296x296
// point panel, a hidden button of its size, the items (two of them
// dimmed), and a hidden button of one point.
func atMenuTree() []raxElement {
	p := axpRect{47, 480, 296, 296}
	dimmed := func(e raxElement) raxElement {
		e.Enabled = false
		return e
	}
	return []raxElement{
		atApp(atSim),
		atEl(2, 0, xcWindowType, "", true, atSim),
		atEl(3, 1, xcOther, "", true, atSim),
		atEl(4, 2, xcOther, "", true, p),
		atEl(5, 3, xcOther, "", false, p),
		atEl(6, 4, xcButton, "", false, p),
		dimmed(atEl(7, 3, xcButton, "bell.badge.fill", true, axpRect{180, 521, 32, 36})),
		atEl(8, 3, xcButton, "star.fill", true, axpRect{94, 580, 36, 34}),
		atEl(9, 3, xcButton, "", true, axpRect{81, 658, 61, 61}),
		dimmed(atEl(10, 3, xcButton, "switch.2", true, axpRect{263, 674, 31, 30})),
		atEl(11, 3, xcButton, "", true, axpRect{165, 695, 61, 61}),
		atEl(12, 3, xcButton, "", false, axpRect{278, 596, 1, 1}),
		atEl(13, 3, xcOther, "", true, p),
		atEl(14, 0, xcWindowType, "", false, atSim),
	}
}

var atNubbit = axpRect{321, 598, 60, 61}

func TestAssistiveTouchShows(t *testing.T) {
	hidden := atButtonTree(atNubbit)
	for i := range hidden {
		if hidden[i].Frame != atSim {
			hidden[i].Visible = false
		}
	}
	noButton := atButtonTree(atNubbit)
	noButton[7].Type = xcOther
	panelOnly := atMenuTree()
	for i := range panelOnly {
		if panelOnly[i].Type == xcButton {
			panelOnly[i].Type = xcOther
		}
	}
	tiny := append(atButtonTree(atNubbit), atEl(20, 1, xcButton, "", true, axpRect{10, 10, 4, 4}))
	// Two small buttons side by side in a container far larger than both.
	pair := []raxElement{
		atApp(atSim),
		atEl(2, 0, xcOther, "", true, axpRect{0, 500, 390, 300}),
		atEl(3, 1, xcButton, "", true, axpRect{300, 600, 40, 40}),
		atEl(4, 1, xcButton, "", true, axpRect{340, 600, 40, 40}),
	}
	// Items of a menu in a container more than four times their size.
	wide := []raxElement{
		atApp(atSim),
		atEl(2, 0, xcOther, "", true, axpRect{0, 300, 390, 544}),
		atEl(3, 1, xcButton, "", true, axpRect{81, 521, 61, 61}),
		atEl(4, 1, xcButton, "", true, axpRect{233, 695, 61, 61}),
	}
	for _, c := range []struct {
		name string
		els  []raxElement
		kind atKind
		r    axpRect
	}{
		{"the button", atButtonTree(atNubbit), atButton, atNubbit},
		{"the button and a speck", tiny, atButton, atNubbit},
		{"the menu", atMenuTree(), atMenu, axpRect{47, 480, 296, 296}},
		{"nothing shown", hidden, atNone, axpRect{}},
		{"the application alone", atButtonTree(atNubbit)[:1], atNone, axpRect{}},
		{"something small without a button", noButton, atButton, atNubbit},
		{"something large without a button", panelOnly, atUnknown, axpRect{47, 480, 296, 296}},
		{"two buttons in a large container", pair, atButton, axpRect{300, 600, 80, 40}},
		{"items in a far larger container", wide, atMenu, axpRect{81, 521, 213, 235}},
	} {
		if kind, r := assistiveTouchShows(c.els, 390, 844); kind != c.kind || r != c.r {
			t.Errorf("%s: %v %+v; want %v %+v", c.name, kind, r, c.kind, c.r)
		}
	}
}

func TestAtScale(t *testing.T) {
	portrait := screenInfo{Width: 1170, Height: 2532, Scale: 3}
	for _, c := range []struct {
		name  string
		app   raxElement
		si    screenInfo
		front float64
		scale float64
		ok    bool
	}{
		{"its frame", atApp(atSim), portrait, 2, 3, true},
		{"landscape", atApp(axpRect{0, 0, 844, 390}), screenInfo{Width: 2532, Height: 1170, Scale: 3}, 3, 3, true},
		{"no frame: the app in front's", raxElement{}, portrait, 3, 3, true},
		{"no frame, nor an app in front", raxElement{}, portrait, 0, 0, false},
		{"a quarter turn from the screen", atApp(axpRect{0, 0, 844, 390}), portrait, 3, 0, false},
		{"a second display", atApp(atSim), screenInfo{Width: 1170, Height: 2532, Scale: 3, DisplayID: 2}, 3, 0, false},
	} {
		if scale, ok := atScale(c.app, c.si, c.front); scale != c.scale || ok != c.ok {
			t.Errorf("%s: %v %v; want %v %v", c.name, scale, ok, c.scale, c.ok)
		}
	}
}

// TestAssistiveTouchOverCalculator is GitHub issue #258: on an iPhone SE
// (375x667 points, 750x1334 pixels), AssistiveTouch's button lay over the
// left half of Calculator's 7 (@108,692), and a tap by ref on the 7 opened
// AssistiveTouch's menu. The 7 keeps the part beside the button, a key
// wholly under the button is not listed, and the button is.
func TestAssistiveTouchOverCalculator(t *testing.T) {
	const w, h = 750, 1334
	si := screenInfo{Width: w, Height: h, Scale: 2}
	full := axpRect{0, 0, 375, 667}
	look := &atLook{pid: 88, complete: true, began: time.Now(), els: []raxElement{
		atApp(full),
		atEl(2, 0, xcWindowType, "", true, full),
		atEl(3, 1, xcOther, "", true, axpRect{0, 300, 60, 60}),
		atEl(4, 2, xcButton, "", true, axpRect{0, 300, 60, 60}),
	}}
	d := &Device{}
	a, evs, note := d.assistiveTouchShown(look, si, 2)
	button := screen.Rect{X: 0, Y: 600, W: 120, H: 120}
	if a.kind != atButton || a.r != button || !a.covers() || len(evs) != 0 || !strings.Contains(note, "button at 0,600 120x120") {
		t.Fatalf("shown %+v, events %+v, note %q; want the button at 0,600 120x120", a, evs, note)
	}
	key := func(id uint64, label string, f axpRect) raxElement {
		return raxElement{Object: &axpObject{PID: 5, ID: id}, Parent: 0, Type: xcButton, Label: label, Frame: f,
			HasFrame: true, IsElement: true, Visible: true, Enabled: true}
	}
	calc := []raxElement{
		{Object: &axpObject{PID: 5, ID: 100, IsApp: true}, Parent: -1, Label: "Calculator", Frame: full, HasFrame: true, Type: 1},
		key(1, "7", axpRect{16.5, 308.5, 75, 75}),
		key(2, "8", axpRect{100.5, 308.5, 75, 75}),
		key(3, "under", axpRect{5, 305, 20, 20}),
	}
	els, _, _ := raxScreenElements(calc, 2, w, h, "com.apple.calculator", a.r)
	at := map[string]screen.Rect{}
	for _, e := range els {
		at[e.Label] = e.Bounds
	}
	if r := at["7"]; r != (screen.Rect{X: 120, Y: 617, W: 63, H: 150}) {
		t.Errorf("7 at %+v; want the part right of the button, 120,617 63x150", r)
	}
	if r := at["8"]; r != (screen.Rect{X: 201, Y: 617, W: 150, H: 150}) {
		t.Errorf("8 at %+v; want all of it", r)
	}
	if r, ok := at["under"]; ok {
		t.Errorf("an element wholly under the button is listed at %+v", r)
	}
	// Lower down the button covers the 7's bottom left corner but not its
	// middle: the 7 is listed whole, as the keyboard leaves such elements,
	// and a tap on its middle is clear of the button.
	low := screen.Rect{X: 0, Y: 700, W: 120, H: 120}
	els, _, _ = raxScreenElements(calc, 2, w, h, "com.apple.calculator", low)
	clear(at)
	for _, e := range els {
		at[e.Label] = e.Bounds
	}
	if r := at["7"]; r != (screen.Rect{X: 33, Y: 617, W: 150, H: 150}) || low.Contains(r.Center()) {
		t.Errorf("with the button at %+v over its corner, the 7 at %+v; want all of it, 33,617 150x150", low, r)
	}
	e, ok := a.element()
	if !ok || e.Role != screen.RoleButton || e.Label != "AssistiveTouch" || e.Bounds != button || e.Source != screen.SourceTree || e.Path != assistiveTouchPath {
		t.Errorf("the button's element %+v, %v", e, ok)
	}

	// Frames not of the screen are left out.
	look.els[0].Frame = axpRect{0, 0, 667, 375}
	if a, evs, note := d.assistiveTouchShown(look, si, 2); a.covers() || len(evs) != 0 || !strings.Contains(note, "not the screen's") {
		t.Errorf("turned frames: %+v, %+v, %q", a, evs, note)
	}
}

// TestAssistiveTouchMenu: the open menu covers its panel, is listed without
// a place, keeps the text OCR read in the panel out, and says once each
// time it opens that it is open.
func TestAssistiveTouchMenu(t *testing.T) {
	const w, h = 1170, 2532
	si := screenInfo{Width: w, Height: h, Scale: 3}
	d := &Device{}
	look := func(els []raxElement, complete bool) *atLook {
		return &atLook{pid: 88, els: els, complete: complete, began: time.Now()}
	}
	menu, button := look(atMenuTree(), true), look(atButtonTree(atNubbit), true)
	cut := look(atMenuTree()[:3], false) // the walk ended before anything that shows

	a, evs, note := d.assistiveTouchShown(menu, si, 3)
	panel := screen.Rect{X: 141, Y: 1440, W: 888, H: 888}
	if a.kind != atMenu || a.r != panel || !a.covers() || len(evs) != 1 || evs[0].Kind != screen.EventDialog || evs[0].Text != atMenuText(panel) || !strings.Contains(note, "menu") {
		t.Fatalf("the menu: %+v, events %+v, note %q", a, evs, note)
	}
	if !strings.Contains(evs[0].Text, "over 141,1440 to 1029,2328.") {
		t.Errorf("the menu's event %q does not say where the panel lies", evs[0].Text)
	}
	// The event is no question about committing: an OK tapped while it
	// shows asks nothing, as it would under a dialog that asks to send.
	pol := policy.Default()
	for _, c := range []struct {
		event string
		asks  bool
	}{
		{evs[0].Text, false},
		{"Send this message?", true},
	} {
		ok := screen.Element{Ref: 2, Role: screen.RoleButton, Label: "OK", Bounds: screen.Rect{X: 600, Y: 2400, W: 300, H: 100}, Source: screen.SourceTree}
		s := &screen.Screen{Width: w, Height: h, App: screen.App{Name: "Calculator", ID: "com.apple.calculator"},
			Elements: []screen.Element{ok}, Events: []screen.Event{{Kind: screen.EventDialog, Text: c.event}}}
		v := pol.Evaluate(policy.Input{Op: policy.OpTap, Device: "iphone", App: s.App, Screen: s, Target: &ok})
		if v.Has(policy.Commit) != c.asks {
			t.Errorf("OK under the event %q: %+v", c.event, v)
		}
	}
	if e, ok := a.element(); !ok || e.Label != "AssistiveTouch menu" || e.Role != screen.RoleOther || !e.Bounds.Empty() {
		t.Errorf("the menu's element %+v, %v; want one without a place", e, ok)
	}
	lines := []ocrLine{
		{Text: "Restart", X: 0.4, Y: 0.6, W: 0.1, H: 0.02},   // in the panel
		{Text: "Battery", X: 0.05, Y: 0.05, W: 0.2, H: 0.02}, // above it
	}
	if got := a.outside(lines, w, h); len(got) != 1 || got[0].Text != "Battery" {
		t.Errorf("the lines outside the menu: %+v", got)
	}
	if len(lines) != 2 || lines[0].Text != "Restart" {
		t.Errorf("outside changed its lines: %+v", lines)
	}
	for _, step := range []struct {
		name   string
		look   *atLook
		events int
	}{
		{"still open", menu, 0},
		{"a walk cut short", cut, 0},
		{"still open after that", menu, 0},
		{"closed", button, 0},
		{"open again", menu, 1},
	} {
		if _, evs, _ := d.assistiveTouchShown(step.look, si, 3); len(evs) != step.events {
			t.Errorf("%s: events %+v; want %d", step.name, evs, step.events)
		}
	}
	if a, _, note := d.assistiveTouchShown(cut, si, 3); a.covers() || !strings.Contains(note, "before the walk ended") {
		t.Errorf("a walk cut short: %+v, %q", a, note)
	}
}

func TestAtShownElement(t *testing.T) {
	r := screen.Rect{X: 10, Y: 10, W: 100, H: 100}
	for _, a := range []atShown{{}, {kind: atNone, r: r}, {kind: atUnknown, r: r}, {kind: atButton}} {
		if _, ok := a.element(); ok || a.covers() {
			t.Errorf("%+v is listed or covers", a)
		}
		lines := []ocrLine{{Text: "x", X: 0.01, Y: 0.01, W: 0.05, H: 0.05}}
		if got := a.outside(lines, 1000, 1000); len(got) != 1 {
			t.Errorf("%+v drops lines: %+v", a, got)
		}
	}
}

func TestAssistiveTouchLook(t *testing.T) {
	d := &Device{}
	d.at.pid = 88
	done := make(chan struct{})
	close(done)
	set := func(pid int, began time.Time) *atLook {
		l := &atLook{pid: pid, els: atButtonTree(atNubbit), complete: true, began: began}
		d.at.mu.Lock()
		d.at.last = l
		d.at.mu.Unlock()
		return l
	}
	if l := set(88, time.Now()); d.assistiveTouchLook(done, time.Second) != l {
		t.Error("a recent look is not used")
	}
	if d.assistiveTouchLook(nil, time.Second) != nil {
		t.Error("a read without a look of its own uses one")
	}
	set(88, time.Now().Add(-atStale-time.Second))
	if d.assistiveTouchLook(done, time.Second) != nil {
		t.Error("an old look is used")
	}
	set(77, time.Now())
	if d.assistiveTouchLook(done, time.Second) != nil {
		t.Error("a look of an earlier process is used")
	}
	set(88, time.Now().Add(-time.Second))
	d.markInput()
	if d.assistiveTouchLook(done, time.Second) != nil {
		t.Error("a look begun before Pinky's last input is used")
	}
	// A look under way is waited for up to the wait; then the last one that
	// ended is used.
	l := set(88, time.Now())
	start := time.Now()
	if got := d.assistiveTouchLook(make(chan struct{}), 50*time.Millisecond); got != l || time.Since(start) < 50*time.Millisecond {
		t.Errorf("look %p after %v; want %p after the wait", got, time.Since(start), l)
	}
}

func TestOwnFailure(t *testing.T) {
	for _, c := range []struct {
		name  string
		alive bool
		took  time.Duration
		own   bool
	}{
		{"answered without an element", true, 0, true},
		{"left unanswered", false, raxRequestTimeout, true},
		{"refused by a session already broken", false, 10 * time.Millisecond, false},
	} {
		if got := ownFailure(c.alive, c.took); got != c.own {
			t.Errorf("%s: %v; want %v", c.name, got, c.own)
		}
	}
}

// fakeAT is a remoteAXService session for reading AssistiveTouch.
type fakeAT struct {
	mu      sync.Mutex
	app     *axpObject
	askErr  error
	walk    []raxElement
	walkErr error
	breaks  bool // a failed request ends the session
	broken  bool
	asks    []int
	walks   int
}

func (f *fakeAT) appObject(ctx context.Context, pid int) (*axpObject, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asks = append(f.asks, pid)
	if f.askErr != nil {
		f.broken = f.broken || f.breaks
		return nil, f.askErr
	}
	return f.app, nil
}

func (f *fakeAT) walkFrom(ctx context.Context, app *axpObject, lim walkLimits, stop *atomic.Bool) ([]raxElement, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.walks++
	if f.walkErr != nil {
		f.broken = f.broken || f.breaks
		return nil, false, f.walkErr
	}
	return f.walk, true, nil
}

func (f *fakeAT) alive() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.broken
}

// counts returns how many elements were asked for and how many walks made.
func (f *fakeAT) counts() (asks, walks int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.asks), f.walks
}

// atProcesses lists a phone's processes, with assistivetouchd as process
// pid unless that is 0.
type atProcesses struct {
	mu    sync.Mutex
	pid   int
	err   error
	lists int
}

func (p *atProcesses) list(context.Context) (map[uint64]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lists++
	if p.err != nil {
		return nil, p.err
	}
	m := map[uint64]string{1: "/sbin/launchd", 37: "/System/Library/CoreServices/SpringBoard.app/SpringBoard"}
	if p.pid != 0 {
		m[uint64(p.pid)] = "/System/Library/CoreServices/AssistiveTouch.app/assistivetouchd"
	}
	return m, nil
}

func (p *atProcesses) set(pid int, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pid, p.err = pid, err
}

func (p *atProcesses) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lists
}

func TestPrepareAssistiveTouch(t *testing.T) {
	ctx := context.Background()
	procs := &atProcesses{pid: 88}
	d := &Device{}
	d.at.list = procs.list
	f := &fakeAT{app: &axpObject{PID: 88, ID: 1, IsApp: true}, walk: atButtonTree(atNubbit)}

	// The first read lists the processes and asks for the element.
	note, redial := d.prepareAssistiveTouch(ctx, f)
	if asks, _ := f.counts(); redial || !strings.Contains(note, "process 88") || procs.count() != 1 || asks != 1 || d.at.app != f.app {
		t.Fatalf("first read: note %q, redial %v, lists %d, asks %d", note, redial, procs.count(), asks)
	}
	// The next lists and asks nothing.
	if note, redial := d.prepareAssistiveTouch(ctx, f); note != "" || redial {
		t.Fatalf("second read: note %q, redial %v", note, redial)
	}
	if asks, _ := f.counts(); procs.count() != 1 || asks != 1 {
		t.Fatalf("second read: lists %d, asks %d", procs.count(), asks)
	}
	// The elements are walked in the background.
	done := d.kickAssistiveTouch(f)
	if done == nil {
		t.Fatal("no look")
	}
	if l := d.assistiveTouchLook(done, time.Second); l == nil || len(l.els) != len(f.walk) || !l.complete {
		t.Fatalf("look %+v", l)
	}
	// After atRelist the processes are listed again, in the background, once
	// the read is done with the process list: not as the read begins, and
	// not while another list is read on the kept connection (procConn),
	// where a list asked for meanwhile would dial a connection of its own.
	d.at.mu.Lock()
	d.at.listedAt = time.Now().Add(-atRelist)
	d.at.mu.Unlock()
	d.prepareAssistiveTouch(ctx, f)
	if atListing(d) || procs.count() != 1 {
		t.Fatalf("lists %d as a read began past atRelist, one under way %v; want none", procs.count(), atListing(d))
	}
	busy := func(b bool) {
		d.procs.mu.Lock()
		d.procs.busy = b
		d.procs.mu.Unlock()
	}
	busy(true)
	d.relistAssistiveTouch()
	if atListing(d) || procs.count() != 1 {
		t.Fatalf("lists %d while another list was read, one under way %v; want none", procs.count(), atListing(d))
	}
	busy(false)
	d.relistAssistiveTouch()
	atListed(t, d)
	if procs.count() != 2 {
		t.Fatalf("lists %d after atRelist; want 2", procs.count())
	}
	d.relistAssistiveTouch()
	if atListing(d) || procs.count() != 2 {
		t.Fatalf("lists %d right after a list, one under way %v; want 2 done", procs.count(), atListing(d))
	}
	// While a list is under way, another read asks for none.
	d.at.mu.Lock()
	d.at.listedAt = time.Now().Add(-atRelist)
	d.at.mu.Unlock()
	started, hold := make(chan struct{}, 2), make(chan struct{})
	d.at.list = func(c context.Context) (map[uint64]string, error) {
		started <- struct{}{}
		<-hold
		return procs.list(c)
	}
	d.relistAssistiveTouch()
	receive(t, started, "the list")
	d.relistAssistiveTouch()
	waits(t, started, "a list asked for while another was under way")
	close(hold)
	atListed(t, d)
	d.at.list = procs.list
	if procs.count() != 3 {
		t.Fatalf("lists %d after a list under way; want 3", procs.count())
	}

	// A list that fails changes nothing. Once assistivetouchd is gone, its
	// element and looks are forgotten.
	procs.set(88, errors.New("no answer"))
	d.listAssistiveTouch(ctx)
	if d.at.pid != 88 || d.at.app == nil || d.at.last == nil {
		t.Fatalf("a failed list changed the process: pid %d, app %v, look %v", d.at.pid, d.at.app, d.at.last)
	}
	procs.set(0, nil)
	d.listAssistiveTouch(ctx)
	if d.at.pid != 0 || d.at.app != nil || d.at.last != nil || d.kickAssistiveTouch(f) != nil {
		t.Fatalf("assistivetouchd gone: pid %d, app %v, look %v", d.at.pid, d.at.app, d.at.last)
	}
	if note, redial := d.prepareAssistiveTouch(ctx, f); note != "" || redial {
		t.Fatalf("without assistivetouchd: note %q, redial %v", note, redial)
	}
}

// atListing reports whether a list of the processes is under way.
func atListing(d *Device) bool {
	d.at.mu.Lock()
	defer d.at.mu.Unlock()
	return d.at.listing
}

// atListed waits for the list under way to end.
func atListed(t *testing.T, d *Device) {
	t.Helper()
	for until := time.Now().Add(2 * time.Second); atListing(d); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("the list is still under way")
		}
	}
}

// The first read waits for the process list up to atFirstList, and its
// lookups count the wait with the read's other lists. A list that takes
// longer is not cut, since that would close the kept connection to the app
// service: it runs apart from the read, and serves the next read once it
// comes.
func TestFirstAssistiveTouchList(t *testing.T) {
	defer func(w time.Duration) { atFirstList = w }(atFirstList)
	atFirstList = 50 * time.Millisecond
	f := &fakeAT{app: &axpObject{PID: 88, ID: 1, IsApp: true}}

	d := &Device{}
	d.at.list = (&atProcesses{pid: 88}).list
	ctx, lookups := withLookups(context.Background())
	if note, _ := d.prepareAssistiveTouch(ctx, f); !strings.Contains(note, "process 88") {
		t.Fatalf("a list in time: note %q", note)
	}
	if s := lookups.String(); !strings.Contains(s, "process list") || strings.Contains(s, "failed") {
		t.Fatalf("a list in time: lookups %q", s)
	}

	// A list that takes longer than atFirstList. Once it may go on, it says
	// whether its context ended with the read, or carries the read's
	// lookups, which would count it twice.
	release := make(chan struct{})
	listed := make(chan error, 1)
	d = &Device{}
	d.at.list = func(c context.Context) (map[uint64]string, error) {
		select {
		case <-release:
		case <-c.Done():
		}
		switch {
		case c.Err() != nil:
			listed <- c.Err()
		case lookupsOf(c) != nil:
			listed <- errors.New("counted with the read's lists")
		default:
			listed <- nil
		}
		return (&atProcesses{pid: 88}).list(c)
	}
	rctx, cancel := context.WithCancel(context.Background())
	ctx, lookups = withLookups(rctx)
	start := time.Now()
	note, redial := d.prepareAssistiveTouch(ctx, f)
	if took := time.Since(start); took > time.Second || redial || !strings.Contains(note, "no process list") {
		t.Fatalf("a list late: took %v, note %q, redial %v", took, note, redial)
	}
	if s := lookups.String(); !strings.Contains(s, "process list") || !strings.Contains(s, "failed") {
		t.Fatalf("a list late: lookups %q", s)
	}
	cancel() // the read ends
	// A read while the list is under way waits for nothing and asks for
	// nothing.
	if note, redial := d.prepareAssistiveTouch(context.Background(), f); note != "" || redial {
		t.Fatalf("while the list is under way: note %q, redial %v", note, redial)
	}
	close(release)
	if err := receive(t, listed, "the list"); err != nil {
		t.Fatalf("the list ran on the read's context: %v", err)
	}
	atListed(t, d)
	if note, _ := d.prepareAssistiveTouch(context.Background(), f); !strings.Contains(note, "process 88") {
		t.Fatalf("the read after the list came: note %q", note)
	}
	if asks, _ := f.counts(); asks != 2 {
		t.Fatalf("asks %d; want one for each device's process", asks)
	}
}

func TestPrepareAssistiveTouchFails(t *testing.T) {
	ctx := context.Background()

	// A phone that answers without an element is asked atGiveUp times, and
	// then left alone for atRecheck.
	procs := &atProcesses{pid: 88}
	d := &Device{}
	d.at.list = procs.list
	f := &fakeAT{askErr: errors.New("no element")}
	for i := range atGiveUp + 1 {
		note, redial := d.prepareAssistiveTouch(ctx, f)
		if want := i < atGiveUp; redial || strings.Contains(note, "no element") != want || strings.Contains(note, "left alone") == want {
			t.Fatalf("read %d: note %q, redial %v", i, note, redial)
		}
	}
	if asks, _ := f.counts(); asks != atGiveUp || d.kickAssistiveTouch(f) != nil {
		t.Fatalf("asks %d; want %d, and then no look", asks, atGiveUp)
	}
	// Past atRecheck it is asked again, once, and left alone again when
	// that fails too; an answer ends the count.
	recheck := func() {
		d.at.mu.Lock()
		d.at.failedAt = time.Now().Add(-atRecheck)
		d.at.mu.Unlock()
	}
	recheck()
	for i, want := range []string{"no element", "left alone"} {
		if note, _ := d.prepareAssistiveTouch(ctx, f); !strings.Contains(note, want) {
			t.Fatalf("read %d past atRecheck: note %q; want %q", i, note, want)
		}
	}
	recheck()
	f.mu.Lock()
	f.askErr, f.app = nil, &axpObject{PID: 88, ID: 1, IsApp: true}
	f.mu.Unlock()
	if note, _ := d.prepareAssistiveTouch(ctx, f); !strings.Contains(note, "process 88") || d.at.fails[88] != 0 {
		t.Fatalf("an answer past atRecheck: note %q, failures %d", note, d.at.fails[88])
	}
	// A new assistivetouchd is asked at once, whatever the last one did.
	d.at.mu.Lock()
	d.at.fails, d.at.failedAt = map[int]int{88: atGiveUp}, time.Now()
	d.at.mu.Unlock()
	procs.set(99, nil)
	d.listAssistiveTouch(ctx)
	f.mu.Lock()
	f.app = &axpObject{PID: 99, ID: 1, IsApp: true}
	f.mu.Unlock()
	if note, _ := d.prepareAssistiveTouch(ctx, f); !strings.Contains(note, "process 99") || d.at.app == nil {
		t.Fatalf("the new assistivetouchd: note %q, app %v", note, d.at.app)
	}

	// A session already broken refuses at once: the session is dialed
	// again, and the refusal does not count against the process.
	d = &Device{}
	d.at.list = (&atProcesses{pid: 88}).list
	f = &fakeAT{askErr: errRAXTimeout, breaks: true}
	note, redial := d.prepareAssistiveTouch(ctx, f)
	if !redial || !strings.Contains(note, "dialed again") || d.at.fails[88] != 0 {
		t.Fatalf("a broken session: note %q, redial %v, fails %d", note, redial, d.at.fails[88])
	}
	if note, redial := d.prepareAssistiveTouch(ctx, f); note != "" || redial {
		t.Fatalf("on the broken session: note %q, redial %v; want nothing asked", note, redial)
	}
	f.mu.Lock()
	f.broken, f.askErr, f.app = false, nil, &axpObject{PID: 88, ID: 1, IsApp: true}
	f.mu.Unlock()
	if note, redial := d.prepareAssistiveTouch(ctx, f); redial || !strings.Contains(note, "process 88") {
		t.Fatalf("on a new session: note %q, redial %v", note, redial)
	}

	// A walk that fails keeps the element; atGiveUp failures of its own in a
	// row stop the looks for atRecheck, and one that does not fail starts
	// the count again.
	d = &Device{}
	d.at.list = (&atProcesses{pid: 88}).list
	f = &fakeAT{app: &axpObject{PID: 88, ID: 1, IsApp: true}, walk: atButtonTree(atNubbit)}
	d.prepareAssistiveTouch(ctx, f)
	walk := func(err error) bool {
		f.mu.Lock()
		f.walkErr = err
		f.mu.Unlock()
		done := d.kickAssistiveTouch(f)
		if done != nil {
			<-done
		}
		return done != nil
	}
	fail := errors.New("no answer")
	for i, err := range []error{fail, nil, fail} {
		if !walk(err) || d.at.app == nil {
			t.Fatalf("walk %d (%v): no look, or the element dropped (%v)", i, err, d.at.app)
		}
	}
	if !walk(fail) || d.at.app == nil {
		t.Fatalf("a second failure in a row: no look, or the element dropped (%v)", d.at.app)
	}
	if walk(nil) {
		t.Fatalf("a look after %d failures in a row", atGiveUp)
	}
	if note, _ := d.prepareAssistiveTouch(ctx, f); !strings.Contains(note, "left alone") {
		t.Fatalf("while the looks stop: note %q", note)
	}
	recheck() // on this d: the closure reads the variable
	if !walk(nil) || d.at.fails[88] != 0 {
		t.Fatalf("past atRecheck: no look, or the failures kept (%d)", d.at.fails[88])
	}
	if !walk(fail) {
		t.Fatal("one failure after a look that did not fail stopped the looks")
	}
	if _, walks := f.counts(); walks != 6 {
		t.Fatalf("walks %d; want 6", walks)
	}
}
