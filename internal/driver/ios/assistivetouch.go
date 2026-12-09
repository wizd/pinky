package ios

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DIYgod/pinky/internal/ocr"
	"github.com/DIYgod/pinky/internal/screen"
)

// AssistiveTouch (GitHub issue #258). With AssistiveTouch on (Settings ›
// Accessibility › Touch › AssistiveTouch), iOS floats a button over every
// screen, which takes the touches that land on it; a tap on it opens a menu
// in its place. Neither is in the tree of the app in front, which reads walk,
// nor in SpringBoard's (springboard.go): assistivetouchd, a daemon of its
// own, draws both. On an iPhone SE with iOS 27.2 a tap by ref on
// Calculator's 7, whose left half lay under the button, opened the menu.
//
// Reads ask remoteAXService for assistivetouchd's application element by
// its pid (a request of type 1, as for SpringBoard), and walk it in the
// background while the app's tree comes. What shows is the button or the
// menu's panel (assistiveTouchShows). Its place covers the app's elements
// as the keyboard does (unoccluded) and goes into Screen.Covered, so that
// a tap by ref lands on the part of an element that shows. The button is
// listed as an element; the menu's items are not (its submenus hold Lock
// Screen, Restart and SOS), and a dialog event says once that it is open.
// See docs/notes/ios.md.

// assistiveTouchExe ends the path of assistivetouchd's executable.
const assistiveTouchExe = "/AssistiveTouch.app/assistivetouchd"

// assistiveTouchPath is the Path of the elements that stand for
// AssistiveTouch. The gateway knows them by it (assistiveTouchPath in
// internal/gateway/reach.go, which must say the same): it names their
// covers and keeps taps out of the menu.
const assistiveTouchPath = "com.apple.assistivetouchd"

// Limits for reading assistivetouchd's elements. On the iOS 27 Simulator
// its tree has 33 elements with the button and 37 with the menu. Its
// requests take turns with those of the app's walk on the same session,
// so the walk takes about twice as long as alone while that one runs.
var atLimits = walkLimits{MaxElements: 80, Budget: 3 * time.Second}

// atFirstList bounds the read's wait for the first list of the processes
// (a var for tests). The list itself goes on, for the next read.
var atFirstList = 2 * time.Second

const (
	// atRelist is how often the processes are listed again, for
	// assistivetouchd starting or ending.
	atRelist = 15 * time.Second
	// atListTimeout bounds a list apart from a read, as the process list
	// bounds its own (listProcesses).
	atListTimeout = 5 * time.Second
	// atWait bounds the wait for a read's look, once it has the app's tree.
	atWait = time.Second
	// atStale is how old a look of an earlier read may be.
	atStale = 10 * time.Second
	// atGiveUp is how many failures in a row leave a process alone for
	// atRecheck.
	atGiveUp = 2
	// atRecheck is how long a process is left alone after atGiveUp
	// failures in a row. A request for a daemon's element that never comes
	// drops the session, so asking at every read would cost each read a new
	// session; and a failed walk counted as the process's own may not have
	// been (ownFailure), so the pause ends.
	atRecheck = 2 * time.Minute
	// atButtonMax is the largest the button is either way, in points
	// (60x61 on the iOS 27 Simulator); the menu's panel is larger (296).
	atButtonMax = 100
	// atMinSide is the least either side of what AssistiveTouch shows, in
	// points.
	atMinSide = 8
)

// atAsker is what reading AssistiveTouch asks of a remoteAXService session
// (a *raxSession; a fake in tests).
type atAsker interface {
	appObject(ctx context.Context, pid int) (*axpObject, error)
	walkFrom(ctx context.Context, app *axpObject, lim walkLimits, stop *atomic.Bool) ([]raxElement, bool, error)
	alive() bool
}

// atLook is one walk of assistivetouchd's elements.
type atLook struct {
	pid      int
	els      []raxElement
	complete bool
	began    time.Time
}

