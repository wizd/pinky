package gateway

import (
	"bytes"
	"context"
	"errors"
	"image"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
)

// keeperOf returns the keeper of the stream under key, nil when it has none.
func keeperOf(g *Gateway, key string) *keeper {
	g.hubMu.Lock()
	h := g.hubs[key]
	g.hubMu.Unlock()
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.keeper
}

// askKept asks the keeper of the phone's stream for a picture, as shotFrom
// does: a shot viewer joins the stream and holds it open until the answer.
// wait waits for the answer, at most d.
func askKept(t *testing.T, g *Gateway) (*keeper, func(d time.Duration) (image.Image, frameNote, error)) {
	t.Helper()
	sv, err := g.watchShotOpen("pixel")
	if err != nil {
		t.Fatal(err)
	}
	k, a := sv.h.askKeeper()
	if k == nil {
		sv.Close()
		t.Fatal("no keeper to ask")
	}
	return k, func(d time.Duration) (image.Image, frameNote, error) {
		defer sv.Close()
		ctx, cancel := context.WithTimeout(context.Background(), d)
		defer cancel()
		return k.picture(ctx, a)
	}
}

// pictureKept asks the keeper of the phone's stream for a picture and
// waits for it.
func pictureKept(t *testing.T, g *Gateway) (*keeper, image.Image, frameNote) {
	t.Helper()
	k, wait := askKept(t, g)
	img, note, err := wait(frameShotTimeout)
	if err != nil {
		t.Fatalf("%v (%+v)", err, note)
	}
	return k, img, note
}

// waitDecoded waits until k has decoded n pictures and has nothing left to
// decode.
func waitDecoded(t *testing.T, k *keeper, n int) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
		k.mu.Lock()
		decoded, done := k.decoded, len(k.queue) == 0 && k.decoded >= n
		k.mu.Unlock()
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the keeper decoded %d pictures, want %d", decoded, n)
		}
	}
}

// keyAsksOf returns how many key frames k asked the phone for.
func keyAsksOf(k *keeper) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.keyAsks
}

// waitKeeperStops waits until k stops.
func waitKeeperStops(t *testing.T, k *keeper) {
	t.Helper()
	select {
	case <-k.gone:
	case <-time.After(3 * time.Second):
		t.Fatal("the keeper did not stop")
	}
}

// mirrorWithoutKeyFrame opens the mirror and feeds it the stream's
// configuration alone: a picture needs a key frame the phone has yet to
// send.
func mirrorWithoutKeyFrame(t *testing.T, g *Gateway, v *videoDev, pkts []driver.Packet) *feedStream {
	t.Helper()
	mirror, src := openMirror(t, g, v)
	cfg := pkts[:keyFrames(pkts)[0]]
	for _, p := range cfg {
		src.send(p)
	}
	for range cfg {
		recv(t, mirror)
	}
	return src
}

// sendKeyFrame sends the key frame at index k, after the configuration
// before it, as an iPhone answers a request for one.
func sendKeyFrame(src *feedStream, pkts []driver.Packet, k int) {
	from := k
	for from > 0 && pkts[from-1].Config {
		from--
	}
	for _, p := range pkts[from : k+1] {
		src.send(p)
	}
}

