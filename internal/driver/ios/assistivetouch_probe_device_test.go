//go:build device

package ios

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/screen"
	"github.com/DIYgod/pinky/internal/video"
)

// atSeconds returns PINKY_PROBE_SECONDS, else def.
func atSeconds(def int) int {
	if v, err := strconv.Atoi(os.Getenv("PINKY_PROBE_SECONDS")); err == nil && v > 0 {
		return v
	}
	return def
}

// atStartHold is how long atDevice waits for AssistiveTouch's button while
// looks at a running assistivetouchd find neither it nor the menu.
const atStartHold = time.Minute

// atReopenEvery is how often atPhone.follow tries to open the phone, at
// most.
const atReopenEvery = 10 * time.Second

// atPhone is the phone a test opened to wait for the person on, and to read
// once they are done. usbmuxd lists a phone that comes back, as after its
// USB link dropped for a moment, under a new entry, and a Device keeps the
// entry it was opened through, whose calls then fail ("no such device",
// usbmuxd's code 2). On 2026-12-06 the iPhone 13 mini on a cable was listed
// under a new entry several times in an hour, and each time the wait's
// calls failed until it ran out. Pinky's gateway opens a phone again once
// its calls fail with driver.ErrOffline; follow does the same for the
// tests, and also when usbmuxd lists the phone anew.
type atPhone struct {
	t     *testing.T
	info  driver.Info
	d     *Device   // the phone, once open
	tried time.Time // when follow last tried to open it
	err   error     // why that try failed
}

// atOpen returns the phone to open for a test (follow opens it), which is
// closed when the test ends.
func atOpen(t *testing.T, info driver.Info) *atPhone {
	p := &atPhone{t: t, info: info}
	t.Cleanup(func() {
		if p.d != nil {
			p.d.Close()
		}
	})
	return p
}

// follow opens the phone: the first time, and again when usbmuxd lists it
// under another entry than the one it was opened through, or when err, a
// call's on it, is driver.ErrOffline (its tunnel stopped). It tries at most
// once in atReopenEvery, and closes the phone it opened before once a new
// one is open. It reports whether it opened the phone, so that the caller
// drops what it holds from the one before, and an error when usbmuxd does
// not list the phone or the last try failed.
func (p *atPhone) follow(ctx context.Context, err error) (bool, error) {
	e, lerr := findEntry(p.info.ID, p.info.Connection == "wifi")
	if lerr != nil {
		return false, lerr
	}
	if p.d != nil && e.DeviceID == p.d.cur().base.DeviceID && !errors.Is(err, driver.ErrOffline) {
		return false, nil
	}
	if time.Since(p.tried) >= atReopenEvery {
		p.tried = time.Now()
		d, oerr := Open(ctx, p.info)
		if oerr == nil {
			if p.d != nil {
				p.d.Close()
			}
			p.d, p.err = d, nil
			b := d.cur().base
			p.t.Logf("opened the phone through usbmuxd's entry %d (%s)", b.DeviceID, b.Properties.ConnectionType)
			return true, nil
		}
		p.err = fmt.Errorf("open the phone: %w", oerr)
	}
	return false, p.err
}

