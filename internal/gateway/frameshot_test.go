package gateway

import (
	"context"
	"errors"
	"image"
	"math"
	"os/exec"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/demo"
	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/video"
)

// noShot is a phone whose driver cannot take screenshots, as an Android
// background display cannot (screencap reaches physical displays only).
type noShot struct{ *demo.Device }

func (noShot) Screenshot(context.Context) (image.Image, error) { return nil, driver.ErrUnsupported }

type noShotProvider struct {
	*demo.Provider
	d noShot
}

func (p noShotProvider) Open(context.Context, string) (driver.Device, error) { return p.d, nil }

// TestScreenshotFromVideo gets a screenshot from the phone's video when
// its driver cannot take one, and it shows the screen.
func TestScreenshotFromVideo(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("needs ffmpeg for the demo phone's video")
	}
	if err := video.Load(); err != nil {
		t.Skip(err)
	}
	ctx := context.Background()
	dev := demo.NewDevice("pixel", "Pixel 9", driver.Android)
	dev.SetVideo(true)
	want, err := dev.Screenshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	g, err := New(Options{Providers: []driver.Provider{noShotProvider{demo.NewProvider(driver.Android, dev), noShot{dev}}},
		TrustNewAgents: true, NoScreenshots: true, DiscoverEvery: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	for deadline := time.Now().Add(5 * time.Second); len(g.Devices()) == 0 || g.Devices()[0].Status == DeviceOffline; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the phone did not come online")
		}
	}
	d, err := g.device("pixel")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	img, err := g.shotOf(ctx, d, noShot{dev}, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("a picture from the video in %v", time.Since(start).Round(time.Millisecond))
	wb, gb := want.Bounds(), img.Bounds()
	if gb.Dx() != wb.Dx()&^1 || gb.Dy() != wb.Dy()&^1 {
		t.Fatalf("picture %v, screen %v", gb, wb)
	}
	// The video is compressed: compare colors loosely at a few points.
	var diff, n int
	for _, f := range [][2]float64{{0.25, 0.2}, {0.5, 0.5}, {0.75, 0.8}, {0.5, 0.1}, {0.2, 0.9}} {
		x, y := int(f[0]*float64(gb.Dx())), int(f[1]*float64(gb.Dy()))
		r1, g1, b1, _ := want.At(wb.Min.X+x, wb.Min.Y+y).RGBA()
		r2, g2, b2, _ := img.At(x, y).RGBA()
		diff += absDiff(r1, r2) + absDiff(g1, g2) + absDiff(b1, b2)
		n += 3
	}
	if avg := diff / n >> 8; avg > 40 {
		t.Errorf("the picture differs from the screen by %d on average", avg)
	}
}

func absDiff(a, b uint32) int {
	if a > b {
		return int(a - b)
	}
	return int(b - a)
}

// frameFirst is a phone whose driver prefers pictures from the video
// (driver.FrameShooter), as an iPhone over Wi-Fi does.
type frameFirst struct {
	*demo.Device
	ok           bool
	asked, shots int
}

func (f *frameFirst) ScreenshotFromFrame(ctx context.Context, frame func(context.Context) (image.Image, error)) (image.Image, bool) {
	f.asked++
	if frame == nil || !f.ok {
		return nil, false
	}
	return image.NewRGBA(image.Rect(0, 0, 3, 7)), true
}

func (f *frameFirst) Screenshot(context.Context) (image.Image, error) {
	f.shots++
	return image.NewRGBA(image.Rect(0, 0, 5, 5)), nil
}