// assistiveTouchWatch keeps track of AssistiveTouch for a Device.
type assistiveTouchWatch struct {
	mu       sync.Mutex
	pid      int           // assistivetouchd's process, 0 when it is not running
	listedAt time.Time     // when the processes were last listed
	listing  bool          // a list is under way
	app      *axpObject    // its application element, once had
	fails    map[int]int   // failures in a row, by process
	failedAt time.Time     // when the last of them was
	running  chan struct{} // closed when the look in flight ends
	last     *atLook       // the last look that ended
	menu     bool          // the menu's event went out, and the menu has not been seen closed since
	// list lists the processes (pid -> executable); Device.processPaths
	// unless a test sets it.
	list func(context.Context) (map[uint64]string, error)
}

// prepareAssistiveTouch begins a read's look at AssistiveTouch: the first
// time, it lists the processes for assistivetouchd (firstAssistiveTouchList;
// relistAssistiveTouch lists them again later), and it asks for the
// application element when it is not had yet. That request goes before the
// read's others: a daemon's element may not come (docs/notes/ios.md), and
// then the session answers nothing more. It returns a line for the read's
// trace when it asked, leaves the process alone or has no list yet, and
// whether the session must be dialed again for the read.
func (d *Device) prepareAssistiveTouch(ctx context.Context, rax atAsker) (note string, redial bool) {
	w := &d.at
	w.mu.Lock()
	first := w.listedAt.IsZero() && !w.listing
	w.listing = w.listing || first
	w.mu.Unlock()
	if first {
		if note := d.firstAssistiveTouchList(ctx); note != "" {
			return note, false
		}
	}
	w.mu.Lock()
	pid, had, fails, resting := w.pid, w.app != nil, w.fails[w.pid], w.resting()
	w.mu.Unlock()
	switch {
	case pid == 0:
		return "", false
	case resting:
		return fmt.Sprintf("AssistiveTouch: assistivetouchd (process %d) is left alone for now, after %d failures in a row", pid, fails), false
	case had || !rax.alive():
		return "", false
	}
	t := time.Now()
	// On its own deadline: a request cut short spoils the session as one
	// left unanswered does.
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), raxRequestTimeout+time.Second)
	app, err := rax.appObject(c, pid)
	cancel()
	took := time.Since(t)
	alive := rax.alive()
	w.mu.Lock()
	switch {
	case w.pid != pid:
		// assistivetouchd ended or started again meanwhile: the next read
		// asks for the new one's element.
	case err == nil:
		w.app = app
		delete(w.fails, pid)
	default:
		w.failed(pid, ownFailure(alive, took))
	}
	w.mu.Unlock()
	if err == nil {
		return fmt.Sprintf("AssistiveTouch is on: assistivetouchd's element (process %d) came in %v", pid, took.Round(time.Millisecond)), false
	}
	note = fmt.Sprintf("AssistiveTouch: no element for assistivetouchd (process %d) in %v: %v", pid, took.Round(time.Millisecond), err)
	if !alive {
		note += "; remoteAXService is dialed again"
	}
	return note, !alive
}

// ownFailure reports whether a failed request was the process's own
// failure: the phone answered without what was asked, and the session
// lives on, or it left the request unanswered for raxRequestTimeout, which
// ends the session. A session that something else broke refuses at once,
// which says nothing of the process. For a walk, took is the whole walk's:
// one that ran that long before the app's walk broke the session counts
// too, which atRecheck bounds.
func ownFailure(alive bool, took time.Duration) bool {
	return alive || took >= raxRequestTimeout
}

// failed counts a failure of process pid's requests, when it is the
// process's own. w.mu is held.
func (w *assistiveTouchWatch) failed(pid int, own bool) {
	if !own {
		return
	}
	if w.fails == nil {
		w.fails = map[int]int{}
	}
	w.fails[pid]++
	w.failedAt = time.Now()
}

// resting reports whether assistivetouchd is left alone: atGiveUp failures
// of its own in a row, the last less than atRecheck ago. w.mu is held.
func (w *assistiveTouchWatch) resting() bool {
	return w.fails[w.pid] >= atGiveUp && time.Since(w.failedAt) < atRecheck
}

