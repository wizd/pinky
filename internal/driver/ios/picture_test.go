package ios

import (
	"context"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"math/rand/v2"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/video"
)

// TestPictureRun checks the verdicts pictureRun gives pictures that come
// each 16 ms, as the phone's do while its encoder works.
func TestPictureRun(t *testing.T) {
	const step = 16 * time.Millisecond
	type pic struct {
		prev, drift picCmp
		gap         int           // frames skipped before it
		pause       time.Duration // added to its time on the phone
	}
	same := pic{prev: cmpSame, drift: cmpSame}
	// play gives the verdicts on pics, the first at 0, and when each came.
	play := func(pics []pic) ([]picVerdict, []time.Duration) {
		var (
			r    pictureRun
			seq  uint64
			pts  time.Duration
			out  []picVerdict
			when []time.Duration
		)
		for i, p := range pics {
			seq += 1 + uint64(p.gap)
			if i > 0 {
				pts += time.Duration(1+p.gap)*step + p.pause
			}
			out = append(out, r.next(seq, pts, p.prev, p.drift))
			when = append(when, pts)
		}
		return out, when
	}
	still := func(n int) []pic {
		out := make([]pic, n)
		for i := range out {
			out[i] = same
		}
		return out
	}
	// first is when the first verdict v came, or -1.
	first := func(vs []picVerdict, when []time.Duration, v picVerdict, from int) time.Duration {
		for i := from; i < len(vs); i++ {
			if vs[i] == v {
				return when[i]
			}
		}
		return -1
	}

	t.Run("held still from the first picture", func(t *testing.T) {
		pics := still(60)
		pics[0].prev = cmpUnknown
		vs, when := play(pics)
		if vs[0] != picUnknown {
			t.Errorf("the first picture: %v, want unknown", vs[0])
		}
		if got := first(vs, when, picHeld, 0); got < pictureQuiet || got >= pictureQuiet+step {
			t.Errorf("held from %v, want once %v passed", got, pictureQuiet)
		}
	})

	t.Run("a change", func(t *testing.T) {
		pics := still(120)
		pics[50].prev = cmpChanged
		vs, when := play(pics)
		if vs[50] != picChanged {
			t.Fatalf("the picture that changed: %v", vs[50])
		}
		for i := 51; i < len(vs) && when[i]-when[50] < pictureQuiet; i++ {
			if vs[i] != picMoved {
				t.Fatalf("%v after the change: %v, want moved", when[i]-when[50], vs[i])
			}
		}
		if got := first(vs, when, picHeld, 50) - when[50]; got < pictureQuiet || got >= pictureQuiet+step {
			t.Errorf("held %v after the change, want %v", got, pictureQuiet)
		}
	})

	t.Run("a drift", func(t *testing.T) {
		pics := still(120)
		pics[50].drift = cmpChanged
		vs, when := play(pics)
		if vs[50] != picMoved {
			t.Errorf("the picture that drifted: %v, want moved", vs[50])
		}
		if got := first(vs, when, picHeld, 50) - when[50]; got < pictureQuiet || got >= pictureQuiet+step {
			t.Errorf("held %v after the drift, want %v", got, pictureQuiet)
		}
	})

	t.Run("no drift to tell", func(t *testing.T) {
		pics := still(60)
		for i := range pics {
			pics[i].drift = cmpUnknown
		}
		if vs, _ := play(pics); vs[len(vs)-1] != picUnknown {
			t.Errorf("with no picture to compare for a drift: %v, want unknown", vs[len(vs)-1])
		}
	})

	// Each of these starts a new run at picture 50: the pictures hold
	// still only pictureQuiet after it.
	for _, c := range []struct {
		name string
		edit func(p *pic)
	}{
		{"a frame the grader skipped", func(p *pic) { p.gap = 1 }},
		{"the phone's time stepped past pictureStep", func(p *pic) { p.pause = pictureStep }},
		{"no picture before to compare with", func(p *pic) { p.prev = cmpUnknown }},
	} {
		t.Run(c.name, func(t *testing.T) {
			pics := still(120)
			c.edit(&pics[50])
			vs, when := play(pics)
			if vs[49] != picHeld {
				t.Fatalf("before: %v, want held", vs[49])
			}
			if got := first(vs, when, picHeld, 50) - when[50]; got < pictureQuiet || got >= pictureQuiet+step {
				t.Errorf("held %v after, want %v", got, pictureQuiet)
			}
		})
	}

	t.Run("the phone's clock went back", func(t *testing.T) {
		var r pictureRun
		r.next(1, time.Second, cmpUnknown, cmpUnknown)
		r.next(2, time.Second+step, cmpChanged, cmpSame)
		// A new run long after the change by the old clock, which a
		// change before it must not hold up.
		var v picVerdict
		for i := range 40 {
			v = r.next(uint64(3+i), time.Duration(i)*step, cmpSame, cmpSame)
		}
		if v != picHeld {
			t.Errorf("%v after the clock went back: %v, want held", 39*step, v)
		}
	})
}