// TestShotFromFrameFirst: a driver that prefers the video gets asked first,
// and a screenshot is taken only when it has no picture.
func TestShotFromFrameFirst(t *testing.T) {
	g, d := &Gateway{}, &device{id: "iphone"}
	f := &frameFirst{Device: demo.NewDevice("iphone", "iPhone", driver.IOS), ok: true}
	img, err := g.shotOf(context.Background(), d, f, false)
	if err != nil || img.Bounds().Dx() != 3 || f.asked != 1 || f.shots != 0 {
		t.Fatalf("from the video: %v, %v, asked %d, screenshots %d", img, err, f.asked, f.shots)
	}
	f.ok = false
	img, err = g.shotOf(context.Background(), d, f, false)
	if err != nil || img.Bounds().Dx() != 5 || f.asked != 2 || f.shots != 1 {
		t.Fatalf("no frame: %v, %v, asked %d, screenshots %d", img, err, f.asked, f.shots)
	}
}

// shotTest sets up a test of pictures from the video: a phone whose stream
// the test feeds, the test stream's packets, and each packet's picture.
func shotTest(t *testing.T) (*Gateway, *videoDev, []driver.Packet, []*image.RGBA) {
	t.Helper()
	if err := video.Load(); err != nil {
		t.Skip(err)
	}
	v := newVideoDev("pixel")
	pkts := testPackets(t)
	return newVideoGateway(t, v), v, pkts, testPictures(t, pkts)
}

// testPictures decodes pkts in order and returns each packet's picture,
// nil for configuration packets.
func testPictures(t *testing.T, pkts []driver.Packet) []*image.RGBA {
	t.Helper()
	dec, err := video.NewDecoder(driver.H264, video.DecoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	pics := make([]*image.RGBA, len(pkts))
	for i, p := range pkts {
		if err := dec.Send(p); err != nil {
			t.Fatalf("packet %d: %v", i, err)
		}
		for {
			pic, ok, err := dec.Receive()
			if err != nil {
				t.Fatalf("packet %d: %v", i, err)
			}
			if !ok {
				break
			}
			img := image.NewRGBA(image.Rect(0, 0, pic.Width, pic.Height))
			if err := dec.Convert(img); err != nil {
				t.Fatal(err)
			}
			pics[i] = img
		}
		if pics[i] == nil && !p.Config {
			t.Fatalf("no picture from packet %d", i)
		}
	}
	return pics
}

// pictureOf returns which of pics img is: the index of the closest, and
// the mean difference of a color channel from it and from the next closest.
func pictureOf(pics []*image.RGBA, img image.Image) (best int, d, next float64) {
	best, d, next = -1, math.Inf(1), math.Inf(1)
	got, ok := img.(*image.RGBA)
	if !ok {
		return best, d, next
	}
	for i, p := range pics {
		if p == nil || p.Rect != got.Rect {
			continue
		}
		var sum int
		for j := 0; j < len(p.Pix); j += 4 {
			for c := j; c < j+3; c++ {
				sum += absDiff(uint32(p.Pix[c]), uint32(got.Pix[c]))
			}
		}
		switch m := float64(sum) / float64(len(p.Pix)/4*3); {
		case m < d:
			best, d, next = i, m, d
		case m < next:
			next = m
		}
	}
	return best, d, next
}

// wantPicture fails unless img is packet want's picture.
func wantPicture(t *testing.T, pics []*image.RGBA, img image.Image, want int) {
	t.Helper()
	got, d, next := pictureOf(pics, img)
	if got != want || d > 2 || next <= d {
		t.Fatalf("the picture is packet %d's (off by %.2f, the next closest by %.2f), want packet %d's", got, d, next, want)
	}
}

// keyFrames returns the indices of pkts' key frames.
func keyFrames(pkts []driver.Packet) []int {
	var keys []int
	for i, p := range pkts {
		if p.KeyFrame {
			keys = append(keys, i)
		}
	}
	return keys
}

// openMirror opens the mirror of the phone's stream, and returns it and the
// phone's stream, which the test feeds.
func openMirror(t *testing.T, g *Gateway, v *videoDev) (driver.Stream, *feedStream) {
	t.Helper()
	mirror, err := g.Stream(context.Background(), "pixel", driver.StreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mirror.Close() })
	return mirror, v.open(t)
}

