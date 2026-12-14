package gateway

import (
	"context"
	"errors"
	"fmt"
	"image"
	"slices"
	"sync"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/video"
)

// A picture keeper decodes a stream that someone watches (the mirror, a
// background display's viewer, the recorder) as it comes, for frameShot.
// An iPhone sends a key frame only when asked, and often leaves the
// request unanswered while its screen is still, so the packets since the
// last key frame pile up while the screen changes: a frameShot that joined
// such a stream had to decode them all to reach the screen as it is: 663
// pictures in 2.2 s in one report (#276), and a longer pile outlasts the
// iOS driver's wait for a picture from the video, 2.5 s, after which it
// takes a screenshot, seconds over Wi-Fi. The keeper starts with the
// first frameShot of a watched stream, decodes every packet the hub fans
// out and keeps the last picture in its decoder (video.Decoder.Keep), so a
// later frameShot converts the picture it has, or waits for the next one
// while the screen moves. It does not keep the stream open: it ends with
// the stream, leaves with the last of the others, and leaves by itself
// after keeperIdle without a request. A stream nobody else watches is open
// for frameShot alone, from a key frame on, and newestFrame decodes the
// few packets it holds.

// keeperIdle is how long a keeper decodes without a request for a picture
// before it leaves its stream; a variable for tests.
var keeperIdle = 5 * time.Minute

const (
	// keeperBehind is how many pictures a keeper may have yet to decode,
	// while a request waits, before it asks the phone for a key frame,
	// which lets it pass them over.
	keeperBehind = 30
	// keyAskEvery is how often a keeper asks the phone for a key frame
	// while a request waits for a picture: the phone's stream takes one
	// request in 500 ms, and an iPhone leaves some unanswered.
	keyAskEvery = 600 * time.Millisecond
	// keeperLate is how long a request whose context ended waits for the
	// keeper to answer it with what it has.
	keeperLate = 100 * time.Millisecond
)

// keeper is the hub's member that decodes its stream for frameShot. The
// hub pushes packets to it with h.mu held; its goroutine (run) decodes
// them without a lock and answers requests (keeperAsk). Locks are taken
// h.mu first, then k.mu; run never takes h.mu while it holds k.mu.
type keeper struct {
	h    *hub
	kr   keyFrameRequester // nil when the phone's stream cannot be asked
	idle time.Duration
	wake chan struct{} // tells run that something changed
	gone chan struct{} // closed when run returns

	mu      sync.Mutex
	queue   []keptPacket // packets yet to decode
	size    int          // their bytes
	pending int          // their pictures
	seq     uint64       // packets the hub pushed
	last    time.Time    // when the hub received the last of them
	skip    bool         // fell behind: waiting for a key frame
	asks    []*keeperAsk // requests waiting for a picture
	askedAt time.Time    // when it last asked the phone for a key frame
	used    time.Time    // when it was last asked for a picture
	ended   bool         // it takes no more packets or requests

	decoded, skipped, keyAsks int // pictures decoded and passed over, key frames asked for
}

// keptPacket is a packet the keeper has yet to decode, and its number in
// the stream: 0 for a configuration queued again after the keeper fell
// behind, before the key frame it starts again from.
type keptPacket struct {
	p   driver.Packet
	seq uint64
}

// keeperAsk is a request for a picture of the screen as it is. seq is the
// last packet the hub had pushed when it came, so the picture of that
// packet, or of a later one, shows the screen as it is.
type keeperAsk struct {
	seq   uint64
	at    time.Time
	fresh bool      // it started the keeper
	from  frameNote // the keeper's counts when it came
	late  bool      // its context ended: answer it with what there is

	done  chan struct{} // closed once answered
	shows bool          // the answer is the kept picture
	img   *image.RGBA
	err   error
	note  frameNote
}