// atDevice opens the phone for a look at AssistiveTouch that takes secs,
// once the phone is connected and unlocked and runs assistivetouchd. It
// returns a context for the look, the phone, its processes and
// assistivetouchd's pid. PINKY_PROBE_WAIT (a duration) waits that long for
// the person to plug the phone in, unlock it and turn AssistiveTouch on,
// reading only the lock state and the processes meanwhile, and with shown
// what assistivetouchd shows (atLookNow): launchd starts it on demand for
// Switch Control's services too, so it may run with AssistiveTouch off.
// With shown, a look that finds neither the button nor the menu holds the
// start until one finds either, for up to atStartHold, after which it goes
// ahead, as the look may be what is wrong; a look that cannot tell, as on a
// phone that does not answer for assistivetouchd, does not hold it. Calls
// that fail meanwhile are logged and do not end the wait, and the phone is
// opened again when usbmuxd lists it under a new entry (atPhone.follow); a
// wait that runs out says the last round's error, or <nil>. It logs
// axauditd's pid from the process lists when it changes (atAxauditd).
// PINKY_CONN ("wifi") opens it over that connection, as
// TestDeviceCaptureWait. The session is its own, not testDevice's, so that
// TestMain presses nothing afterwards: the tests press Home themselves,
// unless the phone locked, and a wait that ends without AssistiveTouch
// leaves the phone as it was, locked or in use for something else.
func atDevice(t *testing.T, secs int, shown bool) (context.Context, *atPhone, map[uint64]string, int) {
	t.Helper()
	id := os.Getenv("PINKY_DEVICE")
	if id == "" {
		t.Skip("PINKY_DEVICE not set")
	}
	wait, _ := time.ParseDuration(os.Getenv("PINKY_PROBE_WAIT"))
	ctx := ctxFor(t, wait+time.Duration(secs+120)*time.Second)
	ph := atOpen(t, driver.Info{ID: id, Platform: driver.IOS, Connection: os.Getenv("PINKY_CONN")})
	var (
		looked int        // the assistivetouchd looked at
		app    *axpObject // its element
		held   time.Time  // since when looks at it found neither the button nor the menu
		err    error      // the last round's, nil when it read what it needed
		logged string     // the error logged last
		ax     = -1       // axauditd's pid logged last, 0 when it was not running
	)
	for until := time.Now().Add(wait); ; time.Sleep(2 * time.Second) {
		pid, locked := 0, false
		var procs map[uint64]string
		opened, ferr := ph.follow(ctx, err)
		if err = ferr; err == nil {
			locked, err = ph.d.Locked(ctx)
		}
		if err == nil && !locked {
			procs, err = ph.d.processPaths(ctx)
		}
		switch {
		case err == nil:
			logged = ""
		case err.Error() != logged:
			logged = err.Error()
			t.Logf("waiting for the phone: %v", err)
		}
		for p, exe := range procs {
			if strings.HasSuffix(exe, assistiveTouchExe) {
				pid = int(p)
			}
		}
		if procs != nil {
			if p, line := atAxauditd(procs); p != ax {
				ax = p
				t.Log(line)
			}
		}
		if opened {
			app = nil // the element of the session before
		}
		if pid != looked {
			looked, app, held = pid, nil, time.Time{}
		}
		if pid != 0 && !shown {
			return ctx, ph, procs, pid
		}
		if pid != 0 {
			state, what := atLookNow(ctx, ph.d, pid, &app)
			switch {
			case state != atLookOff:
				t.Logf("assistivetouchd (process %d): %s", pid, what)
				return ctx, ph, procs, pid
			case held.IsZero():
				held = time.Now()
				t.Logf("assistivetouchd (process %d) runs, but %s: waiting up to %v for AssistiveTouch's button", pid, what, atStartHold)
			case time.Since(held) >= atStartHold:
				t.Logf("assistivetouchd (process %d): looks found neither the button nor the menu for %v (%s): going ahead, as the look may be what is wrong", pid, atStartHold, what)
				return ctx, ph, procs, pid
			}
		}
		if time.Now().After(until) {
			t.Fatalf("locked %v (%v), or assistivetouchd is not running or shows nothing: unlock the phone and turn AssistiveTouch on first", locked, err)
		}
	}
}

// atAxauditd returns axauditd's pid in procs, a process list, or 0 when it
// is not running, and a line on it for the log. A remoteAXService session
// left on the phone keeps SpringBoard busy until axauditd exits (#283),
// slowing the reads the tests time, so their waits log it. These tests end
// their sessions with the goodbye (raxSession.Close), and before a session
// the driver ends an axauditd that may hold one left without it
// (endOrphan), but a run that was killed, or a client without #283's fix,
// may still leave one. Open connects remoteAXService at once, in the
// background, so axauditd runs by the first list after it; whether the
// next test finds it under the same pid says whether it lived on after
// this one closed its session.
func atAxauditd(procs map[uint64]string) (int, string) {
	for p, exe := range procs {
		if isAXAuditd(exe) {
			return int(p), fmt.Sprintf("axauditd runs (process %d)", p)
		}
	}
	return 0, "axauditd is not running"
}

// atLookState is what a look at assistivetouchd found.
type atLookState int

const (
	atLookOn      atLookState = iota // its button or its menu shows
	atLookOff                        // a complete walk found neither
	atLookSilent                     // it left the request for its element unanswered
	atLookUnknown                    // the look could not tell
)