// mirrorWithBurst opens the mirror and feeds it the stream's start: the
// configuration, the first key frame (at index k) and the four pictures
// after it. Packets k+5 and k+6 are pictures too.
func mirrorWithBurst(t *testing.T, g *Gateway, v *videoDev, pkts []driver.Packet) (src *feedStream, k int) {
	t.Helper()
	k = keyFrames(pkts)[0]
	for _, p := range pkts[k+1 : k+7] {
		if p.Config || p.KeyFrame {
			t.Fatal("the test stream has a key frame within seven pictures of its first")
		}
	}
	mirror, src := openMirror(t, g, v)
	for _, p := range pkts[:k+5] {
		src.send(p)
	}
	// Once the mirror has them, the hub keeps them for late members.
	for range pkts[:k+5] {
		recv(t, mirror)
	}
	return src, k
}

// waitQueued waits until n packets wait in v's channel.
func waitQueued(t *testing.T, v *viewer, n int) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); len(v.out) < n; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d packets reached the viewer", len(v.out), n)
		}
	}
}

// TestFrameShotMovingScreen: a screen that keeps moving sends a picture
// every frame and no key frame but the first. frameShot opens the stream
// and returns the key frame it starts with, without waiting for another
// or asking for one (an Android phone restarts its encoder for that).
func TestFrameShotMovingScreen(t *testing.T) {
	g, v, pkts, pics := shotTest(t)
	k := keyFrames(pkts)[0]
	var moving []driver.Packet
	for _, p := range pkts[k+1:] {
		if p.Config || p.KeyFrame {
			break
		}
		moving = append(moving, p)
	}
	type result struct {
		img image.Image
		err error
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		img, err := g.frameShot(context.Background(), "pixel", v)
		done <- result{img, err}
	}()
	src := v.open(t)
	for _, p := range pkts[:k+1] {
		src.send(p)
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			case <-time.After(15 * time.Millisecond):
			}
			if !src.send(moving[n%len(moving)]) {
				return
			}
		}
	}()
	var r result
	select {
	case r = <-done:
	case <-time.After(2 * frameShotTimeout):
		t.Fatal("no picture")
	}
	took := time.Since(start)
	close(stop)
	<-stopped
	if r.err != nil {
		t.Fatal(r.err)
	}
	wantPicture(t, pics, r.img, k)
	if took > time.Second {
		t.Errorf("a picture of a moving screen took %v", took)
	}
	if n := src.keyRequests(); n != 0 {
		t.Errorf("asked the phone for %d key frames", n)
	}
}

// TestFrameShotSkipsToLiveKeyFrame: frameShot joins the mirror's stream
// late. It asks the phone for a key frame and, once the answer comes,
// skips the pictures from before it joined.
func TestFrameShotSkipsToLiveKeyFrame(t *testing.T) {
	g, v, pkts, pics := shotTest(t)
	src, _ := mirrorWithBurst(t, g, v, pkts)
	ctx := context.Background()
	sv, err := g.watchShot(ctx, "pixel", v)
	if err != nil {
		t.Fatal(err)
	}
	// The phone's answer: its configuration and a key frame.
	k2 := keyFrames(pkts)[1]
	from := k2
	for from > 0 && pkts[from-1].Config {
		from--
	}
	answer := pkts[from : k2+1]
	for _, p := range answer {
		src.send(p)
	}
	waitQueued(t, sv, len(answer))
	img, note, err := newestFrame(ctx, sv)
	if err != nil {
		t.Fatal(err)
	}
	wantPicture(t, pics, img, k2)
	if want := (frameNote{ended: "live", burst: 5, skipped: 5, decoded: 1, asks: 1}); note != want {
		t.Errorf("%+v, want %+v", note, want)
	}
	for deadline := time.Now().Add(3 * time.Second); src.keyRequests() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the phone was not asked for a key frame")
		}
	}
}

