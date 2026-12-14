package ios

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/video"
)

// Settling by the picture (docs/notes/ios.md, "Settling by the picture").
// When the screen stops changing, the phone's encoder goes on refining its
// picture for seconds, in frames whose sizes change as much as those of
// motion: by sizes alone (settle.go), a page opened over Wi-Fi held still
// only 0.5 to 1.4 s after its picture had stopped. So while an agent works
// on the phone, a grader decodes the frames as they come, shrinks each
// picture to the mean luma of each of its 8×8 blocks (a thumbnail), and
// compares it with the picture before, as the decoder that graded the
// traces of testdata/settle did, and with the picture settleQuiet before,
// for a fade too slow for any two pictures in a row to show. The verdict
// goes on the frame's mark, where settleView.pictureStill reads it: a
// picture that changed keeps a wait going whatever the sizes say, and
// pictures that held still for pictureQuiet end it.
//
// The hardware decoder costs about 3 ms of CPU a frame on an M4 Pro, a
// sixth of a core while frames come, which they do for about 8 s after
// each change. Without FFmpeg or a hardware decoder, or when pictures take
// too long, the grader turns itself off; the sizes then decide alone, as
// they do whenever a frame's picture is unknown.

const (
	// pictureQuiet is how long the pictures must have held still, in the
	// phone's time, for them to end a wait: longer than settleQuiet, as the
	// picture pauses in the middle of what an action does. In the traces of
	// testdata/settle it held still for 451 ms between a page sliding back
	// and the page refreshing its rows (wifi2/04), for 414 ms in a back
	// key's slide while the network held frames back (wifi1/06), and for
	// 480 ms between the picture of how Clock last looked and its own
	// (wifi1/13). A quarter of a second would end each of those waits
	// early: in the replays of the traces that of wifi2/04, and that of
	// wifi1/13 when settling does not learn that Clock came up
	// (pictureLaunch); that of wifi1/06 only by the phone's clock, which
	// the replays lack.
	pictureQuiet = 600 * time.Millisecond
	// pictureMin is the least a wait lasts before pictures that held still
	// end it: an action's change starts within about half a second
	// (settleMin; in the traces of testdata/settle the first frame that
	// moved came up to 466 ms after the input, 525 ms after frames had
	// been dropped), and until it shows, the screen before it holds still
	// while the encoder refines its picture, which sizes never take for
	// still.
	pictureMin = 700 * time.Millisecond
	// pictureLaunch is how long after an app came up the pictures never
	// end a wait: after the phone answered Pinky's launch of it, or
	// reported it in the foreground, as after a tap on its icon or on a
	// link to it. The app shows how it last looked until it is up, then
	// its own picture, and in between the picture holds still for as long
	// as the app takes to start: 1040 ms for Settings over Wi-Fi
	// (wifi2/00). The frames' sizes decide meanwhile: they keep changing
	// while the encoder refines the picture that holds still.
	pictureLaunch = 2 * time.Second
	// pictureFresh is how recently the newest frame must have come for
	// its picture to show the screen as it is: frames come each 1/60 s
	// while the encoder works, and a longer gap may hold back frames that
	// moved.
	pictureFresh = 50 * time.Millisecond
	// pictureStep is the longest step in the phone's time from one frame
	// to the next across which their pictures still compare: frames come
	// each 1/60 s while the encoder works, and after a longer step what the
	// screen did meanwhile is unknown.
	pictureStep = 100 * time.Millisecond
	// pictureQueue is how many frames may wait for the grader. A frame
	// that finds the queue full makes it skip to the next key frame, and
	// pictureOverflows of them turn it off.
	pictureQueue     = 64
	pictureOverflows = 3
	// pictureBudget is the most time a picture may take the grader on
	// average, decoding included, before it turns itself off: about 4 ms
	// is usual (median 4.4 ms, 99th percentile 8.4 ms on an M4 Pro).
	pictureBudget = 8 * time.Millisecond
	// thumbScale is how many pixels of a picture, across and down, make
	// one of its thumbnail: a phone's 1136×2464 picture makes the 142×308
	// thumbnails the trace analysis compared.
	thumbScale = 8
	// thumbRing is how many thumbnails the grader keeps, for comparing a
	// picture with the one settleQuiet before: 400 ms of frames at 120 a
	// second.
	thumbRing = 48
)