// atLookNow looks at what assistivetouchd (process pid) shows, as a read
// does, asking for its element first unless *app holds it, which it then
// does. It returns what it found, and a line on it for the log.
func atLookNow(ctx context.Context, d *Device, pid int, app **axpObject) (atLookState, string) {
	rax, err := d.raxReady(ctx)
	if err != nil {
		return atLookUnknown, fmt.Sprintf("remoteAXService: %v", err)
	}
	if *app == nil {
		t0 := time.Now()
		// On its own deadline, as a read asks (prepareAssistiveTouch): a
		// request cut short spoils the session as one left unanswered does.
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), raxRequestTimeout+time.Second)
		a, err := rax.appObject(c, pid)
		cancel()
		took := time.Since(t0)
		if err != nil {
			if ownFailure(rax.alive(), took) {
				return atLookSilent, fmt.Sprintf("no element for it in %v: %v", took.Round(time.Millisecond), err)
			}
			return atLookUnknown, fmt.Sprintf("no element for it, the session broken: %v", err)
		}
		*app = a
	}
	c, cancel := context.WithTimeout(ctx, atLimits.Budget+2*raxRequestTimeout)
	els, complete, err := rax.walkFrom(c, *app, atLimits, nil)
	cancel()
	if len(els) == 0 {
		*app = nil
		return atLookUnknown, fmt.Sprintf("its walk got no elements: %v", err)
	}
	si := d.screen()
	scale, ok := atScale(els[0], si, si.Scale)
	if !ok {
		return atLookUnknown, fmt.Sprintf("its frame %gx%g is not the screen's", els[0].Frame.W, els[0].Frame.H)
	}
	kind, f := assistiveTouchShows(els, float64(si.Width)/scale, float64(si.Height)/scale)
	switch {
	case kind == atButton:
		return atLookOn, fmt.Sprintf("its button shows, %gx%g points at %g,%g", f.W, f.H, f.X, f.Y)
	case kind == atMenu:
		return atLookOn, fmt.Sprintf("its menu shows, %gx%g points", f.W, f.H)
	case kind == atNone && complete:
		return atLookOff, fmt.Sprintf("neither its button nor its menu shows in its %d elements", len(els))
	case kind == atNone:
		return atLookUnknown, fmt.Sprintf("nothing in the %d elements read before its walk ended (%v)", len(els), err)
	}
	return atLookUnknown, fmt.Sprintf("something unknown shows, %gx%g points", f.W, f.H)
}