// laterOf returns the later of two times.
func laterOf(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// watchedLocked reports whether someone watches the hub's stream for its
// own sake: a viewer of the mirror or of a background display, or the
// recorder. frameShot's viewers and the keeper don't count. Callers hold
// h.mu.
func (h *hub) watchedLocked() bool {
	for m := range h.members {
		switch m := m.(type) {
		case *keeper:
		case *viewer:
			if !m.shot {
				return true
			}
		default:
			return true
		}
	}
	return false
}

// addKeeperLocked adds a keeper to the hub, holding the last configuration
// and the packets since the last key frame. askKeeper starts it once the
// request that called for it waits. Callers hold h.mu.
func (h *hub) addKeeperLocked() *keeper {
	k := &keeper{h: h, idle: keeperIdle, wake: make(chan struct{}, 1), gone: make(chan struct{}), used: time.Now()}
	k.kr, _ = h.src.(keyFrameRequester)
	k.mu.Lock()
	if h.config != nil {
		k.addLocked(*h.config)
	}
	for _, tp := range h.gop {
		k.addLocked(tp)
	}
	burst := k.pending
	k.mu.Unlock()
	h.keeper = k
	h.members[k] = struct{}{}
	h.g.log.Info("video: keeping the latest picture of a watched stream", "stream", h.key, "burst", burst)
	return k
}

// askKeeper asks the hub's keeper for a picture of the screen as it is,
// and starts the keeper when there is none and someone watches the
// stream. It returns nil when there is no keeper to ask: frameShot then
// decodes the stream itself (newestFrame).
func (h *hub) askKeeper() (*keeper, *keeperAsk) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ended || h.src == nil {
		return nil, nil
	}
	k, fresh := h.keeper, false
	if k == nil {
		if !h.watchedLocked() {
			return nil, nil
		}
		k, fresh = h.addKeeperLocked(), true
	}
	k.mu.Lock()
	if k.ended {
		k.mu.Unlock()
		return nil, nil
	}
	now := time.Now()
	a := &keeperAsk{
		seq: k.seq, at: now, fresh: fresh, done: make(chan struct{}),
		from: frameNote{burst: k.pending, decoded: k.decoded, skipped: k.skipped, asks: k.keyAsks},
	}
	k.asks = append(k.asks, a)
	k.used = now
	k.mu.Unlock()
	if fresh {
		// Only now, so that a's note counts everything the keeper decodes.
		go k.run()
	} else {
		k.poke()
	}
	return k, a
}

// push queues a packet. The hub calls it with h.mu held.
func (k *keeper) push(tp timedPacket) {
	k.mu.Lock()
	k.addLocked(tp)
	k.mu.Unlock()
	k.poke()
}

// addLocked queues a packet, as a viewer does (viewer.push): a key frame
// makes what waits before it needless, save the newest configuration, and
// a keeper that falls too far behind passes over everything until the
// next key frame. It asks the phone for none: run does, when a request
// waits. Callers hold h.mu and k.mu.
func (k *keeper) addLocked(tp timedPacket) {
	if k.ended {
		return
	}
	p := tp.p
	k.seq++
	k.last = tp.at
	switch {
	case k.skip:
		if !p.KeyFrame {
			if !p.Config {
				k.skipped++
			}
			return
		}
		k.skip = false
		if cfg := k.h.configLocked(); cfg != nil {
			k.queue = append(k.queue, keptPacket{p: *cfg})
			k.size += len(cfg.Data)
		}
	case p.KeyFrame && len(k.queue) > 0:
		var cfg *keptPacket
		for i := range k.queue {
			if k.queue[i].p.Config {
				cfg = &k.queue[i]
			} else {
				k.skipped++
			}
		}
		n := 0
		if cfg != nil {
			k.queue[0], n = *cfg, 1
		}
		clear(k.queue[n:])
		k.queue, k.size, k.pending = k.queue[:n], 0, 0
		if n > 0 {
			k.size = len(k.queue[0].p.Data)
		}
	case !p.KeyFrame && (len(k.queue) >= maxQueueLen || k.size+len(p.Data) > maxQueueBytes):
		for _, kp := range k.queue {
			if !kp.p.Config {
				k.skipped++
			}
		}
		if !p.Config {
			k.skipped++
		}
		clear(k.queue)
		k.queue, k.size, k.pending = k.queue[:0], 0, 0
		k.skip = true
		k.h.g.log.Info("video: the picture keeper fell behind; waiting for a key frame", "stream", k.h.key)
		return
	}
	k.queue = append(k.queue, keptPacket{p: p, seq: k.seq})
	k.size += len(p.Data)
	if !p.Config {
		k.pending++
	}
}