// How pictures compare, in levels of full-range luma (0 to 255) of their
// thumbnails. A picture moved from the one before when more than movedShare
// of its thumbnail's pixels changed by more than movedLevels, or a square
// of 16×16 of them (128×128 of the picture's) by more than movedMean on
// average: the rule the traces of testdata/settle were graded by, under
// which the frames that only refine a still picture never moved. A picture
// drifted from the one settleQuiet before when a square of 8×8 of them
// grew lighter or darker by more than driftMean on average: a fade, which
// refining a picture does not do (it sharpens edges, and keeps the mean of
// a square).
const (
	movedLevels = 6
	movedShare  = 0.002
	movedMean   = 4
	driftMean   = 3
)

// pictureSoftware lets the grader decode in software, for tests on
// machines without a hardware decoder, and take as long as it needs: they
// check its verdicts, and on a busy machine it goes over pictureBudget.
var pictureSoftware bool

// picVerdict is what a frame's decoded picture tells settling.
type picVerdict uint8

const (
	picUnknown picVerdict = iota // not decoded (yet), or too little to compare it with
	picChanged                   // the picture changed from the one before
	picMoved                     // it changed or drifted within pictureQuiet before this frame
	picHeld                      // it held still for pictureQuiet up to this frame
)

func (v picVerdict) String() string {
	switch v {
	case picChanged:
		return "changed"
	case picMoved:
		return "moved"
	case picHeld:
		return "held"
	}
	return "unknown"
}

// picCmp is how a picture compares with an earlier one.
type picCmp uint8

const (
	cmpUnknown picCmp = iota // no earlier picture to compare with
	cmpSame
	cmpChanged
)

func (c picCmp) String() string {
	switch c {
	case cmpSame:
		return "same"
	case cmpChanged:
		return "changed"
	}
	return "unknown"
}

func cmpOf(changed bool) picCmp {
	if changed {
		return cmpChanged
	}
	return cmpSame
}

// pictureStill reports what the pictures of the frames that came in the
// settleQuiet after from tell settleView.still, if anything (ok):
//
//   - the picture moved when one of them changed from the picture before
//     it (picChanged), whatever the frames' sizes say;
//   - it held still when the newest came within pictureFresh and held
//     still for pictureQuiet up to its frame, in the phone's time
//     (picHeld), once the wait lasted pictureMin and pictureLaunch passed
//     since an app last came up.
//
// Otherwise they tell nothing, as when the stream dropped one of them or
// the newest is not graded (yet), and the frames' sizes decide. A frame
// that only follows a change (picMoved) tells nothing either: the change
// may have come before from, and the newest frame tells whether
// pictureQuiet passed since.
func (v settleView) pictureStill(from time.Time) (still bool, why string, ok bool) {
	var last frameMark
	for _, f := range v.marks {
		if !f.at.After(from) || f.at.After(v.now) {
			continue
		}
		switch {
		case f.lost:
			return false, "", false
		case f.pic == picChanged:
			return false, "picture moved", true
		}
		last = f
	}
	if last.pic != picHeld || v.now.Sub(last.at) > pictureFresh || v.now.Sub(v.start) < pictureMin ||
		v.now.Sub(v.launched) < pictureLaunch {
		return false, "", false
	}
	return true, "picture held still", true
}

// pictureRun follows a stream's pictures in order and tells for each
// whether the picture held still for pictureQuiet up to it, in the phone's
// time.
type pictureRun struct {
	started bool
	seq     uint64        // the frame of the last picture (frameMark.seq)
	pts     time.Duration // its time on the phone
	from    time.Duration // when the run of pictures that each compare with the one before began
	moved   time.Duration // when a picture last changed from the one before
	hasMove bool
}

// next takes the next picture: its frame's number, its time on the phone,
// how it compares with the picture before, and how with the picture
// settleQuiet before (its drift). A picture that changed from the one
// before counts as a change at its own time, even when the phone sent no
// frame for a while before it, and so does one that drifted. Only a change
// keeps a wait going whatever the sizes say (picChanged): how far refining
// a picture moves the mean of a square was never measured (the traces of
// testdata/settle do not tell), so a drift only keeps the pictures from
// ending a wait. A picture whose frame does not follow the last one's,
// that does not compare with it, or whose time steps back or further than
// pictureStep starts a new run, as what the screen did meanwhile is
// unknown. A picture held still once its run lasted pictureQuiet with no
// change, and it drifted from no picture.
func (r *pictureRun) next(seq uint64, pts time.Duration, prev, drift picCmp) picVerdict {
	if r.started && pts < r.pts {
		// The phone's clock went back: the last change belongs to another
		// time, and the new run tells what came since.
		r.hasMove = false
	}
	if !r.started || seq != r.seq+1 || pts < r.pts || pts-r.pts > pictureStep || prev == cmpUnknown {
		r.from = pts
	}
	if prev == cmpChanged || drift == cmpChanged {
		r.moved, r.hasMove = pts, true
	}
	r.started, r.seq, r.pts = true, seq, pts
	switch {
	case prev == cmpChanged:
		return picChanged
	case r.hasMove && pts-r.moved < pictureQuiet:
		return picMoved
	case pts-r.from >= pictureQuiet && drift == cmpSame:
		return picHeld
	}
	return picUnknown
}