// TestPictureStill checks what settleView.pictureStill reads in the graded
// frames of the last settleQuiet.
func TestPictureStill(t *testing.T) {
	now := time.Unix(1e9, 0)
	at := func(ms int) time.Time { return now.Add(time.Duration(ms) * time.Millisecond) }
	// frames gives a frame each 16 ms from 400 ms before now up to last ms
	// before it (a negative number), graded v.
	frames := func(last int, v picVerdict) []frameMark {
		var out []frameMark
		for ms := -400; ms <= last; ms += 16 {
			out = append(out, frameMark{at: at(ms), size: 9000 + 7*ms, pic: v})
		}
		out[len(out)-1].at = at(last)
		return out
	}
	view := func(marks []frameMark) settleView {
		return settleView{now: now, start: at(-1000), marks: marks}
	}
	// held is a view of pictures that held still, edited by f.
	held := func(f func(v *settleView)) settleView {
		v := view(frames(-10, picHeld))
		f(&v)
		return v
	}
	mark := func(i int, f func(*frameMark)) func(v *settleView) {
		return func(v *settleView) { f(&v.marks[len(v.marks)+i]) }
	}
	cases := []struct {
		name     string
		v        settleView
		still    bool
		why      string
		tellsAny bool
	}{
		{"held still", held(func(*settleView) {}), true, "picture held still", true},
		{"a picture changed", held(mark(-5, func(f *frameMark) { f.pic = picChanged })), false, "picture moved", true},
		{"a picture changed before the settleQuiet", held(mark(-20, func(f *frameMark) { f.pic = picChanged })), true, "picture held still", true},
		{"a frame dropped", held(mark(-5, func(f *frameMark) { f.lost = true })), false, "", false},
		{"the newest is not graded yet", held(mark(-1, func(f *frameMark) { f.pic = picUnknown })), false, "", false},
		{"the newest follows a change", view(frames(-10, picMoved)), false, "", false},
		{"the newest came too long ago", view(frames(-int(pictureFresh/time.Millisecond)-10, picHeld)), false, "", false},
		{"no frames", view(nil), false, "", false},
		{"before pictureMin", held(func(v *settleView) { v.start = now.Add(-pictureMin + 10*time.Millisecond) }), false, "", false},
		{"an app came up within pictureLaunch", held(func(v *settleView) { v.launched = now.Add(-pictureLaunch + 10*time.Millisecond) }), false, "", false},
		{"an app came up pictureLaunch ago", held(func(v *settleView) { v.launched = now.Add(-pictureLaunch) }), true, "picture held still", true},
	}
	for _, c := range cases {
		still, why, ok := c.v.pictureStill(now.Add(-settleQuiet))
		if still != c.still || why != c.why || ok != c.tellsAny {
			t.Errorf("%s: (%v, %q, %v), want (%v, %q, %v)", c.name, still, why, ok, c.still, c.why, c.tellsAny)
		}
	}

	// Through settleView.still: the pictures decide over the sizes when
	// they tell, and the sizes when they do not.
	stream := func(size func(i int) int, v picVerdict) settleView {
		var marks []frameMark
		for i, ms := 0, -480; ms <= -4; i, ms = i+1, ms+16 {
			marks = append(marks, frameMark{at: at(ms), size: size(i), pic: v})
		}
		last := marks[len(marks)-1].at
		return settleView{now: now, start: at(-1000), marks: marks, lastMark: last, lastRTP: last.Add(-time.Millisecond),
			lastRTCP: at(-100), alive: true}
	}
	oneSize := func(int) int { return 10300 }
	refining := func(i int) int { return 9000 + 97*i }
	moved := stream(oneSize, picHeld)
	moved.marks[len(moved.marks)-3].pic = picChanged
	for _, c := range []struct {
		name  string
		v     settleView
		still bool
		why   string
	}{
		{"frames of one size whose picture moved", moved, false, "picture moved"},
		{"a picture the encoder refines", stream(refining, picHeld), true, "picture held still"},
		{"a picture the encoder refines, not graded", stream(refining, picUnknown), false, "sizes change"},
		{"frames of one size, not graded", stream(oneSize, picUnknown), true, "one size"},
	} {
		if still, why := c.v.still(); still != c.still || why != c.why {
			t.Errorf("%s: still %v (%s), want %v (%s)", c.name, still, why, c.still, c.why)
		}
	}
}