// TestFrameShotFirstLivePicture: frameShot joins the mirror's stream late
// and no key frame comes. It decodes the pictures since the last one and
// returns the first that arrived after it joined, not one from before.
func TestFrameShotFirstLivePicture(t *testing.T) {
	g, v, pkts, pics := shotTest(t)
	src, k := mirrorWithBurst(t, g, v, pkts)
	ctx := context.Background()
	sv, err := g.watchShot(ctx, "pixel", v)
	if err != nil {
		t.Fatal(err)
	}
	live := pkts[k+5 : k+7]
	for _, p := range live {
		src.send(p)
	}
	waitQueued(t, sv, len(live))
	img, note, err := newestFrame(ctx, sv)
	if err != nil {
		t.Fatal(err)
	}
	wantPicture(t, pics, img, k+5)
	if want := (frameNote{ended: "live", burst: 5, decoded: 6, asks: 1}); note != want {
		t.Errorf("%+v, want %+v", note, want)
	}
}

// TestFrameShotOpenStillScreen: a still screen sends nothing. frameShotOpen
// joins the mirror's stream, never opens one, and returns the last picture
// once the video stays quiet. The stream's keeper (keeper.go) decodes the
// few pictures it holds without asking the phone for a key frame.
func TestFrameShotOpenStillScreen(t *testing.T) {
	g, v, pkts, pics := shotTest(t)
	ctx := context.Background()
	if _, err := g.frameShotOpen(ctx, "pixel"); !errors.Is(err, errNoStream) {
		t.Fatalf("with no stream open: %v", err)
	}
	src, k := mirrorWithBurst(t, g, v, pkts)
	start := time.Now()
	img, err := g.frameShotOpen(ctx, "pixel")
	took := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	wantPicture(t, pics, img, k+4)
	if took < frameShotGap || took > time.Second {
		t.Errorf("a picture of a still screen took %v", took)
	}
	if keeperOf(g, "pixel") == nil {
		t.Error("the mirror's stream has no keeper")
	}
	if n := src.keyRequests(); n != 0 {
		t.Errorf("asked the phone for %d key frames", n)
	}
}

// TestFrameShotStreamEnds: when the stream ends, frameShot returns the last
// picture it has, or the stream's error when it has none.
func TestFrameShotStreamEnds(t *testing.T) {
	g, v, pkts, pics := shotTest(t)
	ctx := context.Background()
	src, k := mirrorWithBurst(t, g, v, pkts)
	sv, err := g.watchShot(ctx, "pixel", v)
	if err != nil {
		t.Fatal(err)
	}
	src.end(errors.New("the phone dropped"))
	for deadline := time.Now().Add(3 * time.Second); sv.h.endErr() == nil; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the stream did not end")
		}
	}
	img, note, err := newestFrame(ctx, sv)
	if err != nil {
		t.Fatal(err)
	}
	wantPicture(t, pics, img, k+4)
	if note.ended != "end" {
		t.Errorf("ended %q, want end", note.ended)
	}

	// A stream that ends before its first picture.
	dropped := errors.New("scrcpy died")
	done := make(chan error, 1)
	go func() {
		_, err := g.frameShot(ctx, "pixel", v)
		done <- err
	}()
	v.open(t).end(dropped)
	if err := <-done; !errors.Is(err, dropped) {
		t.Fatalf("%v, want %v", err, dropped)
	}
}

// TestSlowShotLogEvery: a slow picture of a stream is logged at most once
// every frameShotLogEvery.
func TestSlowShotLogEvery(t *testing.T) {
	g := &Gateway{}
	if !g.slowShotDue("pixel") {
		t.Fatal("the first slow picture is not logged")
	}
	if g.slowShotDue("pixel") {
		t.Fatal("logged twice within frameShotLogEvery")
	}
	if !g.slowShotDue("pixel#agent") {
		t.Fatal("another stream's slow picture is not logged")
	}
	g.slowShots["pixel"] = time.Now().Add(-frameShotLogEvery)
	if !g.slowShotDue("pixel") {
		t.Fatal("not logged again after frameShotLogEvery")
	}
}
