package ios

import (
	"math"
	"os"
	"strconv"

	"github.com/DIYgod/pinky/internal/screen"
)

// Frames on a foldable. On an iPhone Duo (iPhone19,4, iOS 27.3) unfolded and
// turned to landscape, measured on 2026-11-11, remoteAXService does not
// describe the inner display the way it does a one-screen iPhone:
//
//   - An app's own frame is the display's frame, not turned: 669x951 points
//     while its elements are laid out in the 951x669 points of the interface
//     the right way up. Scaling by the app's width (2853/669) put every
//     element 1.42 times too far from the top left corner.
//   - SpringBoard's frame is the outer display's (466x678), and its icons are
//     in the inner display's own frame, not turned: Files at y 816 of 951.
//
// raxScale and turnRaxFrames read both cases from the frames themselves, and
// only on a second display (displayId 2 or more, as touchSurface): every
// other screen keeps the scale from the app's width and its frames as they
// come, so that a one-screen phone whose elements happen to fit the turned
// frame (a scrolled list in a split view, in landscape) is not misread.

// near reports whether a is within 3% of b.
func near(a, b float64) bool { return b != 0 && math.Abs(a-b)/math.Abs(b) < 0.03 }

// raxScale returns the pixels per point of a walk's frames on the screen si
// describes the right way up.
func raxScale(app raxElement, si screenInfo) float64 {
	if si.DisplayID < 2 {
		if app.HasFrame && app.Frame.W > 0 {
			return float64(si.Width) / app.Frame.W
		}
		return si.Scale
	}
	points := si.Scale
	w, h := float64(si.Width), float64(si.Height)
	if !app.HasFrame || app.Frame.W <= 0 || app.Frame.H <= 0 || w <= 0 || h <= 0 {
		return points
	}
	ratio := app.Frame.W / app.Frame.H
	upright := w / app.Frame.W
	switch {
	case near(ratio, w/h) && (points <= 0 || near(upright, points) || !near(h/app.Frame.W, points)):
		// The app's frame is the interface's, as on every one-screen phone
		// (and an iPhone app on an iPad, whose frame is smaller than the
		// screen: that is why the frame, not the point scale, decides).
		return upright
	case near(ratio, h/w) && (points <= 0 || near(h/app.Frame.W, points)):
		return h / app.Frame.W // the frame is the display's, not turned
	case points > 0:
		return points
	}
	return upright
}

// turnRaxFrames returns the elements with their frames turned into the
// interface's, when they are in the display's own frame instead: the
// elements reach past the interface's bottom edge yet fit the display's
// frame, which the interface is a quarter turn from. Otherwise, and on any
// display but a second one, it returns els as they are.
func turnRaxFrames(els []raxElement, si screenInfo, scale float64) []raxElement {
	q := si.turn()
	if si.DisplayID < 2 || !q.swaps() || scale <= 0 || len(els) < 2 {
		return els
	}
	w, h := float64(si.Width)/scale, float64(si.Height)/scale // the interface, in points
	var maxX, maxY float64
	for _, e := range els[1:] {
		if !e.HasFrame || e.Frame.W <= 0 || e.Frame.H <= 0 {
			continue
		}
		maxX = math.Max(maxX, e.Frame.X+e.Frame.W)
		maxY = math.Max(maxY, e.Frame.Y+e.Frame.H)
	}
	if maxY <= h*1.04 || maxY > w*1.04 || maxX > h*1.04 {
		return els
	}
	// The display's frame is h wide and w tall, in points.
	out := make([]raxElement, len(els))
	copy(out, els)
	for i := range out {
		if i == 0 || !out[i].HasFrame {
			continue
		}
		out[i].Frame = turnRect(out[i].Frame, h, w, q)
	}
	return out
}

// SpringBoard's frames on a turned iPad. Reported on an iPad Pro 13-inch
// (M4) with iPadOS 27.2 over CoreDevice in landscape (GitHub issue #345; not
// measured by us): apps' frames are the interface's, 1600x1200 points at 2
// pixels a point, but SpringBoard's are in the device's own frame, upright
// when the iPad is held the usual way (1200x1600 points), on the home
// screen, the Dock, folders, the App Library and the Today View, and in its
// alerts over an app (Delete App over Settings) while the app's elements
// under them are right: the Dock's icons came along the left edge, x 61
// points, y 494 to 1106; the page indicator at 172,800; the Edit button at
// 1171,46. The turn from that frame into the interface's is the touch
// panel's (touchTurn: an iPad's display may be mounted landscape, and the
// display's own frame is then not that one), three quarters there. Since
// the scale those reads used was right, SpringBoard's application element
// had the interface's frame, or none.
//
// SpringBoard's frames are turned only when they say so themselves
// (turnSpringBoard); a screen whose frames fit both ways, such as a home
// screen page with nothing but the Dock, stays as it comes. Other
// processes' elements in its tree (widgets, the keyboard) keep their
// frames: those are placed from the frame of the element hosting them
// (raxScreenElements), which turns with SpringBoard's.