// thumb is a picture shrunk to the mean luma of each of its
// thumbScale×thumbScale blocks, in full range.
type thumb struct {
	seq  uint64        // its frame (frameMark.seq)
	pts  time.Duration // the frame's time on the phone
	w, h int
	pix  []byte // h rows of w
}

// thumbs holds the latest thumbnails, for comparing each new one with
// those before it.
type thumbs struct {
	ring [thumbRing]thumb
	n    int // how many it holds
	next int // the slot of the next one
}

// add takes the slot of the next thumbnail, w×h, and returns it with its
// pixels to fill.
func (ts *thumbs) add(seq uint64, pts time.Duration, w, h int) *thumb {
	t := &ts.ring[ts.next]
	ts.next = (ts.next + 1) % thumbRing
	ts.n = min(ts.n+1, thumbRing)
	t.seq, t.pts, t.w, t.h = seq, pts, w, h
	if cap(t.pix) < w*h {
		t.pix = make([]byte, w*h)
	}
	t.pix = t.pix[:w*h]
	return t
}

// back returns the thumbnail i before the newest (the newest for 0), or
// nil.
func (ts *thumbs) back(i int) *thumb {
	if i < 0 || i >= ts.n {
		return nil
	}
	return &ts.ring[(ts.next-1-i+thumbRing)%thumbRing]
}

// lumaFull and lumaVideo map a block's mean luma to full range, from full
// range and from video range (16 to 235) respectively.
var lumaFull, lumaVideo = func() (full, vid [256]byte) {
	for i := range 256 {
		full[i] = byte(i)
		vid[i] = byte(min(max((i-16)*255+109, 0)/219, 255))
	}
	return full, vid
}()

// shrink writes the mean of each thumbScale×thumbScale block of a luma
// plane, stride bytes a row, into t's pixels, through lut; acc is scratch
// of t.w words. It sums eight samples at a time in 64-bit words.
func shrink(t *thumb, acc []uint64, plane []byte, stride int, lut *[256]byte) {
	const lanes = 0x00FF00FF00FF00FF
	acc = acc[:t.w]
	for by := 0; by < t.h; by++ {
		clear(acc)
		for r := range thumbScale {
			row := plane[(by*thumbScale+r)*stride:][:t.w*thumbScale]
			for bx := range acc {
				v := binary.LittleEndian.Uint64(row[bx*thumbScale:])
				acc[bx] += v&lanes + v>>8&lanes
			}
		}
		out := t.pix[by*t.w:][:t.w]
		for bx, a := range acc {
			s := a&0xFFFF + a>>16&0xFFFF + a>>32&0xFFFF + a>>48
			out[bx] = lut[(s+32)>>6]
		}
	}
}

// picDiff is how one thumbnail differs from an earlier one of its size.
type picDiff struct {
	share float64 // of their pixels that changed by more than movedLevels
	mean  float64 // the largest mean change of a square of 16×16 pixels
	drift float64 // the largest mean change, lighter or darker, of a square of 8×8
	abs   float64 // the largest mean change of a square of 8×8, either way (for traces)
}

func (d picDiff) moved() bool   { return d.share > movedShare || d.mean > movedMean }
func (d picDiff) drifted() bool { return d.drift > driftMean }

