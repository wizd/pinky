package ios

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"strings"
	"time"
	"unicode"

	"github.com/DIYgod/pinky/internal/driver"
)

// A quarter turn the display info misses (GitHub issue #258). An iPhone 11
// Pro on iOS 27.2.1, over USB from Windows, read as portrait, 1125x2436,
// with Messages in landscape: the display info said rot0, while the app's
// frame from remoteAXService was 812x375 points and the phone's screenshot
// an upright 2436x1125. Elements came out at 1125/812 of where they were
// instead of 3 times, and taps, turned as rot0 says, changed nothing. Why
// the display info said rot0 is not known yet (docs/notes/ios.md,
// "Orientation").
//
// So on an iPhone's one screen, a read whose frontmost app fills the
// screen a quarter turn from the one the display info describes goes by
// the app: the screen is the app's way round, and its elements are placed
// at the app's scale. The display info is then in doubt. Which way the
// interface is turned, rot90 or rot270, nothing Pinky reads tells, and
// every gesture needs it, so none is sent (turnUnknownError). The person's
// touches on the mirror go from the video's own frame to the touch panel by
// nativeOrientation alone (Touch), whatever currentOrientation says, and
// keep working, as do typing, the keys other than back and opening apps.
// The video keeps the phone's turn; pictures for OCR come from the phone's
// screenshots, which are upright, not from video frames turned by it.
//
// A doubt holds for one reading of the display info: an orientation of one
// display. It ends when the phone says another orientation or moves to
// another display, when a read finds the app the way the display info
// says, or when the phone is found locked: the doubt was about the app in
// front, and a locked phone shows its lock screen.

// turnDoubt is display info in doubt: the orientation it says, of which
// display, and the frame of the app that disagreed, in points. It is not
// changed once made.
type turnDoubt struct {
	orient, key string
	frame       axpRect
	since       time.Time
}

// holds reports whether the doubt is about display info si.
func (t *turnDoubt) holds(si screenInfo) bool {
	return t != nil && t.orient == si.Orientation && t.key == si.Key
}

// uprightIn is si.upright(), turned a quarter more while doubt t holds for
// si: the screen the app in front fills.
func uprightIn(si screenInfo, t *turnDoubt) screenInfo {
	u := si.upright()
	if t.holds(si) {
		u.Width, u.Height = u.Height, u.Width
	}
	return u
}

// fills reports whether frame f, in points, fills a screen of w×h pixels
// the right way up: from its top left corner, the same way round, its
// sides in the screen's proportions within 3%. The point scale is left
// out: Display Zoom changes it.
func fills(f axpRect, w, h int) bool {
	if f.W <= 0 || f.H <= 0 || w <= 0 || h <= 0 || math.Abs(f.X) >= 1 || math.Abs(f.Y) >= 1 {
		return false
	}
	return (f.W > f.H) == (w > h) && near(f.W/f.H, float64(w)/float64(h))
}

// appAgrees reports whether a read's frontmost app fills the screen the
// way the display info si (in the display's own frame) describes it.
func appAgrees(app raxElement, si screenInfo) bool {
	u := si.upright()
	return app.HasFrame && fills(app.Frame, u.Width, u.Height)
}

// appTurned reports whether a read's frontmost app fills the screen si
// describes turned a quarter: landscape where the display info says
// portrait, or the other way round. A frame that is not the whole screen
// is neither this nor appAgrees, and tells nothing.
func appTurned(app raxElement, si screenInfo) bool {
	u := si.upright()
	return app.HasFrame && fills(app.Frame, u.Height, u.Width)
}

// isIPhone reports whether model, as driver.Info.Model names it
// (modelName), is an iPhone. On an iPad the app in front may share the
// screen or show in a window, so its frame does not tell the screen's way
// round.
func isIPhone(model string) bool { return strings.HasPrefix(model, "iPhone") }

// turnCheckable reports whether reads of display info si are checked
// against the app in front: on an iPhone's one screen, as iOS 27's display
// info describes it. A model with two screens (twoScreens) is left to
// turnRaxFrames, which reads its frames. A reply that lists several
// displays of an iPhone with one screen is checked: Pinky may have chosen
// one the app is not on.
func (d *Device) turnCheckable(si screenInfo) bool {
	if !isIPhone(d.info.Model) || si.DisplayID >= 2 || !d.hasDisplayInfo() {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.two
}

// turnInDoubt reports whether the display info Pinky goes by is in doubt.
func (d *Device) turnInDoubt() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.doubt != nil
}