// TestSettleViewLaunched checks that settling learns when an app last came
// up, from Pinky's launches and from the accessibility daemon.
func TestSettleViewLaunched(t *testing.T) {
	a := &axSession{apps: map[string]*axApp{}, appsIn: make(chan struct{})}
	const clock = "com.apple.mobiletimer"
	came := func(id string, state uint64) bool {
		a.fronted.Store(0)
		a.noteApp(id, "", state, 0)
		return !a.lastFronted().IsZero()
	}
	if !came(clock, appForeground) {
		t.Error("an app that came to the foreground came up")
	}
	if came(clock, appForeground) {
		t.Error("an app already in the foreground came up again")
	}
	if came(clock, 4) {
		t.Error("an app that went to the background came up")
	}
	if !came(clock, appForeground) {
		t.Error("an app that came back to the foreground came up")
	}
	for _, id := range []string{springBoard, "com.apple.InputUI", "com.apple.WebKit.WebContent"} {
		if came(id, appForeground) {
			t.Errorf("%s came up", id)
		}
	}

	now := time.Now()
	d := &Device{}
	m := &media{started: now.Add(-time.Minute)}
	if v := d.settleView(m, now, now.Add(-time.Second)); !v.launched.IsZero() {
		t.Errorf("launched %v with no launch", v.launched)
	}
	d.lastLaunch.Store(now.Add(-3 * time.Second).UnixNano())
	if v := d.settleView(m, now, now.Add(-time.Second)); !v.launched.Equal(now.Add(-3 * time.Second)) {
		t.Errorf("launched %v, want Pinky's launch 3 s ago", v.launched)
	}
	a.fronted.Store(now.Add(-time.Second).UnixNano())
	d.ax = a
	if v := d.settleView(m, now, now.Add(-time.Second)); !v.launched.Equal(now.Add(-time.Second)) {
		t.Errorf("launched %v, want the app that came up 1 s ago", v.launched)
	}
	d.lastLaunch.Store(now.Add(-500 * time.Millisecond).UnixNano())
	if v := d.settleView(m, now, now.Add(-time.Second)); !v.launched.Equal(now.Add(-500 * time.Millisecond)) {
		t.Errorf("launched %v, want Pinky's launch 0.5 s ago", v.launched)
	}
}

// TestShrink checks the thumbnails against block means summed one sample
// at a time, from a plane with padding at the end of its rows.
func TestShrink(t *testing.T) {
	const w, h, stride = 6 * thumbScale, 4 * thumbScale, 6*thumbScale + 13
	r := rand.New(rand.NewPCG(1, 2))
	plane := make([]byte, stride*h)
	for i := range plane {
		plane[i] = byte(r.IntN(256))
	}
	var ts thumbs
	th := ts.add(1, 0, w/thumbScale, h/thumbScale)
	shrink(th, make([]uint64, th.w), plane, stride, &lumaFull)
	for by := range th.h {
		for bx := range th.w {
			sum := 0
			for y := range thumbScale {
				for x := range thumbScale {
					sum += int(plane[(by*thumbScale+y)*stride+bx*thumbScale+x])
				}
			}
			if want := byte((sum + thumbScale*thumbScale/2) / (thumbScale * thumbScale)); th.pix[by*th.w+bx] != want {
				t.Errorf("block %d,%d: %d, want %d", bx, by, th.pix[by*th.w+bx], want)
			}
		}
	}

	for i := range plane {
		plane[i] = 235
	}
	shrink(th, make([]uint64, th.w), plane, stride, &lumaVideo)
	if th.pix[0] != 255 {
		t.Errorf("video range white: %d, want 255", th.pix[0])
	}
	for in, want := range map[int]byte{0: 0, 16: 0, 126: 128, 235: 255, 255: 255} {
		if lumaVideo[in] != want {
			t.Errorf("video range %d: %d, want %d", in, lumaVideo[in], want)
		}
	}
	for i := 1; i < 256; i++ {
		if lumaVideo[i] < lumaVideo[i-1] || lumaFull[i] != byte(i) {
			t.Fatalf("luma tables at %d: video %d after %d, full %d", i, lumaVideo[i], lumaVideo[i-1], lumaFull[i])
		}
	}
}