// TestKeeperWarmPicture: the first frameShot of a watched stream starts its
// keeper, which decodes what the stream holds. Later ones get the picture
// the keeper has once the video stays quiet, or the next one while the
// screen moves, with nothing to catch up on and no key frame asked for.
func TestKeeperWarmPicture(t *testing.T) {
	g, v, pkts, pics := shotTest(t)
	src, k := mirrorWithBurst(t, g, v, pkts)

	kp, img, note := pictureKept(t, g)
	wantPicture(t, pics, img, k+4)
	if want := (frameNote{ended: "quiet", burst: 5, decoded: 5, keeper: "new"}); note != want {
		t.Errorf("the first picture: %+v, want %+v", note, want)
	}

	// The screen changed while nobody asked: the keeper decodes it as it comes.
	src.send(pkts[k+5])
	waitDecoded(t, kp, 6)
	start := time.Now()
	again, img, note := pictureKept(t, g)
	took := time.Since(start)
	if again != kp {
		t.Fatal("a second keeper for the stream")
	}
	wantPicture(t, pics, img, k+5)
	if want := (frameNote{ended: "quiet", keeper: "warm"}); note != want {
		t.Errorf("a still screen: %+v, want %+v", note, want)
	}
	if took < frameShotGap || took > time.Second {
		t.Errorf("a picture of a still screen took %v", took)
	}

	// The screen moves: the next picture is the answer.
	_, wait := askKept(t, g)
	src.send(pkts[k+6])
	img, note, err := wait(frameShotTimeout)
	if err != nil {
		t.Fatal(err)
	}
	wantPicture(t, pics, img, k+6)
	if want := (frameNote{ended: "live", decoded: 1, keeper: "warm"}); note != want {
		t.Errorf("a moving screen: %+v, want %+v", note, want)
	}
	if n := src.keyRequests(); n != 0 {
		t.Errorf("asked the phone for %d key frames", n)
	}
}

// TestKeeperLeavesWithTheRecorder: the keeper of a stream that only the
// recorder watches leaves with the recorder, and the stream closes.
func TestKeeperLeavesWithTheRecorder(t *testing.T) {
	g, v, pkts, pics := shotTest(t)
	var got atomic.Int32
	tap, err := g.tapStream(context.Background(), "pixel", v, func(timedPacket, driver.Codec) { got.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	src := v.open(t)
	k := keyFrames(pkts)[0]
	for _, p := range pkts[:k+5] {
		src.send(p)
	}
	for deadline := time.Now().Add(3 * time.Second); int(got.Load()) < k+5; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the recorder got %d of %d packets", got.Load(), k+5)
		}
	}
	kp, img, note := pictureKept(t, g)
	wantPicture(t, pics, img, k+4)
	if note.keeper != "new" {
		t.Errorf("keeper %q, want new", note.keeper)
	}
	tap.Close()
	if !src.isClosed() {
		t.Error("the stream stayed open after the recorder left")
	}
	waitKeeperStops(t, kp)
}

// TestKeeperIdle: a keeper nobody asks for a picture for keeperIdle leaves
// its stream, which stays open for the mirror, and the next frameShot
// starts another.
func TestKeeperIdle(t *testing.T) {
	old := keeperIdle
	t.Cleanup(func() { keeperIdle = old })
	keeperIdle = 50 * time.Millisecond
	g, v, pkts, pics := shotTest(t)
	src, k := mirrorWithBurst(t, g, v, pkts)
	kp, img, _ := pictureKept(t, g)
	wantPicture(t, pics, img, k+4)
	waitKeeperStops(t, kp)
	if keeperOf(g, "pixel") != nil {
		t.Error("the keeper stayed with the stream")
	}
	if src.isClosed() {
		t.Error("the stream closed with the keeper")
	}
	next, img, note := pictureKept(t, g)
	if next == kp || note.keeper != "new" {
		t.Errorf("the next picture came from keeper %q, want a new one", note.keeper)
	}
	wantPicture(t, pics, img, k+4)
}