// checkTurn compares the frontmost app of a remoteAX read with raw, the
// display info read alongside it, and returns the screen to place the read
// on, the right way up, with the doubt it is turned by (nil: none). began
// reports that this read began that doubt, which the read then writes down
// (logTurnDoubt).
func (d *Device) checkTurn(ctx context.Context, app raxElement, raw screenInfo) (si screenInfo, doubt *turnDoubt, began bool) {
	if !d.turnCheckable(raw) {
		d.endTurnDoubt("the phone is not one whose display info is checked")
		return raw.upright(), nil, false
	}
	switch {
	case appAgrees(app, raw):
		d.endTurnDoubt("a read found the app in front the way the display info says")
		return raw.upright(), nil, false
	case !appTurned(app, raw):
		si, doubt = d.uprightOf(raw)
		return si, doubt, false
	}
	if si, doubt = d.uprightOf(raw); doubt != nil {
		return si, doubt, false
	}
	// The tree and the display info were read side by side, and the person
	// may have turned the phone between the two: read both again first.
	if again, err := d.readDisplayNow(ctx); err == nil {
		raw = again
	}
	if f, err := d.frontFrame(ctx); err == nil {
		app = f
	}
	if !appTurned(app, raw) {
		si, doubt = d.uprightOf(raw)
		return si, doubt, false
	}
	return d.beginTurnDoubt(raw, app.Frame)
}

// uprightOf is uprightIn with the doubt there is, and that doubt when it
// holds for si.
func (d *Device) uprightOf(si screenInfo) (screenInfo, *turnDoubt) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.doubt.holds(si) {
		return uprightIn(si, d.doubt), d.doubt
	}
	return si.upright(), nil
}

// beginTurnDoubt doubts display info raw, which the app's frame disagreed
// with, unless the phone said something else meanwhile; it returns as
// checkTurn does.
func (d *Device) beginTurnDoubt(raw screenInfo, frame axpRect) (screenInfo, *turnDoubt, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.scr.Orientation != raw.Orientation || d.scr.Key != raw.Key {
		// The phone turned or moved meanwhile: the next read checks that.
		return raw.upright(), nil, false
	}
	if d.doubt.holds(raw) {
		return uprightIn(raw, d.doubt), d.doubt, false
	}
	d.doubt = &turnDoubt{orient: raw.Orientation, key: raw.Key, frame: frame, since: time.Now()}
	return uprightIn(raw, d.doubt), d.doubt, true
}

// endTurnDoubt lets go of the doubt, if any, and logs why.
func (d *Device) endTurnDoubt(why string) {
	d.mu.Lock()
	t := d.doubt
	d.doubt = nil
	d.mu.Unlock()
	d.loggedDoubtEnd(t, why)
}

// loggedDoubtEnd logs the end of doubt t (nil: none ended).
func (d *Device) loggedDoubtEnd(t *turnDoubt, why string) {
	if t == nil {
		return
	}
	d.logger().Info("iphone: the display info is believed again", "device", d.info.ID, "why", why,
		"doubted", orNone(t.orient), "for", time.Since(t.since).Round(time.Second))
}

// turnKnown returns turnUnknownError while the display info is in doubt and
// the phone still gives reason to; gestures call it before they send
// anything. It looks once more first, so that a person who locked the
// phone or turned it since the last read is not refused: a locked phone
// shows its lock screen, and an app in front the way the display info says
// ends the doubt. The looks are bounded by ctx alone: one ended early would
// leave remoteAXService's session broken (raxSession.request).
func (d *Device) turnKnown(ctx context.Context) error {
	d.mu.Lock()
	t, raw := d.doubt, d.scr
	d.mu.Unlock()
	if t == nil {
		return nil
	}
	if locked, err := d.Locked(ctx); err == nil && locked {
		d.endTurnDoubt("the phone is locked")
	} else if app, err := d.frontFrame(ctx); err == nil && appAgrees(app, raw) {
		d.endTurnDoubt("the app in front turned the way the display info says")
	}
	if d.turnInDoubt() {
		return turnUnknownError{}
	}
	return nil
}

// frontFrame reads the frame of the frontmost app from remoteAXService.
func (d *Device) frontFrame(ctx context.Context) (raxElement, error) {
	if d.appFrameFn != nil {
		return d.appFrameFn(ctx)
	}
	rax, err := d.raxReady(ctx)
	if err != nil {
		return raxElement{}, err
	}
	app, err := rax.frontmostApp(ctx)
	if err != nil {
		return raxElement{}, err
	}
	r, err := rax.request(ctx, axpRequest{
		Type: axpReqAttributes, Client: raxClientType, Object: app,
		Params: map[string]any{"attributes": []int{axpAttrFrame}},
	})
	if err != nil {
		return raxElement{}, err
	}
	ad, _ := r.Result.(axpDict)
	e, _ := raxElementFrom(app, ad, -1, 0)
	return e, nil
}

// turnUnknownError refuses a gesture while the display info is in doubt:
// nothing was sent. It is a driver.ErrUnsupported, which the gateway
// reports as an error after which nothing was done, not as an uncertain
// action.
type turnUnknownError struct{}

func (turnUnknownError) Error() string {
	return "the iPhone describes its screen a quarter turn off from the app in front (one portrait, the other landscape), " +
		"so Pinky cannot tell where a touch would land and sent none. Taps, swipes, drags and back stay refused until the two agree; " +
		"typing into the field that has focus, the other keys and opening apps still work. " +
		"Ask the person to hold the iPhone upright, then observe again; if that does not help, " +
		"they can report it with Help › Send Feedback… in Pinky"
}

func (turnUnknownError) Is(target error) bool { return target == driver.ErrUnsupported }

// maxReplyLog bounds a display info reply in the log.
const maxReplyLog = 4 << 10

