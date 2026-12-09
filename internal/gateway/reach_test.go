package gateway

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DIYgod/pinky/internal/demo"
	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/screen"
)

// keyboardDev is a demo phone that shows the same screen on every read:
// one with the keyboard up.
type keyboardDev struct {
	*demo.Device
	screen func() *screen.Screen
}

func (d *keyboardDev) Observe(ctx context.Context, opt driver.ObserveOptions) (*screen.Screen, error) {
	return d.screen(), nil
}

func keyboardGateway(t *testing.T, show func() *screen.Screen) (*Session, *Result, *demo.Device) {
	t.Helper()
	base := demo.NewDevice("pixel", "Pixel 9", driver.Android)
	g := newDevGateway(t, base, &keyboardDev{Device: base, screen: show})
	s, res := connect(t, g, "Search settings")
	return s, res, base
}

// refOf finds the first element with the given role in a result's screen.
func refOf(t *testing.T, res *Result, role string) int {
	t.Helper()
	for _, e := range res.Screen.Elements {
		if e.Role == role && e.Ref != 0 {
			return e.Ref
		}
	}
	t.Fatalf("no %s on screen:\n%s", role, res.Screen.Render())
	return 0
}

// lastInput returns the last input of kind the phone got.
func lastInput(t *testing.T, d *demo.Device, kind string) demo.Input {
	t.Helper()
	ins := d.Inputs()
	for i := len(ins) - 1; i >= 0; i-- {
		if ins[i].Kind == kind {
			return ins[i]
		}
	}
	t.Fatalf("no %s among %+v", kind, ins)
	return demo.Input{}
}

func noInput(t *testing.T, d *demo.Device, kind string) {
	t.Helper()
	for _, in := range d.Inputs() {
		if in.Kind == kind {
			t.Fatalf("the %s ran: %+v", kind, in)
		}
	}
}

// The recorded search page of Settings with the keyboard up (GitHub issue
// #71): the results list spans the screen below the search field, its
// middle lies just above the keyboard, and a swipe up across it started on
// the keyboard and typed a character. The swipe now keeps to the part of
// the list above the keyboard, and so does one across the whole screen.
func TestSwipeKeepsClearOfTheKeyboard(t *testing.T) {
	ctx := context.Background()
	rec := recordedScreen(t, "search-keyboard")
	kb := rec.KeyboardFrame
	if !rec.Keyboard || kb != (screen.Rect{X: 0, Y: 1517, W: 1080, H: 883}) {
		t.Fatalf("keyboard %v at %+v", rec.Keyboard, kb)
	}
	if len(rec.Covered) != 1 || rec.Covered[0] != (screen.Rect{W: 1080, H: 128}) {
		t.Fatalf("covered %+v, want the status bar", rec.Covered)
	}
	s, res, d := keyboardGateway(t, func() *screen.Screen { return recordedScreen(t, "search-keyboard") })
	list := refOf(t, res, screen.RoleList)
	bounds := func() screen.Rect {
		e, _ := res.Screen.Find(list)
		return e.Bounds
	}()
	if !bounds.Contains(screen.Point{X: 540, Y: 2000}) {
		t.Fatalf("the list %+v does not reach under the keyboard: the recording no longer shows the bug", bounds)
	}
	for _, dir := range []string{"up", "down", "left", "right"} {
		for _, r := range []int{list, 0} {
			mustStatus(t, s.Act(ctx, Call{}, Action{Tool: "swipe", Ref: r, Direction: dir}), StatusSettled)
			in := lastInput(t, d, "swipe")
			for _, p := range []screen.Point{in.P, in.To} {
				if kb.Contains(p) || p.Y < 128 {
					t.Errorf("swipe %s on [%d] from %v to %v touches the keyboard or the status bar", dir, r, in.P, in.To)
				}
				if r != 0 && !bounds.Contains(p) {
					t.Errorf("swipe %s on [%d] from %v to %v leaves the list %+v", dir, r, in.P, in.To, bounds)
				}
			}
		}
	}
}

