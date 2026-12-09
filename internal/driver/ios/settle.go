package ios

import (
	"context"
	"slices"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
)

// Settling watches the display stream (docs/notes/ios.md, "Settling"). The
// phone sends a frame each 1/60 s while the screen changes and for some
// seconds after, then only an RTCP report about once a second until the
// next change. A frame's size says how much changed: a still picture makes
// frames of one size, or of a few sizes that come back in turn while the
// encoder refreshes it; motion, and the encoder refining a picture that has
// just stopped, make new sizes. While an agent works, the frames' pictures
// tell a picture the encoder refines from one that moves (picture.go).
const (
	// settleQuiet is how long the picture must have held still.
	settleQuiet = 250 * time.Millisecond
	// settleMin is the least WaitSettled waits, so that a quiet stretch
	// right after the input proves nothing: a tap on a list row starts
	// moving the picture up to about 330 ms after touch-down, and over Wi-Fi
	// the first moving frame came up to 432 ms after a tap went out (525 ms
	// after a launch, while frames had paused: see settleIdle).
	settleMin = 500 * time.Millisecond
	// settleIdle is how long a stream must have sent no frame before its
	// silence counts as a phone with nothing to send rather than a network
	// holding packets back: over Wi-Fi, frames paused for up to 280 ms while
	// the picture moved.
	settleIdle = time.Second
	// settleRepeatMin is how many frames each of two windows needs before a
	// few sizes that come back in turn count as a still picture.
	settleRepeatMin = 6
)

// A screen that changes all the time, as a video or a live page does, never
// holds still, and every action on it would wait the whole limit. WaitSettle
// tells it from a screen that an action still changes by the frames before
// and after the action (docs/notes/ios.md, "Live screens").
const (
	// liveBefore is how long before the action's input the screen must
	// have changed all along.
	liveBefore = 2 * time.Second
	// liveMin is the least WaitSettle waits before it calls a screen live:
	// a tap's own change starts within about half a second, and in the
	// traces of testdata/settle its motion ended within 0.9 s of the input,
	// that of a tap that scrolled a list to its top within 1.5 s
	// (docs/notes/ios.md, "Live screens").
	liveMin = 1500 * time.Millisecond
	// liveQuiet is how long the screen must have changed as it did before
	// the action.
	liveQuiet = time.Second
)

// WaitSettled implements driver.Settler: it returns true once settleMin
// passed since the call and the picture held still for settleQuiet (see
// settleView.still).
func (d *Device) WaitSettled(ctx context.Context, limit time.Duration) (bool, error) {
	st, err := d.WaitSettle(ctx, limit, time.Time{})
	return st == driver.Settled, err
}

// WaitSettle implements driver.LiveSettler: it waits as WaitSettled does,
// and with since set also returns SettleLive once liveMin passed since the
// call and the screen changes all the time (settleView.live).
func (d *Device) WaitSettle(ctx context.Context, limit time.Duration, since time.Time) (driver.Settle, error) {
	start := time.Now()
	deadline := start.Add(limit)
	for {
		m, _, err := d.live(ctx)
		if err != nil {
			return driver.SettleTimeout, err
		}
		now := time.Now()
		if waited := now.Sub(start); waited >= settleMin {
			v := d.settleView(m, now, viewFrom(now, since))
			v.start = start
			if st, ok := v.decide(waited, since); ok {
				traceSettle("settled", now, func() string {
					if st == driver.SettleLive {
						return "live"
					}
					_, why := v.still()
					return why
				})
				return st, nil
			}
		}
		if now.After(deadline) {
			return driver.SettleTimeout, nil
		}
		if err := sleepCtx(ctx, 30*time.Millisecond); err != nil {
			return driver.SettleTimeout, err
		}
	}
}

// viewFrom is since when WaitSettle needs the frames at now: those of the
// last two settleQuiets for still, and with since set those from a
// settleQuiet before liveBefore before it for live.
func viewFrom(now, since time.Time) time.Time {
	if since.IsZero() {
		return now.Add(-2 * settleQuiet)
	}
	return since.Add(-liveBefore - settleQuiet)
}

