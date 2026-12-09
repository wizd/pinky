package gateway

import (
	"fmt"

	"github.com/DIYgod/pinky/internal/screen"
)

// A gesture by ref, or across the screen, must start and stay where the
// app takes touches. An element's bounds may reach under the on-screen
// keyboard, a system bar or AssistiveTouch's button or menu, which take
// the touch instead: a swipe on a search page's results list started on
// the keyboard and typed a character (GitHub issue #71), and a tap on
// Calculator's 7 opened AssistiveTouch's menu (#258). The gateway keeps
// such gestures to the part of the element that shows.

// A cover is a part of the screen where touches go to the keyboard or a
// system window instead of the app.
type cover struct {
	r    screen.Rect
	kind coverKind
}

// coverKind is what a cover is, in the order a refusal prefers to name
// them, last first (blocker).
type coverKind int

const (
	coverBar      coverKind = iota // a system bar, or another system window over the app
	coverATButton                  // AssistiveTouch's floating button (iOS)
	coverATMenu                    // AssistiveTouch's open menu (iOS), which the agent can close
	coverKeyboard                  // the on-screen keyboard, which the agent can hide
)

// assistiveTouchPath is the Path of the elements the iOS driver lists for
// AssistiveTouch (GitHub issue #258; assistiveTouchPath in
// internal/driver/ios, which must say the same): its floating button,
// whose bounds it puts in Screen.Covered too, or its open menu, without
// bounds, so that no tap by ref goes into it, while the menu's panel lies
// in Screen.Covered. The iOS driver puts nothing else there, so on a
// screen that lists the menu, a cover that is not the button's is the
// menu's.
const assistiveTouchPath = "com.apple.assistivetouchd"

// covers returns the covers of s. One that takes most of the screen is
// not counted: it is a panel the agent acts on, such as a keyboard's
// full-screen sheet, not something lying over the app.
func covers(s *screen.Screen) []cover {
	var out []cover
	add := func(r screen.Rect, k coverKind) {
		if r.Empty() || (s.Width > 0 && s.Height > 0 && 4*r.W*r.H >= 3*s.Width*s.Height) {
			return
		}
		out = append(out, cover{r, k})
	}
	if s.Keyboard {
		add(s.KeyboardFrame, coverKeyboard)
	}
	button, menu := assistiveTouch(s)
	for _, r := range s.Covered {
		k := coverBar
		switch {
		case !button.Empty() && r == button:
			k = coverATButton
		case menu:
			k = coverATMenu
		}
		add(r, k)
	}
	return out
}

// assistiveTouch returns the bounds of AssistiveTouch's button that s
// lists, if it does, and whether s lists AssistiveTouch's open menu.
func assistiveTouch(s *screen.Screen) (button screen.Rect, menu bool) {
	for _, e := range s.Elements {
		switch {
		case e.Path != assistiveTouchPath:
		case e.Bounds.Empty():
			menu = true
		default:
			button = e.Bounds
		}
	}
	return button, menu
}

// clearPart returns the largest part of r that no cover lies on, and the
// covers it gave way to. A cover that holds r leaves it as it is
// (cover.holds). Whatever lies wholly under the keyboard is the app's: a
// screen that lists the keyboard's own keys (Android's read of a keyboard
// panel over an empty app) has no KeyboardFrame.
func clearPart(s *screen.Screen, r screen.Rect) (part screen.Rect, cut []cover) {
	for _, c := range covers(s) {
		if c.holds(r) || !overlaps(c.r, r) {
			continue
		}
		r = largestOutside(r, c.r)
		cut = append(cut, c)
		if r.Empty() {
			break
		}
	}
	return r, cut
}

// largestOutside returns the largest part of a that lies above, below,
// left or right of o.
func largestOutside(a, o screen.Rect) screen.Rect {
	var best screen.Rect
	for _, c := range []screen.Rect{
		{X: a.X, Y: a.Y, W: a.W, H: o.Y - a.Y},                     // above
		{X: a.X, Y: o.Y + o.H, W: a.W, H: a.Y + a.H - (o.Y + o.H)}, // below
		{X: a.X, Y: a.Y, W: o.X - a.X, H: a.H},                     // left
		{X: o.X + o.W, Y: a.Y, W: a.X + a.W - (o.X + o.W), H: a.H}, // right
	} {
		if c = intersect(c, a); c.W*c.H > best.W*best.H {
			best = c
		}
	}
	return best
}

// holds reports whether r belongs to the cover rather than lying under
// it: r lies wholly on a system bar, such as the clock in the status bar,
// or is AssistiveTouch's button itself, which a tap opens the menu of.
// Nothing else belongs to AssistiveTouch: what lies wholly under its
// button or its menu is hidden by it, such as the button of an alert,
// which the iOS driver does not cut as it cuts the app's elements.
func (c cover) holds(r screen.Rect) bool {
	switch c.kind {
	case coverBar:
		return encloses(c.r, r)
	case coverATButton:
		return r == c.r
	}
	return false
}

// blocker returns the cover of cut, which is not empty, that a refusal
// names: the keyboard, which the agent can hide, else AssistiveTouch's
// menu, which it can close, else AssistiveTouch's button, else the first.
func blocker(cut []cover) cover {
	b := cut[0]
	for _, c := range cut[1:] {
		if c.kind > b.kind {
			b = c
		}
	}
	return b
}

