package ios

import (
	"math"
	"testing"
	"time"
)

func raxApp(w, h float64) raxElement {
	return raxElement{Frame: axpRect{W: w, H: h}, HasFrame: true}
}

// The scale of a walk's frames. A one-screen phone or iPad keeps the scale
// read from the app's width, as before raxScale; the iPhone Duo's inner
// display (measured 2026-11-11: displayId 2, bounds 2007x2853, rot90,
// pointScale 3) takes it from the display when the app's frame comes in the
// display's own frame, not turned.
func TestRaxScale(t *testing.T) {
	// The screens the right way up, as observeRAX gets them (upright).
	mini := screenInfo{Width: 1125, Height: 2436, Scale: 3, Orientation: "rot0"}      // iPhone 13 mini
	miniLand := screenInfo{Width: 2436, Height: 1125, Scale: 3, Orientation: "rot90"} // turned to landscape
	ipad := screenInfo{Width: 2048, Height: 2732, Scale: 2, Orientation: "rot0", DisplayID: 1}
	duo := screenInfo{Width: 2853, Height: 2007, Scale: 3, Orientation: "rot90", DisplayID: 2}
	for _, c := range []struct {
		name string
		app  raxElement
		si   screenInfo
		want float64
	}{
		{"iPhone upright", raxApp(375, 812), mini, 1125.0 / 375},
		{"iPhone upright, displayId 1", raxApp(375, 812), withID(mini, 1), 1125.0 / 375},
		{"iPhone landscape", raxApp(812, 375), miniLand, 2436.0 / 812},
		{"iPhone landscape, displayId 1", raxApp(812, 375), withID(miniLand, 1), 2436.0 / 812},
		// An iPhone app on an iPad: its frame is the iPhone's, smaller than the screen.
		{"iPhone app on an iPad", raxApp(375, 667), ipad, 2048.0 / 375},
		{"iPhone app on an iPad, landscape", raxApp(667, 375), screenInfo{Width: 2732, Height: 2048, Scale: 2, Orientation: "rot90"}, 2732.0 / 667},
		// A frame turned from the screen on one display is still read by its width, as before.
		{"one screen, frame not turned", raxApp(375, 812), miniLand, 2436.0 / 375},
		{"no app frame", raxElement{}, mini, 3},
		{"Duo inner, frame in the display's frame", raxApp(669, 951), duo, 3},
		{"Duo inner, frame the right way up", raxApp(951, 669), duo, 3},
		{"Duo inner, no app frame", raxElement{}, duo, 3},
	} {
		if got := raxScale(c.app, c.si); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s: scale %v, want %v", c.name, got, c.want)
		}
	}
}

func withID(si screenInfo, id int) screenInfo {
	si.DisplayID = id
	return si
}

func rect(x, y, w, h float64) raxElement {
	return raxElement{Frame: axpRect{X: x, Y: y, W: w, H: h}, HasFrame: true}
}

// Frames are turned only on a second display. A one-screen phone in
// landscape whose elements all sit in the left part and run past the bottom
// edge (a scrolled list in a split view) fits the turned frame too, and
// keeps its frames as they came.
func TestTurnRaxFrames(t *testing.T) {
	split := []raxElement{
		rect(0, 0, 812, 375),   // the app: 812x375 points in landscape
		rect(0, 20, 320, 44),   // the list's rows, in its left part
		rect(0, 300, 320, 44),  //
		rect(0, 620, 320, 44),  // scrolled past the bottom edge
		rect(0, -200, 320, 44), // and past the top
	}
	for _, si := range []screenInfo{
		{Width: 2436, Height: 1125, Scale: 3, Orientation: "rot90"},
		{Width: 2436, Height: 1125, Scale: 3, Orientation: "rot270", DisplayID: 1},
		{Width: 2048, Height: 2732, Scale: 2, Orientation: "rot0", DisplayID: 1},
		{Width: 2732, Height: 2048, Scale: 2, Orientation: "rot90"},
	} {
		got := turnRaxFrames(split, si, raxScale(split[0], si))
		for i := range split {
			if got[i].Frame != split[i].Frame {
				t.Errorf("%s display %d: element %d moved to %+v from %+v", si.Orientation, si.DisplayID, i, got[i].Frame, split[i].Frame)
			}
		}
	}

	// The Duo's inner display in landscape: SpringBoard's icons come in the
	// display's own frame, 669x951 points (Files at y 816), and turn into
	// the interface's 951x669.
	duo := screenInfo{Width: 2853, Height: 2007, Scale: 3, Orientation: "rot90", DisplayID: 2}
	sb := []raxElement{rect(0, 0, 466, 678), rect(500, 816, 80, 90), rect(40, 60, 80, 90)}
	got := turnRaxFrames(sb, duo, 3)
	if got[0].Frame != sb[0].Frame {
		t.Errorf("Duo: the app's own frame moved to %+v", got[0].Frame)
	}
	for i, want := range []axpRect{{}, {X: 45, Y: 500, W: 90, H: 80}, {X: 801, Y: 40, W: 90, H: 80}} {
		if i > 0 && got[i].Frame != want {
			t.Errorf("Duo: element %d at %+v, want %+v", i, got[i].Frame, want)
		}
	}
	if sb[1].Frame.Y != 816 {
		t.Errorf("Duo: the walk's own elements changed: %+v", sb[1].Frame)
	}

	// An app on the inner display whose frames are the right way up stays.
	app := []raxElement{rect(0, 0, 951, 669), rect(700, 500, 200, 120), rect(10, 10, 40, 40)}
	got = turnRaxFrames(app, duo, 3)
	for i := range app {
		if got[i].Frame != app[i].Frame {
			t.Errorf("Duo app: element %d moved to %+v", i, got[i].Frame)
		}
	}
}