// firstAssistiveTouchList lists the processes for the first time and waits
// up to atFirstList for the list, which the read's lookups count with its
// other lists (appLookups). The list runs apart from the read: cut short,
// it would close the kept connection to the app service (procConn: invoke
// closes a connection whose exchange was cut), so that the read's own list
// after its walk would dial again; and the read's deadline would not end a
// dial that hangs (dialTimeout). A list that comes later serves the next
// read. It returns a line for the trace when the list did not come in
// time.
func (d *Device) firstAssistiveTouchList(ctx context.Context) string {
	start := time.Now()
	done := d.listAssistiveTouchApart()
	t := time.NewTimer(atFirstList)
	defer t.Stop()
	var err error
	select {
	case err = <-done:
		lookupsOf(ctx).listed(time.Since(start), err)
		return ""
	case <-t.C:
		err = context.DeadlineExceeded
	case <-ctx.Done():
		err = ctx.Err()
	}
	took := time.Since(start)
	lookupsOf(ctx).listed(took, err)
	return fmt.Sprintf("AssistiveTouch: no process list in %v: the next read has it once it comes", took.Round(time.Millisecond))
}

// relistAssistiveTouch lists the processes again in the background, for
// assistivetouchd starting or ending, once atRelist has passed since the
// last list. A read calls it once it is done with the process list
// (observeRAX): the list goes on one kept connection to the app service
// (procConn), and a list asked for while another is read there takes a
// connection of its own, a handshake through the tunnel that would slow
// the read. For the same reason it leaves the list to a later read while
// another list is read on the kept connection.
func (d *Device) relistAssistiveTouch() {
	if d.processListBusy() {
		return
	}
	w := &d.at
	w.mu.Lock()
	due := !w.listing && !w.listedAt.IsZero() && time.Since(w.listedAt) >= atRelist
	w.listing = w.listing || due
	w.mu.Unlock()
	if due {
		d.listAssistiveTouchApart()
	}
}

// processListBusy reports whether a process list is read on the kept
// connection to the app service (procConn) now.
func (d *Device) processListBusy() bool {
	p := &d.procs
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.busy
}

// listAssistiveTouchApart lists the processes for assistivetouchd in the
// background, on a deadline of its own, and returns a channel that gets the
// list's error when it ends.
func (d *Device) listAssistiveTouchApart() <-chan error {
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), atListTimeout)
		defer cancel()
		done <- d.listAssistiveTouch(ctx)
	}()
	return done
}

// listAssistiveTouch finds assistivetouchd among the processes, and
// returns the list's error.
func (d *Device) listAssistiveTouch(ctx context.Context) error {
	w := &d.at
	list := w.list
	if list == nil {
		list = d.processPaths
	}
	procs, err := list(ctx)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.listing = false
	w.listedAt = time.Now()
	if err != nil {
		return err
	}
	pid := 0
	for p, exe := range procs {
		if strings.HasSuffix(exe, assistiveTouchExe) {
			pid = int(p)
		}
	}
	if pid != w.pid {
		w.pid, w.app, w.last, w.menu = pid, nil, nil, false
	}
	return nil
}

// kickAssistiveTouch starts a look at assistivetouchd's elements, unless
// one is under way, and returns a channel closed when the look in flight
// ends; nil when there is none, as its element is not had or the process
// is left alone. The look runs on its own deadline, as SpringBoard's does.
// A walk that fails keeps the element, which stays good across sessions,
// and counts against the process when the failure was its own.
func (d *Device) kickAssistiveTouch(rax atAsker) <-chan struct{} {
	w := &d.at
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running != nil {
		return w.running
	}
	if w.app == nil || w.resting() {
		return nil
	}
	pid, app := w.pid, w.app
	done := make(chan struct{})
	w.running = done
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), atLimits.Budget+2*raxRequestTimeout)
		defer cancel()
		began := time.Now()
		els, complete, err := rax.walkFrom(ctx, app, atLimits, nil)
		took, alive := time.Since(began), rax.alive()
		w.mu.Lock()
		switch {
		case w.pid != pid:
		case err == nil:
			w.last = &atLook{pid: pid, els: els, complete: complete, began: began}
			delete(w.fails, pid)
		default:
			w.failed(pid, ownFailure(alive, took))
		}
		w.running = nil
		w.mu.Unlock()
		close(done)
	}()
	return done
}