// decide is WaitSettle's decision at v.now, waited after the call began:
// how the wait ends, or false to wait on.
func (v settleView) decide(waited time.Duration, since time.Time) (driver.Settle, bool) {
	if waited < settleMin {
		return driver.SettleTimeout, false
	}
	if still, _ := v.still(); still {
		return driver.Settled, true
	}
	if !since.IsZero() && waited >= liveMin {
		if live, _ := v.live(since); live {
			return driver.SettleLive, true
		}
	}
	return driver.SettleTimeout, false
}

// settleView reads what settling looks at on m, at now, with the frames
// that came since from.
func (d *Device) settleView(m *media, now, from time.Time) settleView {
	v := m.settleView(now, from)
	d.axMu.Lock()
	ax := d.ax
	d.axMu.Unlock()
	if ax != nil {
		v.axAt = ax.lastChange()
		v.launched = ax.lastFronted()
	}
	if n := d.lastLaunch.Load(); n != 0 && time.Unix(0, n).After(v.launched) {
		v.launched = time.Unix(0, n)
	}
	return v
}

// settleView is what settling reads of the stream at one moment.
type settleView struct {
	now      time.Time
	start    time.Time   // when the wait began; zero: long before now
	launched time.Time   // when an app last came up (pictureLaunch); zero when none did
	marks    []frameMark // the frames of the last moments, dropped ones too, oldest first
	lastMark time.Time   // when the newest frame came, dropped or not; zero before any
	lastRTP  time.Time   // when the newest video packet came
	lastRTCP time.Time   // when the newest RTCP report came
	alive    bool        // the phone still sends: a packet came within 2.5 s
	needKey  bool        // the stream drops frames until a key frame comes
	axAt     time.Time   // the newest accessibility change, zero when none
}

// still reports whether the picture held still for the settleQuiet up to
// v.now, and what showed it, or why not. It held still when, in that time,
// no accessibility change came, the stream dropped no frame and waits for
// no key frame, no frame is on its way, and
//
//   - the frames' pictures held still (pictureStill), when they tell;
//   - or at least three frames came, all of about one size (the encoder's
//     padding and rate control vary it by up to 2% or 64 bytes);
//   - or at least settleRepeatMin came, of a few sizes that came in the
//     settleQuiet before too (repeats): the encoder refreshes some still
//     pictures in a cycle of frames, which the first rule never accepts;
//   - or none came for settleIdle and an RTCP report came after the last
//     one (idle).
//
// Frames that pause while the picture moves, as they do over Wi-Fi, or
// that the stream dropped after losing packets, never count as still, nor
// do frames whose pictures moved, whatever their sizes.
func (v settleView) still() (bool, string) {
	from := v.now.Add(-settleQuiet)
	if v.axAt.After(from) {
		return false, "accessibility change"
	}
	if v.needKey {
		// What the screen shows is unknown until the key frame comes.
		return false, "waiting for a key frame"
	}
	if v.lastRTP.After(v.lastMark) && v.lastRTP.After(from) {
		return false, "frame on its way"
	}
	if still, why, ok := v.pictureStill(from); ok {
		return still, why
	}
	cur, lost := framesIn(v.marks, from, v.now)
	if lost {
		return false, "frames dropped"
	}
	if len(cur) == 0 {
		return v.idle()
	}
	prev, lost := framesIn(v.marks, from.Add(-settleQuiet), from)
	return stillFrames(cur, prev, lost)
}

// stillFrames reports whether the frames of one settleQuiet show a still
// picture, by the first two rules of settleView.still, given those of the
// settleQuiet before and whether the stream dropped any of them.
func stillFrames(cur, prev []frameMark, prevLost bool) (bool, string) {
	switch {
	case len(cur) < 3:
		return false, "few frames"
	case oneSize(cur):
		return true, "one size"
	case !prevLost && len(cur) >= settleRepeatMin && len(prev) >= settleRepeatMin && repeats(cur, prev):
		return true, "repeating sizes"
	}
	return false, "sizes change"
}