// diff tells how thumbnail b differs from a, both w×h. Its squares tile
// the thumbnail, with the last of each row and column flush with the edge,
// so that a change at an edge falls in one.
func diff(a, b []byte, w, h int) picDiff {
	var d picDiff
	n := 0
	for i := range a {
		if x := int(b[i]) - int(a[i]); x > movedLevels || x < -movedLevels {
			n++
		}
	}
	if len(a) > 0 {
		d.share = float64(n) / float64(len(a))
	}
	square := func(x0, y0, side int) (sum, abs int) {
		for y := y0; y < y0+side; y++ {
			ra, rb := a[y*w+x0:][:side], b[y*w+x0:][:side]
			for i := range ra {
				x := int(rb[i]) - int(ra[i])
				sum += x
				abs += max(x, -x)
			}
		}
		return sum, abs
	}
	for _, y := range edges(h, 16) {
		for _, x := range edges(w, 16) {
			_, abs := square(x, y, 16)
			d.mean = max(d.mean, float64(abs)/256)
		}
	}
	for _, y := range edges(h, 8) {
		for _, x := range edges(w, 8) {
			sum, abs := square(x, y, 8)
			d.drift = max(d.drift, float64(max(sum, -sum))/64)
			d.abs = max(d.abs, float64(abs)/64)
		}
	}
	return d
}

// edges returns where squares of side n start along a line of length w:
// every n, and the last flush with its end. A line shorter than n has none.
func edges(w, n int) []int {
	var out []int
	for x := 0; x+n <= w; x += n {
		out = append(out, x)
	}
	if len(out) > 0 && w%n != 0 {
		out = append(out, w-n)
	}
	return out
}

// grader decodes a stream's frames in a goroutine of its own (media.grade)
// and puts each picture's verdict on its frame's mark.
type grader struct {
	ch        chan gradeUnit
	needKey   bool        // frames skip it until a key frame comes (m.mu)
	overflows int         // frames that found its queue full (m.mu)
	off       atomic.Bool // it turned itself off
}

// gradeUnit is a frame on its way to the grader.
type gradeUnit struct {
	seq  uint64        // its frameMark.seq
	at   time.Time     // when it came
	pts  time.Duration // its time on the phone
	data []byte        // the frame, Annex B
	cfg  []byte        // with a key frame, the parameter sets to decode it with
	key  bool
}

// gradePictures starts or stops grading the stream's pictures. Starting
// asks the phone for a key frame to begin from.
func (m *media) gradePictures(on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch g := m.grader; {
	case on && g == nil && !m.stopped.Load():
		g = &grader{ch: make(chan gradeUnit, pictureQueue), needKey: true}
		m.grader = g
		go m.grade(g)
		go m.requestKeyFrame()
	case !on && g != nil:
		m.grader = nil
		close(g.ch)
	}
}

// feedLocked hands the grader a frame without holding up the receiver: a
// grader that falls behind skips to the next key frame, which it asks for,
// and one that keeps falling behind turns off. While it waits for a key
// frame, the frames that come instead ask for one again every keyRepeat:
// the phone may not answer a request while its screen holds still, and
// sends no frame then anyway (m.mu held).
func (m *media) feedLocked(g *grader, u gradeUnit) {
	if g.off.Load() {
		return
	}
	if g.needKey {
		if !u.key {
			if time.Since(m.lastFIR) >= keyRepeat {
				go m.requestKeyFrame()
			}
			return
		}
		g.needKey = false
	}
	if !u.key {
		u.cfg = nil
	}
	select {
	case g.ch <- u:
		return
	default:
	}
	g.needKey = true
	if g.overflows++; g.overflows >= pictureOverflows {
		g.off.Store(true)
		go logTo(m.log.Load()).Info("iphone: telling a still screen by frame sizes alone: the decoder fell behind", "times", g.overflows)
		return
	}
	go m.requestKeyFrame()
}

// noteVerdict puts a picture's verdict on its frame's mark.
func (m *media) noteVerdict(seq uint64, v picVerdict) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.frameLog) == 0 || seq < m.frameLog[0].seq {
		return
	}
	if i := seq - m.frameLog[0].seq; i < uint64(len(m.frameLog)) && m.frameLog[i].seq == seq {
		m.frameLog[i].pic = v
	}
}