// A 13-inch iPad Pro (M4) in landscape, as reported in GitHub issue #345
// (iPadOS 27.2): a 3200x2400 interface at 2 pixels a point, three quarters
// from the device's own frame (1200x1600 points). Whether its display is
// mounted upright or sideways (as the iPad Pro 11-inch's), the touch
// panel's turn is the same.
func ipadPro13() []screenInfo {
	return []screenInfo{
		{Width: 3200, Height: 2400, Scale: 2, Orientation: "rot270", Native: "rot0", DisplayID: 1},
		{Width: 3200, Height: 2400, Scale: 2, Orientation: "rot0", Native: "rot270", DisplayID: 1},
	}
}

// at returns an element of process pid whose frame is w×h points around
// x,y.
func at(pid int, x, y, w, h float64) raxElement {
	return raxElement{Object: &axpObject{PID: pid}, Frame: axpRect{X: x - w/2, Y: y - h/2, W: w, H: h},
		HasFrame: true, IsElement: true, Visible: true}
}

// centerPx is the middle of e's frame in pixels at scale.
func centerPx(e raxElement, scale float64) [2]float64 {
	return [2]float64{(e.Frame.X + e.Frame.W/2) * scale, (e.Frame.Y + e.Frame.H/2) * scale}
}

// SpringBoard's elements as the issue lists them, in the device's own
// frame: the Dock's icons along the left edge (@123,988 to @123,2213), the
// page indicator (@345,1600), the Edit button (@2342,92), and an icon on
// the right half of the screen.
func sbHomeSideways() []raxElement {
	els := []raxElement{at(37, 800, 600, 1600, 1200)} // SpringBoard: the interface's frame (its scale was right)
	for _, y := range []float64{494, 581.5, 1106.5} {
		els = append(els, at(37, 61.5, y, 60, 60)) // the Dock
	}
	return append(els,
		at(37, 172.5, 800, 20, 100), // the page indicator
		at(37, 1171, 46, 30, 60),    // Edit
		at(37, 900, 1450, 60, 60),   // an icon at 1450,300 points
		at(90, 600, 300, 300, 300),  // a widget, another process's
	)
}