// liveRun is how many frames in a row live looks at for a still picture: a
// settleQuiet's worth at 60 frames a second. It counts frames, not time,
// because over Wi-Fi frames come in bunches.
const liveRun = 15

// live reports whether the screen changes all the time, as a video or a
// live page does, and why not. It does when it changed all along in the
// liveBefore before since, and changed alike in the last liveQuiet: in each,
// at least four and two liveRuns of frames came, no liveRun of them in a
// row made a still picture (stillFrames) or had mostly frames of one size
// (mostlyOneSize), and the mean size of a frame in every liveRun in a row
// of the last liveQuiet lies between half the least and half again the
// most it had before since. And no accessibility change came in the last
// liveQuiet, and from liveBefore before since on the stream dropped no
// frame and sent no key frame.
//
// A tap that opens a page, a sheet or a menu over a video makes frames of
// other sizes, or stops the change, until it is done. What changes the
// screen as it changed before, such as a list coasting over a video after
// a swipe, live cannot tell from the screen's own change, nor a long
// transition from one: the gateway asks it only after a tap or typing.
func (v settleView) live(since time.Time) (bool, string) {
	from, before := v.now.Add(-liveQuiet), since.Add(-liveBefore)
	switch {
	case v.axAt.After(from):
		return false, "accessibility change"
	case v.needKey:
		return false, "waiting for a key frame"
	}
	for _, f := range v.marks {
		switch {
		case !f.at.After(before):
		case f.lost:
			return false, "frames dropped"
		case f.key:
			return false, "key frame"
		}
	}
	fs, _ := framesIn(v.marks, time.Time{}, v.now)
	// after is the index of the first frame after t, or len(fs).
	after := func(t time.Time) int {
		if i := slices.IndexFunc(fs, func(f frameMark) bool { return f.at.After(t) }); i >= 0 {
			return i
		}
		return len(fs)
	}
	lo, hi, ok := changing(fs[:after(since)], after(before), 4)
	if !ok {
		return false, "not changing before the action"
	}
	nlo, nhi, ok := changing(fs, after(from), 2)
	switch {
	case !ok:
		return false, "not changing lately"
	case nlo < lo/2 || nhi > hi+hi/2:
		return false, "changing unlike before"
	}
	return true, "live"
}

// changing reports whether the frames fs[i:] changed the picture all along:
// at least runs liveRuns of them came, and no liveRun of them in a row made
// a still picture, with the liveRun before it (which may come from fs[:i]),
// or had mostly frames of one size. It returns the least and most mean size
// of a frame in those liveRuns.
func changing(fs []frameMark, i, runs int) (lo, hi int, ok bool) {
	if len(fs)-i < runs*liveRun {
		return 0, 0, false
	}
	for j := i; j+liveRun <= len(fs); j++ {
		run := fs[j : j+liveRun]
		if still, _ := stillFrames(run, fs[max(0, j-liveRun):j], false); still || mostlyOneSize(run) {
			return 0, 0, false
		}
		sum := 0
		for _, f := range run {
			sum += f.size
		}
		mean := sum / liveRun
		if !ok || mean < lo {
			lo = mean
		}
		hi, ok = max(hi, mean), true
	}
	return lo, hi, ok
}

// idle reports whether a stream that sent no frame in the last
// settleQuiet stopped because nothing changes. The phone stops sending
// frames a few seconds after the screen stops changing, but over Wi-Fi
// frames also pause for a few hundred milliseconds while it changes. So
// the silence must have lasted settleIdle, and an RTCP report must have
// come after the last frame: a network that held packets back would have
// held the report too.
func (v settleView) idle() (bool, string) {
	switch {
	case !v.alive:
		return false, "no stream"
	case !v.lastMark.IsZero() && v.now.Sub(v.lastMark) < settleIdle,
		!v.lastRTCP.After(v.lastMark):
		return false, "frames paused"
	}
	return true, "idle"
}