// logTurnDoubt writes down, once, a doubt that a read began, so that a
// report tells why the display info was off (docs/notes/ios.md,
// "Orientation"): the display info's reply as the phone sent it, the
// display Pinky chose from it, the app's frame, the read's picture and
// where it came from ("" when the read took none), and how the reads of
// the display info went.
func (d *Device) logTurnDoubt(picture string) {
	d.mu.Lock()
	t, si, di, at, f := d.doubt, d.scr, d.dinfo, d.scrAt, d.readFail
	d.mu.Unlock()
	if t == nil {
		return
	}
	args := []any{"device", d.info.ID,
		"display", describeScreen(si),
		"app_frame", fmt.Sprintf("%gx%g at %g,%g points", t.frame.W, t.frame.H, t.frame.X, t.frame.Y),
		"displays", describeDisplays(di.Displays),
		"read_ago", time.Since(at).Round(time.Millisecond)}
	if picture != "" {
		args = append(args, "picture", picture)
	}
	if f.n > 0 {
		args = append(args, "failed_reads", f.n, "read_err", f.last.Error())
	}
	args = append(args, "reply", replyJSON(di.out, maxReplyLog))
	d.logger().Warn("iphone: the app in front is a quarter turn from the display info; going by the app, gestures refused", args...)
}

// pictureNote describes a read's picture for logTurnDoubt: its size and
// where it came from (ObserveStats.ShotFrom); "" without one.
func pictureNote(img image.Image, from string) string {
	if img == nil {
		return ""
	}
	b := img.Bounds()
	return fmt.Sprintf("%dx%d from the %s", b.Dx(), b.Dy(), from)
}

// describeScreen sums up the display Pinky goes by, for the log.
func describeScreen(si screenInfo) string {
	return fmt.Sprintf("id %d [%s], %dx%d, scale %g, currentOrientation %s, nativeOrientation %s",
		si.DisplayID, si.Key, si.Width, si.Height, si.Scale, orNone(si.Orientation), orNone(si.Native))
}

// orNone is s, or "(none)" for an empty s, for the log.
func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

// replyJSON renders a reply as compact JSON for the log, cut at limit
// bytes.
func replyJSON(out map[string]any, limit int) string {
	b, err := json.Marshal(out)
	s := string(b)
	if err != nil {
		s = fmt.Sprint(out)
	}
	return clip(s, limit)
}

// Display info reads that fail. Every caller of readDisplayNow goes on with
// the last description that worked, which is right for a read that fails
// now and then; but a phone whose reads all failed would keep an old one
// for good, with nothing in the log (GitHub issue #258). So failures are
// logged: the first of a run, each that says something new, and one every
// readFailEvery while they go on; and the read that works again.

// readFailEvery is how often failed reads that say nothing new are logged.
const readFailEvery = 5 * time.Minute

// readFails follows the display info reads that failed in a row.
type readFails struct {
	n        int             // failures since the last read that worked
	first    time.Time       // when the first of them came
	last     error           // the latest
	seen     map[string]bool // what they said (errKind)
	loggedAt time.Time
}

// maxErrKinds bounds the kinds of failure a run remembers.
const maxErrKinds = 16

// noteReadFailed counts a failed read and logs it when it is due, with the
// reply when the phone answered one Pinky could not read. Reads their
// caller gave up on, phones without display info (below iOS 27) and closed
// devices are left out.
func (d *Device) noteReadFailed(err error, reply map[string]any) {
	if errors.Is(err, context.Canceled) || !d.hasDisplayInfo() {
		return
	}
	kind := errKind(err)
	now := time.Now()
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	f := &d.readFail
	if f.n == 0 {
		*f = readFails{first: now, seen: map[string]bool{}}
	}
	f.n++
	f.last = err
	fresh := !f.seen[kind] && len(f.seen) < maxErrKinds
	if fresh {
		f.seen[kind] = true
	}
	due := fresh || now.Sub(f.loggedAt) >= readFailEvery
	if due {
		f.loggedAt = now
	}
	n, first, at := f.n, f.first, d.scrAt
	d.mu.Unlock()
	if !due {
		return
	}
	args := []any{"device", d.info.ID, "failures", n, "for", now.Sub(first).Round(time.Second),
		"read_ago", now.Sub(at).Round(time.Second), "err", err}
	if reply != nil {
		args = append(args, "reply", replyJSON(reply, maxReplyLog))
	}
	d.logger().Warn("iphone: display info read failed; going on with the last one read", args...)
}

// noteReadWorked ends a run of failed reads, and logs that it ended.
func (d *Device) noteReadWorked() {
	d.mu.Lock()
	f := d.readFail
	d.readFail = readFails{}
	d.mu.Unlock()
	if f.n > 0 {
		d.logger().Info("iphone: display info read again", "device", d.info.ID,
			"after_failures", f.n, "for", time.Since(f.first).Round(time.Second))
	}
}

// errKind is what an error says, without its digits: one that only counts
// on (a port, a duration) is the same kind.
func errKind(err error) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsDigit(r) {
			return -1
		}
		return r
	}, err.Error())
}