// TestKeeperAsksForAKeyFrame: while a request waits and the keeper has no
// picture to answer it with, the keeper asks the phone for a key frame at
// once and again every keyAskEvery, and stops once one came.
func TestKeeperAsksForAKeyFrame(t *testing.T) {
	g, v, pkts, pics := shotTest(t)
	keys := keyFrames(pkts)
	src := mirrorWithoutKeyFrame(t, g, v, pkts)
	start := time.Now()
	kp, wait := askKept(t, g)
	type result struct {
		img  image.Image
		note frameNote
		err  error
	}
	done := make(chan result, 1)
	go func() {
		img, note, err := wait(frameShotTimeout)
		done <- result{img, note, err}
	}()
	// Pictures without the key frame they follow show nothing.
	for _, p := range pkts[keys[0]+1 : keys[0]+4] {
		src.send(p)
	}
	asked := func(n int) time.Duration {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); keyAsksOf(kp) < n; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("asked for %d key frames, want %d", keyAsksOf(kp), n)
			}
		}
		return time.Since(start)
	}
	if took := asked(1); took >= keyAskEvery {
		t.Errorf("asked for the first key frame after %v", took)
	}
	if took := asked(2); took < keyAskEvery {
		t.Errorf("asked for the second key frame after %v, sooner than %v", took, keyAskEvery)
	}
	select {
	case r := <-done:
		t.Fatalf("answered with no picture: %v (%+v)", r.err, r.note)
	default:
	}

	sendKeyFrame(src, pkts, keys[1])
	var r result
	select {
	case r = <-done:
	case <-time.After(2 * frameShotTimeout):
		t.Fatal("no answer")
	}
	if r.err != nil {
		t.Fatal(r.err)
	}
	wantPicture(t, pics, r.img, keys[1])
	if r.note.ended != "live" || r.note.keeper != "new" || r.note.asks < 2 {
		t.Errorf("%+v, want a live picture from a new keeper that asked for 2 or more key frames", r.note)
	}
	asks := keyAsksOf(kp)
	time.Sleep(keyAskEvery + 100*time.Millisecond)
	if n := keyAsksOf(kp); n != asks {
		t.Errorf("asked for %d more key frames after the picture", n-asks)
	}
	// The hub asked once, as the shot viewer joined a stream with no key
	// frame; the keeper as often as it counted.
	if n := src.keyRequests(); n != 1+asks {
		t.Errorf("the phone was asked for %d key frames, want %d", n, 1+asks)
	}
}

// TestKeeperDeadline: a request whose context ends gets the keeper's
// picture when it is as new as the request, and the context's error
// otherwise; either way it stops waiting.
func TestKeeperDeadline(t *testing.T) {
	g, v, pkts, pics := shotTest(t)
	k := keyFrames(pkts)[0]
	src := mirrorWithoutKeyFrame(t, g, v, pkts)
	kp, wait := askKept(t, g)
	_, note, err := wait(200 * time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("with no picture: %v, want %v", err, context.DeadlineExceeded)
	}
	if note.ended != "deadline" {
		t.Errorf("with no picture: ended %q, want deadline", note.ended)
	}
	kp.mu.Lock()
	n := len(kp.asks)
	kp.mu.Unlock()
	if n != 0 {
		t.Errorf("%d requests still wait", n)
	}

	// The context ends before the video stayed quiet for frameShotGap.
	src.send(pkts[k])
	waitDecoded(t, kp, 1)
	_, wait = askKept(t, g)
	img, note, err := wait(frameShotGap / 3)
	if err != nil {
		t.Fatal(err)
	}
	wantPicture(t, pics, img, k)
	if note.ended != "deadline" {
		t.Errorf("with a picture: ended %q, want deadline", note.ended)
	}
}

// TestKeeperStreamEnds: when the stream ends, the keeper answers with the
// picture it has, or with the stream's error when it has none, and stops.
func TestKeeperStreamEnds(t *testing.T) {
	g, v, pkts, pics := shotTest(t)
	src, k := mirrorWithBurst(t, g, v, pkts)
	kp, wait := askKept(t, g)
	src.end(errors.New("the phone dropped"))
	img, note, err := wait(frameShotTimeout)
	if err != nil {
		t.Fatal(err)
	}
	wantPicture(t, pics, img, k+4)
	if note.ended != "end" {
		t.Errorf("ended %q, want end", note.ended)
	}
	waitKeeperStops(t, kp)

	// A stream that ends before its first picture.
	dropped := errors.New("the phone dropped again")
	src = mirrorWithoutKeyFrame(t, g, v, pkts)
	kp, wait = askKept(t, g)
	src.end(dropped)
	if _, note, err := wait(frameShotTimeout); !errors.Is(err, dropped) || note.ended != "end" {
		t.Fatalf("%v (ended %q), want %v (end)", err, note.ended, dropped)
	}
	waitKeeperStops(t, kp)
}