// TestDiff checks how thumbnails compare.
func TestDiff(t *testing.T) {
	for _, c := range []struct {
		w, n int
		want []int
	}{
		{10, 4, []int{0, 4, 6}},
		{8, 4, []int{0, 4}},
		{3, 4, nil},
	} {
		if got := edges(c.w, c.n); !slices.Equal(got, c.want) {
			t.Errorf("edges(%d, %d) = %v, want %v", c.w, c.n, got, c.want)
		}
	}

	const w, h = 40, 40
	base := make([]byte, w*h)
	for i := range base {
		base[i] = byte(100 + i%7)
	}
	// with returns base with f applied to the pixels of the square of side
	// n at x, y.
	with := func(x0, y0, n int, f func(x, y int, p byte) byte) []byte {
		out := append([]byte(nil), base...)
		for y := y0; y < y0+n; y++ {
			for x := x0; x < x0+n; x++ {
				out[y*w+x] = f(x, y, out[y*w+x])
			}
		}
		return out
	}
	// checker changes the pixels of a square by d, lighter and darker in
	// turn, which keeps its mean.
	checker := func(d int) func(x, y int, p byte) byte {
		return func(x, y int, p byte) byte {
			if (x+y)%2 == 0 {
				return byte(int(p) + d)
			}
			return byte(int(p) - d)
		}
	}
	lighter := func(d int) func(x, y int, p byte) byte {
		return func(_, _ int, p byte) byte { return byte(int(p) + d) }
	}
	for _, c := range []struct {
		name           string
		b              []byte
		moved, drifted bool
	}{
		{"the same", base, false, false},
		{"one pixel", with(5, 5, 1, lighter(40)), false, false},
		{"a few pixels", with(5, 5, 2, lighter(7)), true, false},
		{"a square a little each way", with(0, 0, 16, checker(4)), false, false},
		{"a square a little more each way", with(0, 0, 16, checker(5)), true, false},
		{"a square at the edge", with(w-16, h-16, 16, checker(5)), true, false},
		{"a square lighter", with(8, 8, 8, lighter(4)), false, true},
		{"a square darker", with(8, 8, 8, lighter(-4)), false, true},
		{"a square a little lighter", with(8, 8, 8, lighter(3)), false, false},
	} {
		d := diff(base, c.b, w, h)
		if d.moved() != c.moved || d.drifted() != c.drifted {
			t.Errorf("%s: moved %v, drifted %v (%+v), want %v, %v", c.name, d.moved(), d.drifted(), d, c.moved, c.drifted)
		}
	}
}