// keyboardOver is a screen of 1080x2400 with the keyboard over its lower
// part from y 1500, and the elements given.
func keyboardOver(els ...screen.Element) func() *screen.Screen {
	return func() *screen.Screen {
		s := &screen.Screen{
			Width: 1080, Height: 2400, App: screen.App{Name: "Search", ID: "com.example.search"}, Orientation: "portrait",
			Keyboard: true, KeyboardFrame: screen.Rect{Y: 1500, W: 1080, H: 900},
		}
		s.Elements = append(s.Elements, screen.Element{Role: screen.RoleInput, Label: "Search", Bounds: screen.Rect{X: 40, Y: 150, W: 1000, H: 120},
			States: []string{screen.StateEditable, screen.StateFocused}, Source: screen.SourceTree, Path: "app"})
		for _, e := range els {
			e.Source, e.Path = screen.SourceTree, "app"
			s.Elements = append(s.Elements, e)
		}
		return s
	}
}

// When too little of the element shows above the keyboard to swipe in, the
// swipe is refused with what to do, rather than run on the keyboard.
func TestSwipeRefusedUnderTheKeyboard(t *testing.T) {
	ctx := context.Background()
	s, res, d := keyboardGateway(t, keyboardOver(
		screen.Element{Role: screen.RoleList, Label: "Results", Bounds: screen.Rect{Y: 1350, W: 1080, H: 1050}, States: []string{screen.StateScrollable}},
		screen.Element{Role: screen.RoleList, Label: "Suggestions", Bounds: screen.Rect{Y: 1350, W: 1080, H: 150}, States: []string{screen.StateScrollable}},
	))
	results := ref(t, res, "Results")
	res = s.Act(ctx, Call{}, Action{Tool: "swipe", Ref: results, Direction: "up"})
	if res.Error != ErrInvalidArgument || !strings.Contains(res.Message, "keyboard") || !strings.Contains(res.Message, "phone_key back") {
		t.Fatalf("got %q %q", res.Error, res.Message)
	}
	// Sideways there is room: the part above the keyboard is wide enough.
	mustStatus(t, s.Act(ctx, Call{}, Action{Tool: "swipe", Ref: results, Direction: "left"}), StatusSettled)
	in := lastInput(t, d, "swipe")
	if in.P.Y >= 1500 || in.P.Y < 1350 {
		t.Fatalf("sideways swipe at y %d, want between the list's top and the keyboard", in.P.Y)
	}
	// An explicit from and to is the agent's to choose.
	from, to := screen.Point{X: 540, Y: 2000}, screen.Point{X: 540, Y: 1000}
	mustStatus(t, s.Act(ctx, Call{}, Action{Tool: "swipe", From: &from, To: &to}), StatusSettled)
}