// TestKeeperEndsAfterQuiet: a stream that ends while the keeper is still
// decoding is told as end, also when by then the video stayed quiet for
// frameShotGap, as on a slow computer (go test -race on Windows) that
// decodes the burst for longer than that. Holding the keeper's lock while
// the stream ends and frameShotGap passes makes both true at its next look.
func TestKeeperEndsAfterQuiet(t *testing.T) {
	g, v, pkts, pics := shotTest(t)
	src, k := mirrorWithBurst(t, g, v, pkts)
	kp, wait := askKept(t, g)
	kp.mu.Lock()
	src.end(errors.New("the phone dropped"))
	time.Sleep(frameShotGap + 50*time.Millisecond)
	kp.ended = true
	kp.mu.Unlock()
	img, note, err := wait(frameShotTimeout)
	if err != nil {
		t.Fatal(err)
	}
	wantPicture(t, pics, img, k+4)
	if note.ended != "end" {
		t.Errorf("ended %q, want end", note.ended)
	}
	waitKeeperStops(t, kp)
}

// TestNoKeeperForAShotAlone: a stream open for frameShot alone gets no
// keeper; newestFrame decodes the few packets it holds.
func TestNoKeeperForAShotAlone(t *testing.T) {
	g, v, _, _ := shotTest(t)
	sv, err := g.watchShot(context.Background(), "pixel", v)
	if err != nil {
		t.Fatal(err)
	}
	defer sv.Close()
	v.open(t)
	if k, _ := sv.h.askKeeper(); k != nil {
		t.Fatal("a keeper for a stream that only frameShot watches")
	}
	if keeperOf(g, "pixel") != nil {
		t.Fatal("the stream has a keeper")
	}
}

// TestKeeperQueue: a key frame makes what waits before it needless, save
// the newest configuration; a keeper maxQueueLen packets behind passes over
// everything until the next key frame, which it starts from with the
// stream's configuration.
func TestKeeperQueue(t *testing.T) {
	cfg := driver.Packet{Config: true, Data: []byte{1}}
	key := driver.Packet{KeyFrame: true, Data: []byte{2, 2}}
	pic := driver.Packet{Data: []byte{3, 3, 3}}
	h := &hub{g: &Gateway{log: slog.New(slog.DiscardHandler)}, key: "pixel", config: &timedPacket{p: cfg}}
	k := &keeper{h: h}
	add := func(ps ...driver.Packet) {
		for _, p := range ps {
			k.addLocked(timedPacket{p: p, at: time.Now()})
		}
	}
	check := func(when string, seqs []uint64, pending, skipped int) {
		t.Helper()
		var got []uint64
		size := 0
		for _, kp := range k.queue {
			got = append(got, kp.seq)
			size += len(kp.p.Data)
		}
		if !slices.Equal(got, seqs) || k.pending != pending || k.skipped != skipped || k.size != size {
			t.Fatalf("%s: queued %v with %d pictures and %d bytes (counted %d), passed over %d; want %v, %d pictures, %d passed over",
				when, got, k.pending, size, k.size, k.skipped, seqs, pending, skipped)
		}
	}

	add(cfg, key, pic, pic)
	check("the start", []uint64{1, 2, 3, 4}, 3, 0)
	add(cfg, key)
	check("a key frame", []uint64{5, 6}, 1, 3)
	for len(k.queue) < maxQueueLen {
		add(pic)
	}
	if k.pending != maxQueueLen-1 || k.skip {
		t.Fatalf("a full queue: %d pictures, skipping %v", k.pending, k.skip)
	}
	add(pic)
	check("behind", nil, 0, 3+maxQueueLen)
	if !k.skip {
		t.Fatal("not waiting for a key frame after falling behind")
	}
	cfg2 := driver.Packet{Config: true, Data: []byte{4}}
	h.config = &timedPacket{p: cfg2}
	add(pic, cfg2)
	check("waiting for a key frame", nil, 0, 4+maxQueueLen)
	add(key)
	check("the next key frame", []uint64{0, maxQueueLen + 8}, 1, 4+maxQueueLen)
	if k.skip || !bytes.Equal(k.queue[0].p.Data, cfg2.Data) {
		t.Fatalf("after the key frame: skipping %v, starting from %v; want the newest configuration", k.skip, k.queue[0].p.Data)
	}
}