// sbTurn is the turn that takes SpringBoard's frames from the device's own
// frame into the interface's on screen si, the right way up, or 0 when
// there is none to make: the interface is not a quarter turn from that
// frame, or which way it is turned is in doubt (turndoubt.go).
func sbTurn(si screenInfo, doubt bool) quarter {
	q := si.touchTurn()
	if doubt || !q.swaps() {
		return 0
	}
	return q
}

// sbScale is raxScale for a walk of SpringBoard: when its application
// element's frame is the screen's turned a quarter, its width is the
// screen's height. On one display only: a second one is raxScale's.
func sbScale(app raxElement, si screenInfo) float64 {
	w, h := float64(si.Width), float64(si.Height)
	if si.DisplayID < 2 && app.HasFrame && app.Frame.W > 0 && app.Frame.H > 0 && w > 0 && h > 0 {
		if ratio := app.Frame.W / app.Frame.H; near(ratio, h/w) && !near(ratio, w/h) {
			return h / app.Frame.W
		}
	}
	return raxScale(app, si)
}

// sbEvidence counts what frames say about the frame they are in: sideways
// for the device's own (h wide and w tall, in points), upright for the
// interface's (w by h).
type sbEvidence struct{ sideways, upright int }

func (v sbEvidence) turned() bool { return v.sideways > 0 && v.upright == 0 }

// fillsFrame reports whether r is a whole w×h frame, as a window is.
func fillsFrame(r axpRect, w, h float64) bool {
	return math.Abs(r.X) <= 0.03*w && math.Abs(r.Y) <= 0.03*h && near(r.W, w) && near(r.H, h)
}

// inFrame reports whether point x,y lies in a w×h frame, give or take 4%.
func inFrame(x, y, w, h float64) bool {
	return x >= -0.04*w && x <= 1.04*w && y >= -0.04*h && y <= 1.04*h
}

// sbWeigh adds what frame r of an element says to v, for an interface of
// w×h points: a frame that fills one of the two frames, or the middle of a
// visible element that lies in one of them only.
func sbWeigh(v *sbEvidence, r axpRect, visible bool, w, h float64) {
	switch {
	case fillsFrame(r, h, w):
		v.sideways++
	case fillsFrame(r, w, h):
		v.upright++
	case visible:
		x, y := r.X+r.W/2, r.Y+r.H/2
		inside, inOwn := inFrame(x, y, w, h), inFrame(x, y, h, w)
		if inOwn && !inside {
			v.sideways++
		} else if inside && !inOwn {
			v.upright++
		}
	}
}

// turnSpringBoard returns SpringBoard's elements els with their frames
// turned q from the device's own frame into the interface's, a w×h pixel
// screen at scale pixels a point, when SpringBoard's own (those of process
// pid) are in that frame; otherwise els as they are. app says els[0] is
// the application element, which keeps its frame and says nothing (its
// frame was the interface's where the others' were not). dialog says els
// are an alert's, which iOS centers: their frames' middle at the middle of
// one frame and not the other's tells which, where a small alert fits
// both. Other processes' elements keep their frames, which are placed
// from their host's. turned says whether any frame was turned.
func turnSpringBoard(els []raxElement, pid int, q quarter, scale float64, w, h int, app, dialog bool) (out []raxElement, turned bool) {
	if !q.swaps() || scale <= 0 || w <= 0 || h <= 0 || len(els) == 0 {
		return els, false
	}
	iw, ih := float64(w)/scale, float64(h)/scale // the interface, in points
	own := func(e raxElement) bool { return e.Object == nil || e.Object.PID == pid }
	first := 0
	if app {
		first = 1
	}
	var sb sbEvidence
	var box axpRect
	boxed := false
	for _, e := range els[first:] {
		if !own(e) || !e.HasFrame || e.Frame.W <= 0 || e.Frame.H <= 0 {
			continue
		}
		sbWeigh(&sb, e.Frame, e.Visible, iw, ih)
		if boxed {
			box = unionPoints(box, e.Frame)
		} else {
			box, boxed = e.Frame, true
		}
	}
	if dialog && boxed {
		x, y := box.X+box.W/2, box.Y+box.H/2
		centered := func(fw, fh float64) bool {
			return math.Abs(x-fw/2) <= 0.05*fw && math.Abs(y-fh/2) <= 0.05*fh
		}
		if own, inside := centered(ih, iw), centered(iw, ih); own && !inside {
			sb.sideways++
		} else if inside && !own {
			sb.upright++
		}
	}
	if !sb.turned() {
		return els, false
	}
	out = make([]raxElement, len(els))
	copy(out, els)
	for i := range out {
		if e := &out[i]; i >= first && e.HasFrame && own(*e) {
			e.Frame = turnRect(e.Frame, ih, iw, q)
		}
	}
	return out, true
}