// A tap, a drag or a pinch by ref on an element whose middle lies under the
// keyboard lands on its part above it, and is refused when none of it
// shows.
func TestTouchByRefKeepsClearOfTheKeyboard(t *testing.T) {
	ctx := context.Background()
	s, res, d := keyboardGateway(t, keyboardOver(
		screen.Element{Role: screen.RoleButton, Label: "Display", Bounds: screen.Rect{X: 40, Y: 1300, W: 1000, H: 400}},
		screen.Element{Role: screen.RoleButton, Label: "Hidden", Bounds: screen.Rect{X: 40, Y: 1800, W: 1000, H: 150}},
		screen.Element{Role: screen.RoleImage, Label: "Map", Bounds: screen.Rect{X: 0, Y: 300, W: 1080, H: 2100}},
	))
	kb := screen.Rect{Y: 1500, W: 1080, H: 900}
	display, hidden, mp := ref(t, res, "Display"), ref(t, res, "Hidden"), ref(t, res, "Map")

	mustStatus(t, tap(s, display), StatusSettled)
	if p := lastInput(t, d, "tap").P; kb.Contains(p) || p.Y < 1300 {
		t.Fatalf("tap at %v, want on Display above the keyboard", p)
	}
	mustStatus(t, s.Act(ctx, Call{}, Action{Tool: "drag", Ref: display, To: &screen.Point{X: 540, Y: 600}}), StatusSettled)
	if p := lastInput(t, d, "drag").P; kb.Contains(p) || p.Y < 1300 {
		t.Fatalf("drag from %v, want from Display above the keyboard", p)
	}
	mustStatus(t, s.Act(ctx, Call{}, Action{Tool: "pinch", Ref: mp, Scale: 0.5}), StatusSettled)
	in := lastInput(t, d, "pinch")
	for _, p := range []screen.Point{in.P, in.To} {
		if kb.Contains(p) {
			t.Fatalf("pinch fingers at %v and %v, one on the keyboard", in.P, in.To)
		}
	}
	mustStatus(t, s.Act(ctx, Call{}, Action{Tool: "pinch", Scale: 2}), StatusSettled)
	in = lastInput(t, d, "pinch")
	for _, p := range []screen.Point{in.P, in.To} {
		if kb.Contains(p) {
			t.Fatalf("pinch on the screen with fingers at %v and %v, one on the keyboard", in.P, in.To)
		}
	}

	n := len(d.Inputs())
	for _, a := range []Action{
		{Tool: "tap", Ref: hidden},
		{Tool: "drag", Ref: hidden, To: &screen.Point{X: 540, Y: 600}},
		{Tool: "pinch", Ref: hidden, Scale: 2},
		{Tool: "swipe", Ref: hidden, Direction: "up"},
	} {
		res := s.Act(ctx, Call{}, a)
		if res.Error != ErrInvalidArgument || !strings.Contains(res.Message, "under the keyboard") {
			t.Errorf("%s on an element under the keyboard: %q %q", a.Tool, res.Error, res.Message)
		}
	}
	if got := d.Inputs(); len(got) != n {
		t.Fatalf("inputs ran: %+v", got[n:])
	}
}

// What lies on a cover belongs to it: a keyboard's full-screen panel and
// the elements on a system bar take touches as before, and a screen
// without a keyboard frame swipes as it always did.
func TestCoversThatDoNotCount(t *testing.T) {
	sheet := &screen.Screen{Width: 1080, Height: 2400, Keyboard: true, KeyboardFrame: screen.Rect{Y: 128, W: 1080, H: 2272}}
	if got, res := swipeArea(sheet, nil, "up"); res != nil || got != (screen.Rect{W: 1080, H: 2400}) {
		t.Fatalf("on a keyboard sheet: %+v, %+v", got, res)
	}
	bar := &screen.Screen{Width: 1080, Height: 2400, Covered: []screen.Rect{{W: 1080, H: 128}}}
	clock := screen.Element{Ref: 3, Role: screen.RoleButton, Label: "Clock", Bounds: screen.Rect{X: 20, Y: 20, W: 100, H: 80}}
	if got, res := touchable(bar, &clock); res != nil || got.Bounds != clock.Bounds {
		t.Fatalf("a status bar's own button: %+v, %+v", got.Bounds, res)
	}
	hidden := &screen.Screen{Width: 1080, Height: 2400, KeyboardFrame: screen.Rect{Y: 1500, W: 1080, H: 900}}
	if got, res := swipeArea(hidden, nil, "up"); res != nil || got != (screen.Rect{W: 1080, H: 2400}) {
		t.Fatalf("with the keyboard hidden: %+v, %+v", got, res)
	}
	unknown := &screen.Screen{Width: 1080, Height: 2400, Keyboard: true}
	if got, res := swipeArea(unknown, nil, "up"); res != nil || got != (screen.Rect{W: 1080, H: 2400}) {
		t.Fatalf("with the keyboard's frame unknown: %+v, %+v", got, res)
	}
}