// TestGradePictures runs the grader on a stream that FFmpeg encodes from
// made-up pictures, in real time: a square that moves for half a second,
// holds still for a second and a half, then the background fading lighter
// for half a second, too slowly for two pictures in a row to differ, and
// holding still again. The pictures change only while the square moves,
// hold still pictureQuiet after it stopped while the encoder refines them,
// and the fade keeps them from holding still until pictureQuiet after it
// ended.
//
// The pictures are drawn by their number, not by the clock, and their
// frames get the same times on the phone, as a phone stamps a frame with
// when its screen showed it. FrameStream stamps a frame when it leaves the
// encoder, which a slow computer (the Windows runner) did tens of
// milliseconds late and unevenly: the square then seemed to stop late, and
// the pictures held still too late for the test.
func TestGradePictures(t *testing.T) {
	if testing.Short() {
		t.Skip("encodes a stream in real time")
	}
	if err := video.Load(); err != nil {
		if errors.Is(err, video.ErrNotFound) {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg command to make a test stream")
	}
	defer func(was bool) { pictureSoftware = was }(pictureSoftware)
	pictureSoftware = true

	const (
		w, h, fps = 256, 512, 30
		moveEnd   = 500 * time.Millisecond
		fadeStart = 2000 * time.Millisecond
		fadeEnd   = 2500 * time.Millisecond
		end       = 4000 * time.Millisecond
	)
	// at is the n-th picture's time on the phone, and picAt the number of
	// the picture shown at d.
	at := func(n int) time.Duration { return time.Duration(n) * time.Second / fps }
	picAt := func(d time.Duration) int { return int(d * fps / time.Second) }
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	drawn := 0
	frame := func() image.Image {
		x := min(drawn, picAt(moveEnd)) * 128 / picAt(moveEnd)
		bg := 100 + 2*min(max(drawn-picAt(fadeStart), 0), picAt(fadeEnd-fadeStart))
		drawn++
		draw.Draw(img, img.Rect, image.NewUniform(color.Gray{byte(bg)}), image.Point{}, draw.Src)
		draw.Draw(img, image.Rect(32+x, 200, 96+x, 264), image.NewUniform(color.White), image.Point{}, draw.Src)
		return img
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := video.FrameStream(ctx, w, h, fps, frame)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	m := &media{codec: driver.H264}
	g := &grader{ch: make(chan gradeUnit, pictureQueue), needKey: true}
	m.grader = g
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.grade(g)
	}()
	pts := map[uint64]time.Duration{}
	var cfg []byte
	// The frames come one for each picture, in order (packetizer), and this
	// loop keeps up with them, so the stream drops none: the n-th frame
	// holds the n-th picture.
	n := 0
	for p := range s.Packets() {
		if p.Config {
			cfg = p.Data
			continue
		}
		pt := at(n)
		n++
		if pt > end {
			break
		}
		now := time.Now()
		m.mu.Lock()
		m.markLocked(frameMark{at: now, size: len(p.Data), key: p.KeyFrame})
		u := gradeUnit{seq: m.frameSeq, at: now, pts: pt, data: p.Data, key: p.KeyFrame}
		if p.KeyFrame {
			u.cfg = cfg
		}
		pts[u.seq] = pt
		m.feedLocked(g, u)
		m.mu.Unlock()
	}
	m.mu.Lock()
	m.grader = nil
	close(g.ch)
	m.mu.Unlock()
	<-done
	if g.off.Load() {
		t.Fatal("the grader turned itself off")
	}

	// count counts the frames graded v whose time on the phone lies in
	// [from, to].
	count := func(v picVerdict, from, to time.Duration) int {
		n := 0
		for _, f := range m.frameLog {
			if at := pts[f.seq]; f.pic == v && at >= from && at <= to {
				n++
			}
		}
		return n
	}
	var last, changed frameMark
	for _, f := range m.frameLog {
		switch {
		case f.pic == picChanged:
			changed = f
		case f.pic == picHeld && changed.seq != 0 && pts[f.seq]-pts[changed.seq] < pictureQuiet:
			t.Errorf("the picture at %v held still %v after one changed", pts[f.seq], pts[f.seq]-pts[changed.seq])
		}
		if f.pic != picUnknown {
			last = f
		}
	}
	const slack = 300 * time.Millisecond
	switch {
	case count(picChanged, 100*time.Millisecond, moveEnd-100*time.Millisecond) < 5:
		t.Error("the square moved, but few pictures changed")
	case count(picChanged, moveEnd+slack, fadeStart) > 0:
		t.Error("a picture changed while the square held still")
	case count(picHeld, moveEnd+pictureQuiet+100*time.Millisecond, fadeStart) < 3:
		t.Error("the square held still, but few pictures held still")
	case count(picHeld, fadeStart+slack/2, fadeEnd+pictureQuiet) > 0:
		t.Error("a picture held still while the background faded")
	case count(picChanged, fadeEnd+slack, end) > 0:
		t.Error("a picture changed after the fade")
	case last.pic != picHeld || pts[last.seq] < end-slack:
		t.Errorf("the last picture graded, at %v: %v, want held", pts[last.seq], last.pic)
	}
	if t.Failed() {
		for _, f := range m.frameLog {
			t.Logf("%4d %v %v", f.seq, pts[f.seq].Round(time.Millisecond), f.pic)
		}
	}
}