// assistiveTouchLook returns the look begun for the read, waiting up to
// wait for it to end, else the last look, if it is recent and began after
// Pinky's last input; nil when there is none.
func (d *Device) assistiveTouchLook(done <-chan struct{}, wait time.Duration) *atLook {
	if done == nil {
		return nil
	}
	t := time.NewTimer(wait)
	select {
	case <-done:
	case <-t.C:
	}
	t.Stop()
	w := &d.at
	w.mu.Lock()
	defer w.mu.Unlock()
	l := w.last
	if l == nil || l.pid != w.pid || l.began.Before(d.lastInputAt()) || time.Since(l.began) > atStale {
		return nil
	}
	return l
}

// atKind is what AssistiveTouch shows.
type atKind int

const (
	atNone    atKind = iota // nothing
	atButton                // its floating button
	atMenu                  // its menu, open
	atUnknown               // something else, left alone
)

// assistiveTouchShows says what assistivetouchd's elements show, and
// where, in points; sw and sh are the screen's size in points. What shows
// is what is visible and neither tiny nor the whole screen (assistivetouchd
// keeps several windows of the screen's size). Buttons that together are
// no larger than atButtonMax either way are the floating button, with the
// smallest thing that encloses them if that is no larger (a 60x61 point
// button in containers of its size on the iOS 27 Simulator). Buttons
// spread wider are the menu's items, and the panel is the smallest thing
// that encloses them (296x296 points there), unless that is far larger
// than the items: then the items' own box. Without a button, something
// small is taken for the button; anything else is unknown.
func assistiveTouchShows(els []raxElement, sw, sh float64) (atKind, axpRect) {
	var shown []axpRect
	var buttons axpRect
	n := 0
	for i, e := range els {
		f := e.Frame
		if i == 0 || !e.HasFrame || !e.Visible || f.W < atMinSide || f.H < atMinSide || (f.W >= 0.9*sw && f.H >= 0.9*sh) {
			continue
		}
		shown = append(shown, f)
		if e.Type == xcButton || e.Traits&traitButton != 0 || e.AXRole == axpRoleButton {
			if n == 0 {
				buttons = f
			} else {
				buttons = unionPoints(buttons, f)
			}
			n++
		}
	}
	small := func(r axpRect) bool { return r.W <= atButtonMax && r.H <= atButtonMax }
	switch {
	case len(shown) == 0:
		return atNone, axpRect{}
	case n == 0:
		all := shown[0]
		for _, r := range shown[1:] {
			all = unionPoints(all, r)
		}
		if small(all) {
			return atButton, all
		}
		return atUnknown, all
	}
	r := enclosing(shown, buttons)
	if small(buttons) {
		if small(r) {
			return atButton, r
		}
		return atButton, buttons
	}
	if r.W*r.H > 4*buttons.W*buttons.H {
		r = buttons
	}
	return atMenu, r
}

// enclosing returns the smallest of rs that encloses r, give or take a
// point, else r.
func enclosing(rs []axpRect, r axpRect) axpRect {
	best := r
	found := false
	for _, c := range rs {
		if c.X > r.X+1 || c.Y > r.Y+1 || c.X+c.W < r.X+r.W-1 || c.Y+c.H < r.Y+r.H-1 {
			continue
		}
		if !found || c.W*c.H < best.W*best.H {
			best, found = c, true
		}
	}
	return best
}

// unionPoints returns the smallest rectangle that holds a and b.
func unionPoints(a, b axpRect) axpRect {
	x0, y0 := math.Min(a.X, b.X), math.Min(a.Y, b.Y)
	x1, y1 := math.Max(a.X+a.W, b.X+b.W), math.Max(a.Y+a.H, b.Y+b.H)
	return axpRect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
}

// atScale returns the pixels per point of assistivetouchd's frames on the
// screen si describes the right way up: from its application element's
// frame, or front, the scale of the app in front, when that has none. ok
// is false when its frame is not the screen's (a quarter turn from it, or
// on a second display), which no read has seen.
func atScale(app raxElement, si screenInfo, front float64) (float64, bool) {
	if si.DisplayID >= 2 || si.Width <= 0 || si.Height <= 0 {
		return 0, false
	}
	if !app.HasFrame || app.Frame.W <= 0 || app.Frame.H <= 0 {
		return front, front > 0
	}
	if !near(app.Frame.W/app.Frame.H, float64(si.Width)/float64(si.Height)) {
		return 0, false
	}
	return float64(si.Width) / app.Frame.W, true
}