// A pinch that fails because its element is too narrow or at the screen's
// edge says so, even while the keyboard shows: hiding it would not help.
// A keyboard whose own keys are listed has no frame, and they take taps.
func TestPinchAtTheEdgeIsNotTheKeyboards(t *testing.T) {
	ctx := context.Background()
	s, res, d := keyboardGateway(t, keyboardOver(
		screen.Element{Role: screen.RoleImage, Label: "Edge", Bounds: screen.Rect{X: 0, Y: 1400, W: 60, H: 400}},
		screen.Element{Role: screen.RoleImage, Label: "Corner", Bounds: screen.Rect{X: 0, Y: 300, W: 60, H: 60}},
	))
	for _, name := range []string{"Edge", "Corner"} {
		res := s.Act(ctx, Call{}, Action{Tool: "pinch", Ref: ref(t, res, name), Scale: 2})
		if res.Error != ErrInvalidArgument || strings.Contains(res.Message, "keyboard") || !strings.Contains(res.Message, "edges") {
			t.Errorf("pinch on %s: %q %q", name, res.Error, res.Message)
		}
	}
	noInput(t, d, "pinch")

	panel := func() *screen.Screen {
		s := keyboardOver(screen.Element{Role: screen.RoleButton, Label: "Next", Bounds: screen.Rect{X: 600, Y: 2200, W: 400, H: 100}, Path: "input_method:"})()
		s.KeyboardFrame = screen.Rect{}
		return s
	}
	s, res, d = keyboardGateway(t, panel)
	mustStatus(t, tap(s, ref(t, res, "Next")), StatusSettled)
	if p := lastInput(t, d, "tap").P; p != (screen.Point{X: 800, Y: 2250}) {
		t.Fatalf("tap on the keyboard's own key at %v", p)
	}
}

// AssistiveTouch on an iPhone SE's 750x1334 screen as the iOS driver
// reports it (GitHub issue #258): its button listed with its bounds,
// which also lie in Covered, or its open menu listed without bounds while
// its panel lies in Covered.
var (
	atButtonAt = screen.Rect{X: 0, Y: 640, W: 90, H: 92}
	atPanelAt  = screen.Rect{X: 94, Y: 400, W: 592, H: 592}
)

// atScreen is Calculator with the elements given and AssistiveTouch's
// button, or its menu when menu is set.
func atScreen(menu bool, els ...screen.Element) *screen.Screen {
	s := &screen.Screen{Width: 750, Height: 1334, App: screen.App{Name: "Calculator", ID: "com.apple.calculator"}, Orientation: "portrait"}
	for _, e := range els {
		e.Source, e.Path = screen.SourceTree, "app"
		s.Elements = append(s.Elements, e)
	}
	at := screen.Element{Role: screen.RoleButton, Label: "AssistiveTouch", Bounds: atButtonAt, Source: screen.SourceTree, Path: assistiveTouchPath}
	s.Covered = []screen.Rect{atButtonAt}
	if menu {
		at = screen.Element{Role: screen.RoleOther, Label: "AssistiveTouch menu", Source: screen.SourceTree, Path: assistiveTouchPath}
		s.Covered = []screen.Rect{atPanelAt}
	}
	s.Elements = append(s.Elements, at)
	return s
}