// grade runs the grader g until its queue closes or it turns itself off.
// A frame's picture comes out of the decoder with the frame's number for
// its time stamp. After a frame the decoder refused, pictures are unknown
// until the next key frame, which it asks for.
func (m *media) grade(g *grader) {
	var (
		dec     *video.Decoder
		run     pictureRun
		ts      thumbs
		acc     []uint64
		pending []gradeUnit // frames sent to the decoder whose pictures have not come out
		skip    bool        // the decoder refused a frame: skip to a key frame
		cost    time.Duration
		pics    int
	)
	defer func() {
		if dec != nil {
			dec.Close()
		}
	}()
	off := func(why string, args ...any) {
		g.off.Store(true)
		logTo(m.log.Load()).Info("iphone: telling a still screen by frame sizes alone: "+why, args...)
	}
	for u := range g.ch {
		if skip && !u.key {
			continue
		}
		skip = false
		start := time.Now()
		opened := false
		if dec == nil {
			m.mu.Lock()
			codec := m.codec
			m.mu.Unlock()
			var err error
			if dec, err = video.NewDecoder(codec, video.DecoderOptions{Threads: 1, ConvertThreads: 1}); err != nil {
				off("no decoder", "err", err)
				return
			}
			opened = true
		}
		if u.cfg != nil {
			dec.Send(driver.Packet{Data: u.cfg, Config: true})
		}
		pending = append(pending, u)
		if len(pending) > 16 {
			pending = slices.Delete(pending, 0, len(pending)-16)
		}
		err := dec.Send(driver.Packet{Data: u.data, PTS: time.Duration(u.seq) * time.Microsecond, KeyFrame: u.key})
		for err == nil {
			pic, ok, rerr := dec.Receive()
			if rerr != nil || !ok {
				err = rerr
				break
			}
			if !pic.Hardware && !pictureSoftware {
				off("no hardware decoder")
				return
			}
			seq := uint64(pic.PTS / time.Microsecond)
			i := slices.IndexFunc(pending, func(p gradeUnit) bool { return p.seq == seq })
			if i < 0 {
				continue
			}
			p := pending[i]
			pending = slices.Delete(pending, 0, i+1)
			if gerr := m.gradePicture(dec, p, &run, &ts, &acc); gerr != nil {
				off("unreadable picture", "err", gerr)
				return
			}
		}
		if err != nil {
			skip, pending = true, pending[:0]
			m.mu.Lock()
			if m.grader == g {
				g.needKey = true
			}
			m.mu.Unlock()
			go m.requestKeyFrame()
			continue
		}
		if !opened {
			cost += (time.Since(start) - cost) / 16
			if pics++; pics >= 60 && cost > pictureBudget && !pictureSoftware {
				off("pictures take too long", "mean", cost.Round(100*time.Microsecond))
				return
			}
		}
	}
}

// gradePicture grades the decoder's last picture, that of frame u, against
// those before it, and puts the verdict on the frame's mark.
func (m *media) gradePicture(dec *video.Decoder, u gradeUnit, run *pictureRun, ts *thumbs, acc *[]uint64) error {
	var t *thumb
	err := dec.Luma(func(plane []byte, stride, w, h int, full bool) {
		if w < 2*thumbScale*thumbScale || h < 2*thumbScale*thumbScale {
			return
		}
		t = ts.add(u.seq, u.pts, w/thumbScale, h/thumbScale)
		if cap(*acc) < t.w {
			*acc = make([]uint64, t.w)
		}
		lut := &lumaVideo
		if full {
			lut = &lumaFull
		}
		shrink(t, *acc, plane, stride, lut)
	})
	if err == nil && t == nil {
		err = errors.New("picture too small")
	}
	if err != nil {
		return err
	}
	prev, drift := cmpUnknown, cmpUnknown
	var pd, dd picDiff
	if p := ts.back(1); p != nil && p.seq+1 == t.seq && p.w == t.w && p.h == t.h {
		pd = diff(p.pix, t.pix, t.w, t.h)
		prev = cmpOf(pd.moved())
	}
	var gap time.Duration
	for i := 1; ; i++ {
		r := ts.back(i)
		if r == nil {
			break
		}
		if r.pts <= t.pts-settleQuiet {
			if r.w == t.w && r.h == t.h {
				dd = diff(r.pix, t.pix, t.w, t.h)
				drift, gap = cmpOf(dd.drifted()), t.pts-r.pts
			}
			break
		}
	}
	v := run.next(u.seq, u.pts, prev, drift)
	m.noteVerdict(u.seq, v)
	traceSettle("pic", u.at, func() string {
		return fmt.Sprintf("%d %d %s %s %s share %.4f mean %.2f drift %.2f abs %.2f gap %d lag %d", u.seq, u.pts.Milliseconds(),
			v, prev, drift, pd.share, pd.mean, dd.drift, dd.abs, gap.Milliseconds(), time.Since(u.at).Milliseconds())
	})
	return nil
}