// atShown is what a read found of AssistiveTouch.
type atShown struct {
	kind atKind
	r    screen.Rect // the button, or the menu's panel, in pixels
}

// covers reports whether AssistiveTouch takes the touches on part of the
// screen, which r then is.
func (a atShown) covers() bool {
	return (a.kind == atButton || a.kind == atMenu) && !a.r.Empty()
}

// element is the element that stands for what AssistiveTouch shows: the
// button, which a tap opens the menu of, or the menu, without a place, so
// that no tap by ref goes into it.
func (a atShown) element() (screen.Element, bool) {
	switch {
	case !a.covers():
		return screen.Element{}, false
	case a.kind == atButton:
		return screen.Element{Role: screen.RoleButton, Label: "AssistiveTouch", Bounds: a.r, Source: screen.SourceTree, Path: assistiveTouchPath}, true
	}
	return screen.Element{Role: screen.RoleOther, Label: "AssistiveTouch menu", Source: screen.SourceTree, Path: assistiveTouchPath}, true
}

// outside returns the OCR lines that do not lie under what AssistiveTouch
// shows: the menu's items, which are not listed, and whatever the button
// hides. lines are normalized; w and h are the screen's size in pixels.
func (a atShown) outside(lines []ocrLine, w, h int) []ocrLine {
	if !a.covers() || len(lines) == 0 {
		return lines
	}
	out := lines[:0:0]
	for _, l := range lines {
		if !a.r.Contains(ocr.Rect(l, w, h).Center()) {
			out = append(out, l)
		}
	}
	return out
}

// atMenuText is the menu's event, r being its panel. It says where the
// panel lies, which no element shows, for the agent to close the menu as
// the gateway's refusals say (internal/gateway/reach.go, atMenuClose): on
// the iOS Simulator a tap outside the menu closed it and reached what lay
// there too. It names no step that commits anything
// (policy.mentionsCommit), so the policy does not take it for a question.
func atMenuText(r screen.Rect) string {
	return fmt.Sprintf("AssistiveTouch's menu is open over %d,%d to %d,%d. Pinky neither lists nor taps its items; to close it, tap a blank part of the screen outside it, as the tap may also reach what lies there.",
		r.X, r.Y, r.X+r.W, r.Y+r.H)
}

// assistiveTouchShown reads what AssistiveTouch shows from the read's look,
// on the screen si describes the right way up, front being the scale of
// the app in front. It returns the menu's event the first time a read finds
// the menu open, and a line for the read's trace.
func (d *Device) assistiveTouchShown(look *atLook, si screenInfo, front float64) (atShown, []screen.Event, string) {
	if look == nil || len(look.els) == 0 {
		return atShown{}, nil, ""
	}
	scale, ok := atScale(look.els[0], si, front)
	if !ok {
		return atShown{}, nil, fmt.Sprintf("AssistiveTouch: its frame %gx%g is not the screen's: left out", look.els[0].Frame.W, look.els[0].Frame.H)
	}
	kind, f := assistiveTouchShows(look.els, float64(si.Width)/scale, float64(si.Height)/scale)
	if kind == atNone && !look.complete {
		return atShown{}, nil, fmt.Sprintf("AssistiveTouch: nothing found in the %d elements read before the walk ended", len(look.els))
	}
	a := atShown{kind: kind, r: pixelRect(f, scale, si.Width, si.Height)}
	var evs []screen.Event
	w := &d.at
	w.mu.Lock()
	switch {
	case kind == atMenu && !w.menu:
		w.menu = true
		evs = append(evs, screen.Event{Kind: screen.EventDialog, Text: atMenuText(a.r)})
	case kind == atButton || kind == atNone:
		w.menu = false
	}
	w.mu.Unlock()
	switch kind {
	case atButton:
		return a, evs, fmt.Sprintf("AssistiveTouch shows its button at %d,%d %dx%d", a.r.X, a.r.Y, a.r.W, a.r.H)
	case atMenu:
		return a, evs, fmt.Sprintf("AssistiveTouch shows its menu at %d,%d %dx%d", a.r.X, a.r.Y, a.r.W, a.r.H)
	case atUnknown:
		return a, evs, fmt.Sprintf("AssistiveTouch shows something unknown at %gx%g points: left alone", f.W, f.H)
	}
	return a, evs, ""
}