// TestDeviceAssistiveTouchProbe reads AssistiveTouch's elements through
// remoteAXService while Calculator is in front, for PINKY_PROBE_SECONDS
// (60). Turn AssistiveTouch on by hand first; meanwhile the person may drag
// its button or open and close its menu by hand. Each change of its tree is
// written to /tmp/pinky-ios-probe/assistivetouch.txt, with a screenshot
// from each service and a frame of the video next to it (delete them
// afterwards). It presses nothing but Home at the end, unless the phone
// locked, and never touches the button or its menu.
func TestDeviceAssistiveTouchProbe(t *testing.T) {
	secs := atSeconds(60)
	ctx, ph, procs, atPID := atDevice(t, secs, false)
	d := ph.d
	w := probeOut(t, "assistivetouch.txt")
	for pid, exe := range procs {
		if strings.Contains(exe, "Assistive") || strings.Contains(exe, "AccessibilityUIServer") {
			fmt.Fprintf(w, "process %d %s\n", pid, exe)
		}
	}
	t.Logf("AssistiveTouch is on (pid %d): opening Calculator", atPID)
	if err := d.Launch(ctx, "com.apple.calculator"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	rax, err := d.raxReady(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	t0 := time.Now()
	at, err := rax.appObject(c, atPID)
	cancel()
	if err != nil {
		t.Fatalf("assistivetouchd's application element: %v", err)
	}
	fmt.Fprintf(w, "assistivetouchd pid %d, application element %+v in %v\n", atPID, *at, time.Since(t0).Round(time.Millisecond))
	c, cancel = context.WithTimeout(ctx, 8*time.Second)
	if front, err := rax.frontmostApp(c); err == nil {
		fels, _, _ := rax.walkFrom(c, front, walkLimits{MaxElements: 120, Budget: 5 * time.Second}, nil)
		dumpRAX(w, "front app", fels)
	}
	cancel()
	decode := video.Load() == nil
	t.Logf("watching AssistiveTouch for %d s: drag its button or open its menu by hand now", secs)
	last := ""
	n := 0
	end := time.Now().Add(time.Duration(secs) * time.Second)
	for time.Now().Before(end) {
		rax, err := d.raxReady(ctx)
		if err != nil {
			fmt.Fprintf(w, "%s rax: %v\n", time.Now().Format("15:04:05.000"), err)
			time.Sleep(time.Second)
			continue
		}
		c, cancel := context.WithTimeout(ctx, 6*time.Second)
		t0 := time.Now()
		els, complete, err := rax.walkFrom(c, at, walkLimits{MaxElements: 80, Budget: 4 * time.Second}, nil)
		cancel()
		took := time.Since(t0)
		key := atSignature(els) + fmt.Sprint(err)
		if key != last {
			n++
			fmt.Fprintf(w, "\n## %d at %s: walk %v, %d elements, complete %v, err %v\n", n, time.Now().Format("15:04:05.000"), took.Round(time.Millisecond), len(els), complete, err)
			dumpRAX(w, "assistivetouchd", els)
			atPictures(ctx, d, w, n, decode)
			last = key
		}
		time.Sleep(500 * time.Millisecond)
	}
	// A locked phone is left as it is.
	if locked, err := d.Locked(ctx); err == nil && !locked {
		home(ctx, d)
	}
}

// TestDeviceAssistiveTouchRead reads Calculator as the agent's reads do,
// with AssistiveTouch on, every 700 ms for PINKY_PROBE_SECONDS (120), and
// checks what each read makes of AssistiveTouch: its button is listed and
// in Screen.Covered, no OCR text lies under it, and a 7 key whose middle
// the button covers keeps only its part beside the button. A 7 the button
// covers less of is listed whole, as the keyboard leaves such elements,
// and must keep its middle clear of the button. Each read that finds
// something new is logged; the whole read, assistivetouchd's elements,
// and pictures of the first reads with the button and with the menu go to
// /tmp/pinky-ios-probe (delete them afterwards).
//
// Turn AssistiveTouch on by hand first, with its button away from the 7:
// Calculator opens once a look finds the button (atDevice). Meanwhile drag
// the button onto the 7's left half and leave it there for a few seconds,
// then open its menu and close it again, by hand. When let go, the button
// moves to the nearest edge of the screen, so it rests against the left
// edge over the 7's left part, as in the report.
//
// With PINKY_AT_TAP=1 it taps the 7 as the read lists it, at its centre,
// once: when two reads in a row put the button at one place over part of
// the 7, the menu is closed, and that centre lies 10 points and 30 pixels
// or more from the button. The next read must find the menu closed and a 7 more in the
// display. It never touches the button or its menu, and presses Home at
// the end unless the phone locked.
//
// It logs how long the reads took and how many listed AssistiveTouch, and
// at the end what AssistiveTouch's look adds to a read (atTiming). A read
// that fails is logged, and the reads go on, on the phone opened again
// when usbmuxd lists it under a new entry (atPhone.follow).
func TestDeviceAssistiveTouchRead(t *testing.T) {
	secs := atSeconds(120)
	ctx, ph, _, atPID := atDevice(t, secs+120, true) // the reads, then atTiming's
	d := ph.d
	t.Logf("AssistiveTouch is on (pid %d): opening Calculator", atPID)
	if err := d.Launch(ctx, "com.apple.calculator"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	w := probeOut(t, "assistivetouch-read.txt")
	decode := video.Load() == nil
	tap := os.Getenv("PINKY_AT_TAP") == "1"
	margin := max(int(10*d.screen().Scale+0.5), 30)
	var (
		r      atRead
		last   string      // what the read before found, to log what changed
		full   screen.Rect // the 7's whole place, from a read with the button away from it
		prev   screen.Rect // the button's place in the read before
		near   string      // why the 7 was last not tapped
		tapped bool
		events int // events that said the menu is open
		seen   = map[string]bool{}
		times  []time.Duration // each read's, and its walk of the app's tree
		walks  []time.Duration
		listed int  // reads that listed AssistiveTouch's button or menu
		locked bool // the phone locked while atTiming read
	)
	defer func() {
		// A locked phone is left as it is.
		if !r.locked() && !locked {
			home(ctx, d)
		}
	}()
	t.Log("reading Calculator: drag AssistiveTouch's button onto the 7's left half and leave it there, then open and close its menu, by hand")
	for n, end := 0, time.Now().Add(time.Duration(secs)*time.Second); time.Now().Before(end); time.Sleep(700 * time.Millisecond) {
		n++
		var err error
		if r, err = readAT(ctx, d); err != nil {
			t.Logf("read %d: %v", n, err)
			if opened, _ := ph.follow(ctx, err); opened {
				d = ph.d
			}
			continue
		}
		if r.locked() {
			t.Logf("read %d: the phone is locked: stopping, and leaving it as it is", n)
			break
		}
		times, walks = append(times, r.st.Total), append(walks, r.st.Walk)
		if !r.button.Empty() || r.menu {
			listed++
		}
		// The 7 is whole while the button is not beside it: a 7 cut by the
		// button ends where the button begins.
		if !r.seven.Empty() && (r.button.Empty() || intersect(atGrow(r.button, 2), r.seven).Empty()) {
			full = r.seven
		}
		over := !r.button.Empty() && !full.Empty() && !intersect(r.button, full).Empty()
		events += r.menuEvents
		key := fmt.Sprint(r.button, r.menu, r.seven, r.s.Covered, r.menuEvents)
		if key != last {
			last = key
			t.Logf("read %d (%s, %v): button %v, menu %v (events %d), 7 at %v (whole %v), covered %v, display %q",
				n, r.st.Source, r.st.Total.Round(time.Millisecond), r.button, r.menu, r.menuEvents, r.seven, full, r.s.Covered, calcDisplay(r.s, full))
			for _, l := range r.trace {
				t.Logf("  %s", l)
			}
			atDumpRead(w, d, n, r)
			if !r.button.Empty() && !seen["button"] || r.menu && !seen["menu"] {
				atPictures(ctx, d, w, n, decode)
			}
		}
		if !r.button.Empty() {
			seen["button"] = true
			if !slices.Contains(r.s.Covered, r.button) {
				t.Errorf("read %d: the button at %v is not in Covered %v", n, r.button, r.s.Covered)
			}
			for _, e := range r.s.Elements {
				if e.Source == screen.SourceOCR && r.button.Contains(e.Bounds.Center()) {
					t.Errorf("read %d: OCR text %q at %v lies under the button at %v", n, e.Label, e.Bounds, r.button)
				}
			}
		}
		seen["menu"] = seen["menu"] || r.menu
		if over {
			seen["over"] = true
			// The read cuts the 7 only when the button covers its middle,
			// as it does under the keyboard: a 7 the button covers a corner
			// of is listed whole.
			switch {
			case r.button.Contains(full.Center()) && !intersect(r.seven, r.button).Empty():
				t.Errorf("read %d: the 7 at %v reaches under the button at %v, which covers its middle", n, r.seven, r.button)
			case !r.seven.Empty() && r.button.Contains(r.seven.Center()):
				t.Errorf("read %d: the 7 at %v has its middle under the button at %v", n, r.seven, r.button)
			}
		}
		stable := over && r.button == prev
		prev = r.button
		if !tap || tapped || !stable || r.menu || r.seven.Empty() {
			continue
		}
		p := r.seven.Center()
		if gap := atGap(r.button, p); gap < margin {
			if s := fmt.Sprintf("the 7 at %v has its centre %v only %d px from the button at %v: not tapped", r.seven, p, gap, r.button); s != near {
				near = s
				t.Logf("read %d: %s", n, s)
			}
			continue
		}
		before := calcDisplay(r.s, full)
		t.Logf("read %d: tapping the 7 at %v, the centre of %v (whole %v), with the button at %v", n, p, r.seven, full, r.button)
		if err := d.Tap(ctx, p, driver.TapOptions{}); err != nil {
			t.Fatalf("tap: %v", err)
		}
		tapped = true
		time.Sleep(time.Second)
		if r, err = readAT(ctx, d); err != nil {
			t.Fatalf("the read after the tap: %v", err)
		}
		atDumpRead(w, d, n, r)
		after := calcDisplay(r.s, full)
		switch {
		case r.menu:
			t.Fatal("the tap opened AssistiveTouch's menu")
		case after == before || !strings.HasSuffix(after, "7"):
			t.Errorf("the display shows %q after the tap, %q before; want a 7 more", after, before)
		default:
			t.Logf("the tap reached the 7: the display shows %q, %q before", after, before)
		}
	}
	t.Logf("seen %v, menu events %d, tapped %v", seen, events, tapped)
	if len(times) > 0 {
		med, slowest := atMedianMax(times)
		walk, _ := atMedianMax(walks)
		t.Logf("%d reads with AssistiveTouch on, %d of them listed it: median %v (the app's walk %v), slowest %v",
			len(times), listed, med.Round(time.Millisecond), walk.Round(time.Millisecond), slowest.Round(time.Millisecond))
	}
	if !r.locked() {
		locked = atTiming(t, ctx, d, 8)
	}
	if !seen["button"] {
		t.Error("no read listed AssistiveTouch's button")
	}
	if seen["menu"] && events == 0 {
		t.Error("the menu was listed, but no event said it is open")
	}
	switch {
	case !tap || tapped:
	case !seen["over"]:
		t.Error("PINKY_AT_TAP is set, but no read had the button over part of the 7")
	default:
		t.Error("PINKY_AT_TAP is set, but the 7 as read was never still and far enough from the button to tap: rest the button on less of the 7")
	}
}

// atRead is what a read of Calculator found.
type atRead struct {
	s          *screen.Screen
	st         ObserveStats
	button     screen.Rect // AssistiveTouch's button, when listed
	menu       bool        // AssistiveTouch's menu is listed
	menuEvents int         // events that say the menu is open
	seven      screen.Rect // Calculator's 7 key, when listed
	trace      []string    // the trace's lines on AssistiveTouch
}

// readAT reads the screen as the gateway does for the agent.
func readAT(ctx context.Context, d *Device) (atRead, error) {
	s, st, err := d.ObserveWithStats(ctx, driver.ObserveOptions{OCR: true})
	if err != nil {
		return atRead{}, err
	}
	r := atRead{s: s, st: st}
	for _, e := range s.Elements {
		switch {
		case e.Path == assistiveTouchPath && e.Label == "AssistiveTouch":
			r.button = e.Bounds
		case e.Path == assistiveTouchPath:
			r.menu = true
		case e.Role == screen.RoleButton && e.Label == "7" && e.ID != "StandardInputView":
			// Not the display, which shows a 7 once one is typed.
			r.seven = e.Bounds
		}
	}
	for _, ev := range s.Events {
		if strings.HasPrefix(ev.Text, "AssistiveTouch's menu is open over ") {
			r.menuEvents++
		}
	}
	for _, l := range st.Trace {
		if strings.Contains(l, "AssistiveTouch") {
			r.trace = append(r.trace, l)
		}
	}
	return r, nil
}

func (r atRead) locked() bool { return r.s != nil && r.s.Locked }

// atTiming measures what AssistiveTouch's look adds to a read: n reads
// with it and n with assistivetouchd left alone, as after atGiveUp
// failures of its own, taking turns, each once no look is under way, as
// for reads a few seconds apart. Left alone, a read does what it does with
// AssistiveTouch off, but for listing the processes, which it does either
// way. It logs the median and the slowest of each, and clears the failure
// count again. It reports whether the phone locked meanwhile, and stops
// then.
func atTiming(t *testing.T, ctx context.Context, d *Device, n int) (locked bool) {
	w := &d.at
	alone := func(on bool) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if !on {
			delete(w.fails, w.pid)
			return
		}
		if w.fails == nil {
			w.fails = map[int]int{}
		}
		w.fails[w.pid], w.failedAt = atGiveUp, time.Now()
	}
	defer alone(false)
	var with, without, withWalk, withoutWalk []time.Duration
	for i := range 2 * n {
		w.mu.Lock()
		running := w.running
		w.mu.Unlock()
		if running != nil {
			select {
			case <-running:
			case <-time.After(atLimits.Budget + 2*raxRequestTimeout):
			}
		}
		look := i%2 == 1
		alone(!look)
		time.Sleep(700 * time.Millisecond)
		r, err := readAT(ctx, d)
		switch {
		case err != nil:
			t.Logf("timing read %d: %v", i+1, err)
			continue
		case r.locked():
			t.Logf("timing read %d: the phone is locked: stopping, and leaving it as it is", i+1)
			return true
		case look:
			with, withWalk = append(with, r.st.Total), append(withWalk, r.st.Walk)
		default:
			without, withoutWalk = append(without, r.st.Total), append(withoutWalk, r.st.Walk)
		}
	}
	ms := func(x time.Duration) time.Duration { return x.Round(time.Millisecond) }
	wm, wx := atMedianMax(with)
	om, ox := atMedianMax(without)
	ww, _ := atMedianMax(withWalk)
	ow, _ := atMedianMax(withoutWalk)
	t.Logf("timing, taking turns: %d reads with AssistiveTouch's look, median %v (the app's walk %v), slowest %v; %d with assistivetouchd left alone, median %v (the app's walk %v), slowest %v; the look adds %v at the median",
		len(with), ms(wm), ms(ww), ms(wx), len(without), ms(om), ms(ow), ms(ox), ms(wm-om))
	return false
}

// atMedianMax returns the median of ds and the largest, 0 for none.
func atMedianMax(ds []time.Duration) (median, largest time.Duration) {
	if len(ds) == 0 {
		return 0, 0
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	return s[len(s)/2], s[len(s)-1]
}

// atDumpRead writes read n and the last look at assistivetouchd to w.
func atDumpRead(w *os.File, d *Device, n int, r atRead) {
	fmt.Fprintf(w, "\n## read %d at %s: %s in %v, complete %v, covered %v\n", n, time.Now().Format("15:04:05.000"), r.st.Source, r.st.Total.Round(time.Millisecond), r.st.Complete, r.s.Covered)
	dumpScreen(w, "screen", r.s.Elements)
	for _, ev := range r.s.Events {
		fmt.Fprintf(w, "event: %s\n", ev.Line())
	}
	for _, l := range r.st.Trace {
		fmt.Fprintf(w, "trace: %s\n", l)
	}
	d.at.mu.Lock()
	look := d.at.last
	d.at.mu.Unlock()
	if look != nil {
		dumpRAX(w, fmt.Sprintf("assistivetouchd, look of %s, complete %v", look.began.Format("15:04:05.000"), look.complete), look.els)
	}
}

// calcDisplay returns the text nearest above the 7 that holds a digit: the
// number Calculator shows above its keys.
func calcDisplay(s *screen.Screen, seven screen.Rect) string {
	if s == nil || seven.Empty() {
		return ""
	}
	text, bottom := "", -1
	for _, e := range s.Elements {
		b := e.Bounds.Y + e.Bounds.H
		if e.Bounds.Empty() || b > seven.Y || b <= bottom || !strings.ContainsAny(e.Label, "0123456789") {
			continue
		}
		text, bottom = e.Label, b
	}
	return text
}

// atGrow returns r grown by n pixels on each side.
func atGrow(r screen.Rect, n int) screen.Rect {
	return screen.Rect{X: r.X - n, Y: r.Y - n, W: r.W + 2*n, H: r.H + 2*n}
}

// atGap is how far p lies from r, in pixels along the farther axis; 0 when
// r holds it.
func atGap(r screen.Rect, p screen.Point) int {
	return max(r.X-p.X, p.X-(r.X+r.W), r.Y-p.Y, p.Y-(r.Y+r.H), 0)
}

// atSignature is what tells one of AssistiveTouch's trees from another.
func atSignature(els []raxElement) string {
	var b strings.Builder
	for _, e := range els {
		fmt.Fprintf(&b, "%d|%d|%#x|%v|%q|%q|%.0f,%.0f,%.0f,%.0f|%d\n", e.Type, e.AXRole, e.Traits, e.Visible, e.Label, e.Ident,
			e.Frame.X, e.Frame.Y, e.Frame.W, e.Frame.H, e.Children)
	}
	return b.String()
}

// atPictures saves a screenshot from each service and a frame of the video
// next to w, numbered n.
func atPictures(ctx context.Context, d *Device, w *os.File, n int, decode bool) {
	dir := filepath.Dir(w.Name())
	save := func(name string, b []byte, err error) {
		if err != nil {
			fmt.Fprintf(w, "%s: %v\n", name, err)
			return
		}
		p := filepath.Join(dir, fmt.Sprintf("at-%02d-%s.png", n, name))
		if err := os.WriteFile(p, b, 0o600); err != nil {
			fmt.Fprintf(w, "%s: %v\n", name, err)
			return
		}
		fmt.Fprintf(w, "%s: %s (%d bytes)\n", name, p, len(b))
	}
	d.shotMu.Lock()
	b, err := d.instrumentsShot(ctx)
	save("instruments", b, err)
	b, err = d.captureShot(ctx)
	save("capture", b, err)
	d.shotMu.Unlock()
	if !decode {
		fmt.Fprintln(w, "video: no decoder")
		return
	}
	img, err := videoFrame(ctx, d)
	var buf bytes.Buffer
	if err == nil {
		err = png.Encode(&buf, img)
	}
	save("video", buf.Bytes(), err)
}