func TestTurnSpringBoard(t *testing.T) {
	for _, si := range ipadPro13() {
		name := si.Orientation + "/" + si.Native
		q := sbTurn(si, false)
		if q != 3 {
			t.Fatalf("%s: turn %d, want 3", name, q)
		}
		els := sbHomeSideways()
		scale := sbScale(els[0], si)
		if scale != 2 {
			t.Fatalf("%s: scale %v, want 2", name, scale)
		}
		got, turned := turnSpringBoard(els, 37, q, scale, si.Width, si.Height, true, false)
		if !turned {
			t.Fatalf("%s: SpringBoard's frames were not turned", name)
		}
		for i, want := range [][2]float64{
			{1600, 1200}, // the application element keeps its frame
			{988, 2277}, {1163, 2277}, {2213, 2277},
			{1600, 2055},
			{92, 58},
			{2900, 600},
			{1200, 600}, // the widget keeps its frame, placed from its host's
		} {
			if c := centerPx(got[i], scale); math.Abs(c[0]-want[0]) > 0.5 || math.Abs(c[1]-want[1]) > 0.5 {
				t.Errorf("%s: element %d at %v, want %v", name, i, c, want)
			}
		}
		if els[1].Frame.X != 31.5 {
			t.Errorf("%s: the walk's own elements changed: %+v", name, els[1].Frame)
		}
		// The read places them on the screen the right way up, all inside it.
		out, _, _ := raxScreenElements(got, scale, si.Width, si.Height, springBoard)
		for _, e := range out {
			if b := e.Bounds; b.X < 0 || b.Y < 0 || b.X+b.W > si.Width || b.Y+b.H > si.Height {
				t.Errorf("%s: %+v outside the screen", name, b)
			}
		}

		// A window of the device's own frame says so on its own.
		win := []raxElement{at(37, 800, 600, 1600, 1200), at(37, 600, 800, 1200, 1600), at(37, 1171, 46, 30, 60)}
		if got, turned := turnSpringBoard(win, 37, q, scale, si.Width, si.Height, true, false); !turned || centerPx(got[2], 2) != [2]float64{92, 58} {
			t.Errorf("%s: a sideways window: turned %v, Edit at %v", name, turned, centerPx(got[2], 2))
		}

		// An application element in the device's own frame: its width is
		// the screen's height (raxScale would say 3200/1200).
		if s := sbScale(at(37, 600, 800, 1200, 1600), si); s != 2 {
			t.Errorf("%s: scale %v from a sideways SpringBoard, want 2", name, s)
		}
	}

	si := ipadPro13()[0]
	// Frames that fit both ways stay: the Dock and the page indicator alone.
	dock := sbHomeSideways()[:5]
	if _, turned := turnSpringBoard(dock, 37, 3, 2, si.Width, si.Height, true, false); turned {
		t.Error("a screen that fits both frames was turned")
	}
	// SpringBoard in the interface's frame stays: an icon at 1450,300.
	upright := []raxElement{at(37, 800, 600, 1600, 1200), at(37, 1450, 300, 60, 60), at(37, 988/2, 2277/2, 60, 60), at(37, 900, 1210, 60, 60)}
	if _, turned := turnSpringBoard(upright, 37, 3, 2, si.Width, si.Height, true, false); turned {
		t.Error("SpringBoard in the interface's frame was turned")
	}
	// Another process's elements say nothing: a keyboard's keys across the
	// interface's width do not keep SpringBoard's frames from turning.
	kb := append(sbHomeSideways(), at(91, 1500, 1100, 120, 80))
	got, _ := turnSpringBoard(kb, 37, 3, 2, si.Width, si.Height, true, false)
	if got[len(kb)-1].Frame != kb[len(kb)-1].Frame || centerPx(got[5], 2) != [2]float64{92, 58} {
		t.Errorf("the key at %+v, Edit at %v", got[len(kb)-1].Frame, centerPx(got[5], 2))
	}
	// Nothing turns when the interface is not a quarter turn from the
	// device's frame, or which way it is turned is in doubt.
	if q := sbTurn(screenInfo{Width: 2400, Height: 3200, Scale: 2, Orientation: "rot0", DisplayID: 1}, false); q != 0 {
		t.Errorf("upright iPad: turn %d", q)
	}
	if q := sbTurn(screenInfo{Width: 2400, Height: 3200, Scale: 2, Orientation: "rot90", Native: "rot270", DisplayID: 1}, false); q != 0 {
		t.Errorf("an iPad mounted sideways, held upright: turn %d", q)
	}
	if q := sbTurn(si, true); q != 0 {
		t.Errorf("in doubt: turn %d", q)
	}
	if _, turned := turnSpringBoard(sbHomeSideways(), 37, 0, 2, si.Width, si.Height, true, false); turned {
		t.Error("turned with no turn to make")
	}
}

// SpringBoard's alert over Settings in landscape (issue #345): Settings'
// own Delete App button is right, at 1920,925, and the alert's Delete
// came at 1113,1748 where OCR read it at 1743,1290.
func deleteAlert(top raxElement) sbOverlay {
	top.Type, top.IsElement = xcAlert, false
	els := []raxElement{
		top,
		sbEl(501, 0, xcStaticText, traitStaticText, "Delete “Calculator”?", axpRect{X: 680, Y: 600, W: 40, H: 400}),
		sbEl(502, 0, xcButton, traitButton, "Delete", axpRect{X: 534.5, Y: 809, W: 44, H: 130}),
		sbEl(503, 0, xcButton, traitButton, "Cancel", axpRect{X: 534.5, Y: 661, W: 44, H: 130}),
	}
	els[0].Object = &axpObject{PID: 37, ID: 500}
	els[0].Parent = -1
	return sbOverlay{key: [2]uint64{37, 500}, els: els}
}