// What AssistiveTouch shows cuts what lies partly under it and refuses,
// by its own name, what lies wholly under it. Unlike a system bar, its
// button holds nothing but itself, as the iOS driver does not cut an
// alert's buttons, and its menu holds nothing at all.
func TestAssistiveTouchCovers(t *testing.T) {
	seven := screen.Element{Ref: 7, Role: screen.RoleButton, Label: "7", Bounds: screen.Rect{X: 16, Y: 620, W: 170, H: 150}}
	ok := screen.Element{Ref: 8, Role: screen.RoleButton, Label: "OK", Bounds: screen.Rect{X: 10, Y: 660, W: 60, H: 40}}
	s := atScreen(false, seven, ok)
	button := s.Elements[len(s.Elements)-1]
	button.Ref = 9
	if got, res := touchable(s, &seven); res != nil || got.Bounds != (screen.Rect{X: 90, Y: 620, W: 96, H: 150}) {
		t.Errorf("the 7, partly under the button: %+v, %+v", got.Bounds, res)
	}
	if got, res := touchable(s, &button); res != nil || got.Bounds != atButtonAt {
		t.Errorf("the button itself: %+v, %+v", got.Bounds, res)
	}
	if _, res := touchable(s, &ok); res == nil || res.Error != ErrInvalidArgument ||
		res.Message != "[8] lies under the AssistiveTouch button, which would take the touch. Nothing was done. Act on another element, or at x,y that show, or call phone_handoff for the person to drag the button aside." {
		t.Errorf("OK, wholly under the button: %+v", res)
	}

	five := screen.Element{Ref: 5, Role: screen.RoleButton, Label: "5", Bounds: screen.Rect{X: 200, Y: 500, W: 100, H: 100}}
	plus := screen.Element{Ref: 6, Role: screen.RoleButton, Label: "+", Bounds: screen.Rect{X: 600, Y: 950, W: 150, H: 150}}
	s = atScreen(true, five, plus)
	if got, res := touchable(s, &plus); res != nil || got.Bounds != (screen.Rect{X: 600, Y: 992, W: 150, H: 108}) {
		t.Errorf("+, partly under the menu: %+v, %+v", got.Bounds, res)
	}
	const closeIt = "Close the menu first: tap by x and y on a blank part of the screen outside it, which covers 94,400 to 686,992 (the tap may also reach what lies there). Then try again."
	if _, res := touchable(s, &five); res == nil || res.Error != ErrInvalidArgument ||
		res.Message != "[5] lies under the AssistiveTouch menu, which would take the touch. Nothing was done. "+closeIt {
		t.Errorf("5, wholly under the menu: %+v", res)
	}
	if _, res := swipeArea(s, &five, "up"); res == nil || res.Message != "[5] lies under the AssistiveTouch menu, which would take the swipe. Nothing was done. "+closeIt {
		t.Errorf("a swipe on 5: %+v", res)
	}
	// Not even an element of the panel's own size is the menu's.
	panel := screen.Element{Ref: 4, Role: screen.RoleOther, Label: "Keys", Bounds: atPanelAt}
	if _, res := touchable(s, &panel); res == nil || !strings.Contains(res.Message, "under the AssistiveTouch menu") {
		t.Errorf("an element of the panel's size: %+v", res)
	}
}

// Covers are named by what they are, and a refusal names the one the
// agent can do something about.
func TestCoverNames(t *testing.T) {
	s := atScreen(false)
	s.Covered = append(s.Covered, screen.Rect{W: 750, H: 40})
	s.Keyboard, s.KeyboardFrame = true, screen.Rect{Y: 900, W: 750, H: 434}
	var names []string
	for _, c := range covers(s) {
		names = append(names, c.name())
	}
	if got := strings.Join(names, ", "); got != "the keyboard, the AssistiveTouch button, a system bar" {
		t.Errorf("covers with the button: %s", got)
	}
	if cs := covers(atScreen(true)); len(cs) != 1 || cs[0].name() != "the AssistiveTouch menu" || cs[0].r != atPanelAt {
		t.Errorf("covers with the menu: %+v", cs)
	}
	// Without AssistiveTouch's elements, as on Android, every cover is a
	// bar, whatever its size.
	android := &screen.Screen{Width: 1080, Height: 2400, Covered: []screen.Rect{{W: 1080, H: 128}, atButtonAt}}
	for _, c := range covers(android) {
		if c.name() != "a system bar" {
			t.Errorf("Android's cover %+v is %s", c.r, c.name())
		}
	}

	bar, kb := cover{r: screen.Rect{W: 750, H: 40}}, cover{r: screen.Rect{Y: 900, W: 750, H: 434}, kind: coverKeyboard}
	btn, menu := cover{r: atButtonAt, kind: coverATButton}, cover{r: atPanelAt, kind: coverATMenu}
	for _, c := range []struct {
		cut  []cover
		want string
	}{
		{[]cover{bar}, "a system bar"},
		{[]cover{bar, btn}, "the AssistiveTouch button"},
		{[]cover{btn, bar}, "the AssistiveTouch button"},
		{[]cover{bar, menu, btn}, "the AssistiveTouch menu"},
		{[]cover{menu, kb, bar}, "the keyboard"},
	} {
		if got := blocker(c.cut).name(); got != c.want {
			t.Errorf("blocker of %+v: %s; want %s", c.cut, got, c.want)
		}
	}
	if !strings.HasPrefix(kb.hint(), "Hide the keyboard first") || bar.hint() != "Act on another element, or at x,y that show" {
		t.Errorf("hints: %q, %q", kb.hint(), bar.hint())
	}
}