// turnOverlay returns overlay o with its frames turned as turnSpringBoard
// says.
func turnOverlay(o sbOverlay, q quarter, scale float64, w, h int) sbOverlay {
	if !q.swaps() {
		return o
	}
	o.els, _ = turnSpringBoard(o.els, int(o.key[0]), q, scale, w, h, false, overlayKind(o.els) == screen.EventDialog)
	return o
}

// turnOverlays returns overlays over with their frames turned as
// turnOverlay says, leaving over as it is.
func turnOverlays(over []sbOverlay, q quarter, scale float64, w, h int) []sbOverlay {
	if !q.swaps() || len(over) == 0 {
		return over
	}
	out := make([]sbOverlay, len(over))
	for i, o := range over {
		out[i] = turnOverlay(o, q, scale, w, h)
	}
	return out
}

// turnRect returns where rectangle r of a w×h frame lands when the frame
// turns q clockwise.
func turnRect(r axpRect, w, h float64, q quarter) axpRect {
	x0, y0 := turnPointF(r.X, r.Y, w, h, q)
	x1, y1 := turnPointF(r.X+r.W, r.Y+r.H, w, h, q)
	return axpRect{X: math.Min(x0, x1), Y: math.Min(y0, y1), W: math.Abs(x1 - x0), H: math.Abs(y1 - y0)}
}

func turnPointF(x, y, w, h float64, q quarter) (float64, float64) {
	switch q & 3 {
	case 1:
		return h - y, x
	case 2:
		return w - x, h - y
	case 3:
		return y, w - x
	}
	return x, y
}

// touchTurnOverride is PINKY_IOS_TOUCH_TURN, a quarter turn 0 to 3 that
// replaces the touch mapping's own, for measuring a phone whose touches land
// wrong. Unset in normal use.
func touchTurnOverride() (quarter, bool) {
	v, err := strconv.Atoi(os.Getenv("PINKY_IOS_TOUCH_TURN"))
	if err != nil || v < 0 || v > 3 {
		return 0, false
	}
	return quarter(v), true
}

// touchService is the HID service touches go to: surface (0 for the
// built-in touchscreen), or PINKY_IOS_TOUCH_SERVICE when set, for measuring
// a phone with more than one touchscreen.
func touchService(surface uint64) uint64 {
	if v, err := strconv.ParseUint(os.Getenv("PINKY_IOS_TOUCH_SERVICE"), 0, 64); err == nil && v != 0 {
		return v
	}
	if surface != 0 {
		return surface
	}
	return surfaceTouchscreen
}

// touchSurface is the touchscreen over the display in use. Each display of
// a phone with two (iPhone Duo) has its own, at service 256 plus the
// display's id: measured on 2026-11-11 on an iPhone Duo, iOS 27, unfolded
// in landscape, its inner display (displayId 2) takes touches at 258 and
// its outer one (displayId 1) at 257, the built-in id. Touches sent to 257
// while the inner display is in use reach no app. The inner panel's
// 0..65535 range is in that display's own frame turned as touchTurn says,
// like any other, so only the service differs. Phones with one display name
// no displayId (0) and keep 257; the display in use is always one of the
// phone's own (chooseDisplay), so an id of 2 or more means a second screen.
func touchSurface(si screenInfo) uint64 {
	if si.DisplayID >= 2 {
		return 256 + uint64(si.DisplayID)
	}
	return 0
}