// name is what a message calls the cover.
func (c cover) name() string {
	switch c.kind {
	case coverKeyboard:
		return "the keyboard"
	case coverATButton:
		return "the AssistiveTouch button"
	case coverATMenu:
		return "the AssistiveTouch menu"
	}
	return "a system bar"
}

// hint is what a refusal asks the agent to do about the cover.
func (c cover) hint() string {
	switch c.kind {
	case coverKeyboard:
		return "Hide the keyboard first (phone_key back on Android; on an iPhone tap the keyboard's Done or Search key, or outside the field), then try again"
	case coverATMenu:
		return "Close the menu first: " + atMenuClose(c.r) + ". Then try again"
	case coverATButton:
		return "Act on another element, or at x,y that show, or call phone_handoff for the person to drag the button aside"
	}
	return "Act on another element, or at x,y that show"
}

// atMenuItems says why Pinky keeps out of AssistiveTouch's menu.
const atMenuItems = "whose items Pinky neither lists nor taps: some of them lock or restart the phone"

// atMenuClose says how to close AssistiveTouch's menu, whose panel is r
// (empty when not known), without a tap in it. On the iOS Simulator a tap
// outside the menu closed it and reached what lay there too: a tab
// switched (docs/notes/ios.md, "AssistiveTouch"); what a phone does with
// it is not known.
func atMenuClose(r screen.Rect) string {
	s := "tap by x and y on a blank part of the screen outside it"
	if !r.Empty() {
		s += fmt.Sprintf(", which covers %d,%d to %d,%d", r.X, r.Y, r.X+r.W, r.Y+r.H)
	}
	return s + " (the tap may also reach what lies there)"
}

// atMenuOn returns where AssistiveTouch's open menu lies on s, and
// whether s lists the menu at all; the place is empty when s lists the
// menu but has no cover for it.
func atMenuOn(s *screen.Screen) (screen.Rect, bool) {
	if _, menu := assistiveTouch(s); !menu {
		return screen.Rect{}, false
	}
	for _, c := range covers(s) {
		if c.kind == coverATMenu {
			return c.r, true
		}
	}
	return screen.Rect{}, true
}

// onATMenu refuses a touch by x and y that would begin at p on
// AssistiveTouch's open menu: a tap, or a swipe or drag that starts there.
// The agent cannot see what it would press, as the menu's items are not
// listed and what was listed under the panel is gone; and a swipe that
// ends near where it began presses what it began on, as a tap does. Only
// where a touch begins counts: iOS gives a touch to the view it began on
// for as long as it lasts. A pinch keeps its fingers clear of the panel as
// it does of the other covers (preparePinch).
func onATMenu(s *screen.Screen, p screen.Point) *Result {
	menu, _ := atMenuOn(s)
	if !menu.Contains(p) {
		return nil
	}
	return errResult(ErrInvalidArgument, "%d,%d lies on AssistiveTouch's menu, %s. Nothing was done. To close the menu, %s.", p.X, p.Y, atMenuItems, atMenuClose(menu))
}

// minSwipeRun is the least room, as a part of the screen's height (or
// width, for a sideways swipe), that a swipe by ref needs: the finger
// moves across 60% of it, and less hardly scrolls at all.
const minSwipeRun = 10

// swipeArea returns where a swipe by ref on e, or across the screen when
// e is nil, moves in direction dir: the part of it clear of the covers.
// It refuses when too little of it is clear.
func swipeArea(s *screen.Screen, e *screen.Element, dir string) (screen.Rect, *Result) {
	area := screen.Rect{W: s.Width, H: s.Height}
	what := "the screen"
	if e != nil {
		area, what = e.Bounds, fmt.Sprintf("[%d]", e.Ref)
		if e.Ref == 0 {
			what = "the scroll area"
		}
	}
	part, cut := clearPart(s, area)
	if len(cut) == 0 {
		return area, nil
	}
	run, need := part.H, s.Height/minSwipeRun
	if dir == "left" || dir == "right" {
		run, need = part.W, s.Width/minSwipeRun
	}
	if part.Empty() || run < need {
		c := blocker(cut)
		if part.Empty() {
			return part, errResult(ErrInvalidArgument, "%s lies under %s, which would take the swipe. Nothing was done. %s.", what, c.name(), c.hint())
		}
		return part, errResult(ErrInvalidArgument, "Too little of %s shows beside %s to swipe in (%d px). Nothing was done. %s.", what, c.name(), run, c.hint())
	}
	return part, nil
}

// touchable returns e with its bounds cut to the part clear of the
// covers, for a tap or a drag by ref to land on. It refuses when no part
// of e is clear.
func touchable(s *screen.Screen, e *screen.Element) (screen.Element, *Result) {
	t := *e
	part, cut := clearPart(s, e.Bounds)
	if len(cut) == 0 {
		return t, nil
	}
	if part.Empty() {
		c := blocker(cut)
		return t, errResult(ErrInvalidArgument, "[%d] lies under %s, which would take the touch. Nothing was done. %s.", e.Ref, c.name(), c.hint())
	}
	t.Bounds = part
	return t, nil
}