// atMenuOn finds the menu's panel, and a refusal without it still says
// how to close the menu.
func TestAtMenuOn(t *testing.T) {
	if r, ok := atMenuOn(atScreen(true)); !ok || r != atPanelAt {
		t.Errorf("with the menu: %+v, %v", r, ok)
	}
	if r, ok := atMenuOn(atScreen(false)); ok || !r.Empty() {
		t.Errorf("with the button: %+v, %v", r, ok)
	}
	s := atScreen(true)
	s.Covered = nil
	if r, ok := atMenuOn(s); !ok || !r.Empty() {
		t.Errorf("with the menu and no cover: %+v, %v", r, ok)
	}
	if got := atMenuClose(screen.Rect{}); got != "tap by x and y on a blank part of the screen outside it (the tap may also reach what lies there)" {
		t.Errorf("without the panel: %q", got)
	}
}

// The iOS driver gives AssistiveTouch's elements the Path the gateway
// knows them by.
func TestAssistiveTouchPathIsTheIOSDrivers(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "driver", "ios", "assistivetouch.go"))
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("const assistiveTouchPath = %q", assistiveTouchPath); !strings.Contains(string(src), want) {
		t.Errorf("internal/driver/ios/assistivetouch.go lacks %s", want)
	}
}

// atGateway connects to an iPhone that shows the same screen on every
// read, and counts the reads.
func atGateway(t *testing.T, show func() *screen.Screen) (*Session, *Result, *demo.Device, *atomic.Int32) {
	t.Helper()
	base := demo.NewDevice("iphone", "iPhone SE", driver.IOS)
	reads := new(atomic.Int32)
	g := newDevGateway(t, base, &keyboardDev{Device: base, screen: func() *screen.Screen {
		reads.Add(1)
		return show()
	}})
	s, res := connect(t, g, "Do a sum")
	return s, res, base, reads
}