// framesIn returns the frames among marks that came after from until to,
// and whether the stream dropped any in that time.
func framesIn(marks []frameMark, from, to time.Time) (fs []frameMark, lost bool) {
	for _, f := range marks {
		if !f.at.After(from) || f.at.After(to) {
			continue
		}
		if f.lost {
			lost = true
			continue
		}
		fs = append(fs, f)
	}
	return fs, lost
}

// sameSize is how far apart the sizes of frames of one still picture may
// fall.
func sameSize(n int) int { return max(64, n/50) }

// oneSize reports whether frames are all of about one size.
func oneSize(fs []frameMark) bool {
	lo, hi := fs[0].size, fs[0].size
	for _, f := range fs[1:] {
		lo, hi = min(lo, f.size), max(hi, f.size)
	}
	return hi-lo <= sameSize(lo)
}

// mostlyOneSize reports whether at least two thirds of frames are of about
// one size (oneSize). The phone refreshes some still pictures, such as the
// root page of Settings, every few hundred milliseconds with a few frames
// that grow from small to large, and sends frames of about one size in
// between; the small frames' sizes do not come back, so stillFrames never
// calls such a picture still. Only live asks it: a picture that just began
// to move may also have mostly frames of one size.
func mostlyOneSize(fs []frameMark) bool {
	sizes := make([]int, len(fs))
	for i, f := range fs {
		sizes[i] = f.size
	}
	slices.Sort(sizes)
	need := (2*len(sizes) + 2) / 3
	for lo, hi := 0, 0; hi < len(sizes); hi++ {
		for sizes[hi]-sizes[lo] > sameSize(sizes[lo]) {
			lo++
		}
		if hi-lo+1 >= need {
			return true
		}
	}
	return false
}

// nearSize is how close the sizes of two frames come when the encoder
// refreshes a still picture in a cycle: they come back within a few bytes.
func nearSize(n int) int { return max(16, n/100) }

// repeats reports whether two runs of frames show the same few sizes, as
// when the encoder refreshes a still picture in a cycle of frames: each
// run's sizes fall into groups no wider than sameSize, at most half as
// many groups as frames, and every group of either run lies within
// nearSize of a group of the other. A moving picture, and one the encoder
// still refines, makes sizes that do not come back.
func repeats(a, b []frameMark) bool {
	ga, gb := sizeGroups(a), sizeGroups(b)
	return ga != nil && gb != nil && covers(ga, gb) && covers(gb, ga)
}

type sizeRange struct{ lo, hi int }

// sizeGroups sorts the sizes of frames into groups of sizes each within
// nearSize of the next. It returns nil when a group spans more than
// sameSize or there are more than half as many groups as frames.
func sizeGroups(fs []frameMark) []sizeRange {
	sizes := make([]int, len(fs))
	for i, f := range fs {
		sizes[i] = f.size
	}
	slices.Sort(sizes)
	var gs []sizeRange
	for _, s := range sizes {
		if n := len(gs); n > 0 && s-gs[n-1].hi <= nearSize(gs[n-1].hi) {
			if s-gs[n-1].lo > sameSize(gs[n-1].lo) {
				return nil
			}
			gs[n-1].hi = s
			continue
		}
		gs = append(gs, sizeRange{s, s})
	}
	if 2*len(gs) > len(fs) {
		return nil
	}
	return gs
}

// covers reports whether every group of a lies within nearSize of a group
// of b.
func covers(a, b []sizeRange) bool {
	for _, x := range a {
		if !slices.ContainsFunc(b, func(y sizeRange) bool {
			return x.lo-y.hi <= nearSize(y.hi) && y.lo-x.hi <= nearSize(x.hi)
		}) {
			return false
		}
	}
	return true
}

var _ driver.LiveSettler = (*Device)(nil)