// poke wakes run.
func (k *keeper) poke() {
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

// finish ends the keeper with its stream: it answers the requests that
// wait once it has decoded what it holds.
func (k *keeper) finish() {
	k.mu.Lock()
	k.ended = true
	k.mu.Unlock()
	k.poke()
}

// release leaves the hub and ends the keeper.
func (k *keeper) release() {
	h := k.h
	h.mu.Lock()
	delete(h.members, k)
	if h.keeper == k {
		h.keeper = nil
	}
	h.mu.Unlock()
	k.finish()
}

// retire leaves the hub when nobody asked for a picture for k.idle, and
// reports whether it did.
func (k *keeper) retire() bool {
	h := k.h
	h.mu.Lock()
	k.mu.Lock()
	ok := len(k.asks) == 0 && time.Since(k.used) >= k.idle
	if ok {
		delete(h.members, k)
		if h.keeper == k {
			h.keeper = nil
		}
		k.ended = true
	}
	decoded, skipped := k.decoded, k.skipped
	k.mu.Unlock()
	h.mu.Unlock()
	if ok {
		h.g.log.Info("video: stopped keeping the latest picture of a stream", "stream", h.key,
			"idle", k.idle, "decoded", decoded, "skipped", skipped)
	}
	return ok
}

// quit leaves the hub after an error and answers every request with it.
func (k *keeper) quit(err error) {
	h := k.h
	h.mu.Lock()
	k.mu.Lock()
	delete(h.members, k)
	if h.keeper == k {
		h.keeper = nil
	}
	k.ended = true
	asks := k.asks
	k.asks = nil
	for _, a := range asks {
		a.note = k.noteLocked(a, "error")
	}
	k.mu.Unlock()
	h.mu.Unlock()
	for _, a := range asks {
		a.err = err
		close(a.done)
	}
}

// noteLocked says how the keeper answered a, for the log. Callers hold
// k.mu.
func (k *keeper) noteLocked(a *keeperAsk, ended string) frameNote {
	n := frameNote{
		ended:   ended,
		burst:   a.from.burst,
		decoded: k.decoded - a.from.decoded,
		skipped: k.skipped - a.from.skipped,
		asks:    k.keyAsks - a.from.asks,
		keeper:  "warm",
	}
	if a.fresh {
		n.keeper = "new"
	}
	return n
}

// run decodes the packets as they come, one at a time, and after each
// answers the requests it can, as newestFrame does: with the first
// picture of a packet that came after the request (live), or once it has
// decoded everything that came and the stream ended (end) or the video
// stayed quiet for frameShotGap after the request and the last packet
// (quiet). An ended stream is told as end even when the video also stayed
// quiet that long, as on a slow computer that decodes a burst for longer
// than frameShotGap while the stream ends: what is answered is the same,
// the last picture there is, but end says why. It never
// answers with a picture from before the request. While a request waits
// for a picture, it asks the phone for a key frame when it has nothing
// left to decode, when it is keeperBehind pictures behind, or when the
// request waited keyAskEvery, at most every keyAskEvery.
func (k *keeper) run() {
	defer close(k.gone)
	dec, err := video.NewDecoder(k.h.codec, video.DecoderOptions{})
	if err != nil {
		k.quit(err)
		return
	}
	defer dec.Close()
	var (
		next      keptPacket
		hasNext   bool
		processed uint64 // the last packet sent to the decoder
		done      uint64 // the packet whose picture the decoder keeps
		have      bool   // the decoder keeps a picture
		keyed     bool   // the decoder has had a key frame, so its pictures are whole
	)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for {
		decoded := 0
		if hasNext {
			p := next.p
			switch {
			case next.seq == 0: // input for the decoder only
				dec.Send(p)
			case p.Config:
				// A configuration changes no picture: the kept one still
				// shows the screen as of it, unless packets were passed over.
				if done == processed && next.seq == processed+1 {
					done = next.seq
				}
				processed = next.seq
				dec.Send(p)
			default:
				processed = next.seq
				// A packet the decoder refused is passed over.
				if dec.Send(p) == nil {
					decoded++
					keyed = keyed || p.KeyFrame
					for {
						_, ok, err := dec.Receive()
						if err != nil || !ok {
							break
						}
						if keyed && dec.Keep() == nil {
							have, done = true, next.seq
						}
					}
				}
			}
			next, hasNext = keptPacket{}, false
		}

		k.mu.Lock()
		k.decoded += decoded
		now := time.Now()
		empty := len(k.queue) == 0
		var answers []*keeperAsk
		var starved time.Time // when the oldest request without a picture came
		waiting := k.asks[:0]
		for _, a := range k.asks {
			shows := have && done >= a.seq
			var ended string
			switch {
			case have && done > a.seq:
				ended = "live"
			case shows && empty && k.ended:
				ended = "end"
			case shows && empty && !now.Before(laterOf(a.at, k.last).Add(frameShotGap)):
				ended = "quiet"
			case a.late:
				ended = "deadline"
			case k.ended && empty:
				ended = "end"
			default:
				waiting = append(waiting, a)
				if !shows && (starved.IsZero() || a.at.Before(starved)) {
					starved = a.at
				}
				continue
			}
			a.note, a.shows = k.noteLocked(a, ended), shows
			answers = append(answers, a)
		}
		clear(k.asks[len(waiting):])
		k.asks = waiting
		askKey := k.kr != nil && !k.ended && !starved.IsZero() && !now.Before(k.askedAt.Add(keyAskEvery)) &&
			(empty || k.pending >= keeperBehind || !now.Before(starved.Add(keyAskEvery)))
		if askKey {
			k.askedAt = now
			k.keyAsks++
		}
		if !empty {
			next, hasNext = k.queue[0], true
			k.queue[0] = keptPacket{}
			k.queue = k.queue[1:]
			k.size -= len(next.p.Data)
			if !next.p.Config {
				k.pending--
			}
		}
		exit := k.ended && len(k.asks) == 0
		idle := !k.ended && len(k.asks) == 0 && !now.Before(k.used.Add(k.idle))
		wait := time.Duration(-1)
		if !hasNext && !exit && !idle {
			var wake time.Time
			soonest := func(t time.Time) {
				if wake.IsZero() || t.Before(wake) {
					wake = t
				}
			}
			for _, a := range k.asks {
				if have && done >= a.seq {
					soonest(laterOf(a.at, k.last).Add(frameShotGap))
				}
			}
			if !starved.IsZero() && k.kr != nil && !k.ended {
				soonest(k.askedAt.Add(keyAskEvery))
			}
			if len(k.asks) == 0 {
				soonest(k.used.Add(k.idle))
			}
			if !wake.IsZero() {
				wait = max(wake.Sub(now), 0)
			}
		}
		k.mu.Unlock()

		for _, a := range answers {
			switch {
			case a.shows:
				a.img, a.err = convertKept(dec)
			case a.note.ended == "end":
				if a.err = k.h.endErr(); a.err == nil {
					a.err = errors.New("the video ended before a picture")
				}
			}
			close(a.done)
		}
		if askKey {
			go k.kr.RequestKeyFrame()
		}
		switch {
		case exit:
			return
		case idle:
			if k.retire() {
				return
			}
		case hasNext:
		case wait >= 0:
			timer.Reset(wait)
			select {
			case <-k.wake:
			case <-timer.C:
			}
			timer.Stop()
		default:
			<-k.wake
		}
	}
}

// convertKept converts the decoder's kept picture to a new image.
func convertKept(dec *video.Decoder) (*image.RGBA, error) {
	pic, ok := dec.Kept()
	if !ok {
		return nil, errors.New("video: no kept picture")
	}
	img := image.NewRGBA(image.Rect(0, 0, pic.Width, pic.Height))
	if err := dec.ConvertKept(img); err != nil {
		return nil, err
	}
	return img, nil
}

// picture waits for the keeper's answer to a: a picture of the screen as
// it was when a came, or later. When ctx ends first, the keeper answers
// with the picture it has if that one is as new, and with an error
// otherwise.
func (k *keeper) picture(ctx context.Context, a *keeperAsk) (image.Image, frameNote, error) {
	select {
	case <-a.done:
	case <-ctx.Done():
		k.mu.Lock()
		a.late = true
		k.mu.Unlock()
		k.poke()
		t := time.NewTimer(keeperLate)
		select {
		case <-a.done:
		case <-t.C:
			// run is busy: answer without it, unless it has a already.
			k.mu.Lock()
			if i := slices.Index(k.asks, a); i >= 0 {
				k.asks = slices.Delete(k.asks, i, i+1)
				note := k.noteLocked(a, "deadline")
				k.mu.Unlock()
				return nil, note, fmt.Errorf("no picture from the video: %w", ctx.Err())
			}
			k.mu.Unlock()
			<-a.done
		}
		t.Stop()
	}
	if a.err != nil {
		return nil, a.note, a.err
	}
	if a.img == nil {
		return nil, a.note, fmt.Errorf("no picture from the video: %w", ctx.Err())
	}
	return a.img, a.note, nil
}