// Through the gateway: a tap by ref on the 7 lands on its part beside
// AssistiveTouch's button, as in the report, and one on the button
// reaches it. With the menu open no touch begins on it, by ref or by x and
// y, and the refusals say how to close it and where it lies, without
// another read for a place the menu's element never has.
func TestTouchesKeepOutOfAssistiveTouch(t *testing.T) {
	ctx := context.Background()
	seven := screen.Element{Role: screen.RoleButton, Label: "7", Bounds: screen.Rect{X: 16, Y: 620, W: 170, H: 150}}
	s, res, d, _ := atGateway(t, func() *screen.Screen { return atScreen(false, seven) })
	mustStatus(t, tap(s, ref(t, res, "7")), StatusSettled)
	if p := lastInput(t, d, "tap").P; atButtonAt.Contains(p) || !seven.Bounds.Contains(p) {
		t.Errorf("the tap on the 7 at %v; want on its part beside the button", p)
	}
	mustStatus(t, tap(s, ref(t, res, "AssistiveTouch")), StatusSettled)
	if p := lastInput(t, d, "tap").P; !atButtonAt.Contains(p) {
		t.Errorf("the tap on the button at %v; want in it", p)
	}

	five := screen.Element{Role: screen.RoleButton, Label: "5", Bounds: screen.Rect{X: 200, Y: 500, W: 100, H: 100}}
	plus := screen.Element{Role: screen.RoleButton, Label: "+", Bounds: screen.Rect{X: 600, Y: 950, W: 150, H: 150}}
	s, res, d, reads := atGateway(t, func() *screen.Screen { return atScreen(true, five, plus) })
	menu := ref(t, res, "AssistiveTouch menu")
	n, r0 := len(d.Inputs()), reads.Load()
	if res := tap(s, ref(t, res, "5")); res.Error != ErrInvalidArgument || !strings.Contains(res.Message, "under the AssistiveTouch menu") {
		t.Errorf("a tap on 5, under the menu: %q %q", res.Error, res.Message)
	}
	refused := reads.Load() - r0
	const closeIt = "a blank part of the screen outside it, which covers 94,400 to 686,992 (the tap may also reach what lies there)."
	want := fmt.Sprintf("[%d] is AssistiveTouch's menu, whose items Pinky neither lists nor taps: some of them lock or restart the phone. Nothing was done. To close it, tap by x and y on %s", menu, closeIt)
	for _, a := range []Action{
		{Tool: "tap", Ref: menu},
		{Tool: "tap", Ref: menu, LongPress: true},
		{Tool: "swipe", Ref: menu, Direction: "up"},
		{Tool: "drag", Ref: menu, To: &screen.Point{X: 375, Y: 200}},
	} {
		before := reads.Load()
		res := s.Act(ctx, Call{}, a)
		if res.Error != ErrInvalidArgument || res.Message != want {
			t.Errorf("%s by ref on the menu: %q %q", a.Tool, res.Error, res.Message)
		}
		if got := reads.Load() - before; got != refused {
			t.Errorf("%s by ref on the menu read %d times, a tap refused under it %d", a.Tool, got, refused)
		}
	}
	// By x and y no touch begins on the panel, not even a swipe's that
	// would end near where it began, and a pinch keeps its fingers off it.
	at := func(x, y int) *screen.Point { return &screen.Point{X: x, Y: y} }
	for _, a := range []Action{
		{Tool: "tap", Point: at(390, 696)},
		{Tool: "tap", Point: at(94, 400), LongPress: true},
		{Tool: "tap", Point: at(685, 991)},
		{Tool: "swipe", From: at(390, 700), To: at(390, 680)},
		{Tool: "swipe", From: at(390, 900), To: at(390, 1300)},
		{Tool: "drag", From: at(200, 500), To: at(390, 1200)},
	} {
		start := a.Point
		if start == nil {
			start = a.From
		}
		res := s.Act(ctx, Call{}, a)
		if res.Error != ErrInvalidArgument || !strings.HasPrefix(res.Message, fmt.Sprintf("%d,%d lies on AssistiveTouch's menu, whose items Pinky neither lists nor taps", start.X, start.Y)) ||
			!strings.HasSuffix(res.Message, "To close the menu, tap by x and y on "+closeIt) {
			t.Errorf("a %s beginning at %v on the menu: %q %q", a.Tool, *start, res.Error, res.Message)
		}
	}
	if res := s.Act(ctx, Call{}, Action{Tool: "pinch", Point: at(390, 696), Scale: 2}); res.Error != ErrInvalidArgument ||
		res.Message != "There is no room for two fingers around 390,696 clear of the AssistiveTouch menu. Nothing was done. Close the menu first: tap by x and y on "+closeIt+" Then try again." {
		t.Errorf("a pinch around 390,696 on the menu: %q %q", res.Error, res.Message)
	}
	if got := d.Inputs(); len(got) != n {
		t.Fatalf("inputs ran: %+v", got[n:])
	}
	// Outside the panel taps go ahead: by x and y just beside it, and by
	// ref on the part of + below it. So do a swipe and a drag that begin
	// below it, though they cross it.
	for _, p := range []screen.Point{{X: 686, Y: 600}, {X: 93, Y: 600}, {X: 390, Y: 992}} {
		mustStatus(t, s.Act(ctx, Call{}, Action{Tool: "tap", Point: &p}), StatusSettled)
		if got := lastInput(t, d, "tap").P; got != p {
			t.Errorf("the tap at %v landed at %v", p, got)
		}
	}
	mustStatus(t, tap(s, ref(t, res, "+")), StatusSettled)
	if p := lastInput(t, d, "tap").P; atPanelAt.Contains(p) || !plus.Bounds.Contains(p) {
		t.Errorf("the tap on + at %v; want on its part below the menu", p)
	}
	for _, kind := range []string{"swipe", "drag"} {
		mustStatus(t, s.Act(ctx, Call{}, Action{Tool: kind, From: at(390, 1200), To: at(390, 300)}), StatusSettled)
		if in := lastInput(t, d, kind); in.P != *at(390, 1200) || in.To != *at(390, 300) {
			t.Errorf("the %s from 390,1200 to 390,300 went from %v to %v", kind, in.P, in.To)
		}
	}
	// A swipe in a direction across the screen, the usual kind, keeps to
	// the part clear of the panel from start to end.
	for _, dir := range []string{"up", "down", "left", "right"} {
		mustStatus(t, s.Act(ctx, Call{}, Action{Tool: "swipe", Direction: dir}), StatusSettled)
		in := lastInput(t, d, "swipe")
		x0, y0 := min(in.P.X, in.To.X), min(in.P.Y, in.To.Y)
		path := screen.Rect{X: x0, Y: y0, W: max(in.P.X, in.To.X) - x0 + 1, H: max(in.P.Y, in.To.Y) - y0 + 1}
		if !intersect(path, atPanelAt).Empty() {
			t.Errorf("the swipe %s from %v to %v crosses the menu", dir, in.P, in.To)
		}
	}
}