func TestTurnSpringBoardAlert(t *testing.T) {
	for _, si := range ipadPro13() {
		name := si.Orientation + "/" + si.Native
		settings := []raxElement{at(120, 800, 600, 1600, 1200), at(120, 960, 462.5, 400, 44)}
		scale := raxScale(settings[0], si)
		if got := turnRaxFrames(settings, si, scale); centerPx(got[1], scale) != [2]float64{1920, 925} {
			t.Errorf("%s: Settings' button moved to %v", name, centerPx(got[1], scale))
		}
		q := sbTurn(si, false)
		for _, top := range []struct {
			what string
			el   raxElement
		}{
			{"a window of the device's frame", at(37, 600, 800, 1200, 1600)},
			{"the alert's box, centered in the device's frame", at(37, 600, 800, 300, 540)},
		} {
			over := []sbOverlay{deleteAlert(top.el)}
			got := turnOverlays(over, q, scale, si.Width, si.Height)
			if c := centerPx(got[0].els[2], scale); math.Abs(c[0]-1748) > 0.5 || math.Abs(c[1]-1287) > 0.5 {
				t.Errorf("%s, %s: Delete at %v, want 1748,1287", name, top.what, c)
			}
			if over[0].els[2].Frame.X != 534.5 {
				t.Errorf("%s, %s: the probe's overlay changed", name, top.what)
			}
			// As a tap's check places it.
			p := &sbProbe{overlays: over, at: time.Now()}
			r, _ := newOverlayRects(p, nil, scale, q, si.Width, si.Height)
			if len(r) != 1 || r[0].X+r[0].W > si.Width || r[0].Y+r[0].H > si.Height || r[0].W < r[0].H {
				t.Errorf("%s, %s: the alert's place %v", name, top.what, r)
			}
		}
	}

	si := ipadPro13()[0]
	// An alert in the interface's frame stays: its window, or its box
	// centered in the interface.
	for _, top := range []raxElement{at(37, 800, 600, 1600, 1200), at(37, 800, 600, 540, 300)} {
		o := deleteAlert(top)
		o.els[1].Frame = axpRect{X: 600, Y: 480, W: 400, H: 40}
		o.els[2].Frame = axpRect{X: 807, Y: 623, W: 130, H: 44}
		o.els[3].Frame = axpRect{X: 663, Y: 623, W: 130, H: 44}
		if got := turnOverlay(o, 3, 2, si.Width, si.Height); got.els[2].Frame != o.els[2].Frame {
			t.Errorf("an alert in the interface's frame (%+v) moved: %+v", top.Frame, got.els[2].Frame)
		}
	}
	// A banner at the top fits both frames, and stays.
	b := sbOverlay{key: [2]uint64{37, 600}, els: []raxElement{
		sbEl(600, -1, 0, traitButton, "Messages, Anna, Lunch?", axpRect{X: 600, Y: 10, W: 400, H: 80})}}
	if got := turnOverlay(b, 3, 2, si.Width, si.Height); got.els[0].Frame != b.els[0].Frame {
		t.Errorf("a banner moved: %+v", got.els[0].Frame)
	}
	// An iPhone's alert over an app in landscape, in the interface's
	// frame, stays.
	phone := screenInfo{Width: 2436, Height: 1125, Scale: 3, Orientation: "rot90", Native: "rot0"}
	o := sbOverlay{key: [2]uint64{37, 500}, els: []raxElement{
		sbEl(500, -1, xcAlert, 0, "", axpRect{X: 271, Y: 87.5, W: 270, H: 200}),
		sbEl(501, 0, xcButton, traitButton, "Stop", axpRect{X: 281, Y: 230, W: 120, H: 44}),
		sbEl(502, 0, xcButton, traitButton, "Repeat", axpRect{X: 411, Y: 230, W: 120, H: 44}),
	}}
	if got := turnOverlay(o, sbTurn(phone, false), 3, phone.Width, phone.Height); got.els[1].Frame != o.els[1].Frame {
		t.Errorf("an iPhone's alert in landscape moved: %+v", got.els[1].Frame)
	}
	o.els[0].Frame = axpRect{W: 812, H: 375}
	if got := turnOverlay(o, sbTurn(phone, false), 3, phone.Width, phone.Height); got.els[1].Frame != o.els[1].Frame {
		t.Errorf("an iPhone's alert window in landscape moved: %+v", got.els[1].Frame)
	}
}

// An app's own frames on the iPad in landscape are never turned, not even
// a list scrolled past the bottom edge in the left part of a split view,
// which fits the device's own frame.
func TestTurnRaxFramesIPadSplit(t *testing.T) {
	split := []raxElement{at(120, 800, 600, 1600, 1200)}
	for y := -100.0; y < 1600; y += 100 {
		split = append(split, at(120, 250, y, 500, 60))
	}
	for _, si := range ipadPro13() {
		scale := raxScale(split[0], si)
		got := turnRaxFrames(split, si, scale)
		for i := range split {
			if got[i].Frame != split[i].Frame {
				t.Errorf("%s: element %d moved to %+v", si.Orientation, i, got[i].Frame)
			}
		}
	}
}