// A pinch refused for covers blames the one the agent can do something
// about, not the first it gave way to: here a system window over the app
// comes before AssistiveTouch's button in Covered.
func TestPinchBlamesTheCover(t *testing.T) {
	ctx := context.Background()
	key := screen.Element{Role: screen.RoleButton, Label: "Key", Bounds: screen.Rect{X: 52, Y: 600, W: 38, H: 120}}
	s, res, d, _ := atGateway(t, func() *screen.Screen {
		s := atScreen(false, key)
		s.Covered = append([]screen.Rect{{Y: 600, W: 750, H: 50}}, s.Covered...)
		return s
	})
	k, n := ref(t, res, "Key"), len(d.Inputs())
	const hint = "Act on another element, or at x,y that show, or call phone_handoff for the person to drag the button aside."
	if got := s.Act(ctx, Call{}, Action{Tool: "pinch", Ref: k, Scale: 2}); got.Error != ErrInvalidArgument ||
		got.Message != fmt.Sprintf("[%d] lies under the AssistiveTouch button, which would take the fingers. Nothing was done. %s", k, hint) {
		t.Errorf("a pinch on the key under the window and the button: %q %q", got.Error, got.Message)
	}
	if got := s.Act(ctx, Call{}, Action{Tool: "pinch", Point: &screen.Point{X: 70, Y: 700}, Scale: 2}); got.Error != ErrInvalidArgument ||
		got.Message != "There is no room for two fingers around 70,700 clear of the AssistiveTouch button. Nothing was done. "+hint {
		t.Errorf("a pinch around 70,700, under the button: %q %q", got.Error, got.Message)
	}
	if got := d.Inputs(); len(got) != n {
		t.Errorf("inputs ran: %+v", got[n:])
	}
}
