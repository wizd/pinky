package gateway

import (
	"context"
	"errors"
	"fmt"
	"image"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/video"
)

// Screenshots from the video. An Android background display cannot be
// captured with screencap, which reaches physical displays only, so its
// driver returns ErrUnsupported; the gateway then decodes a picture of the
// display's live video, which it shares with the mirror and the recorder.
// Approval cards, history and phone_observe's screenshot all need one.

const (
	// frameShotTimeout bounds getting a picture from the video.
	frameShotTimeout = 5 * time.Second
	// frameShotGap is how long the video may stay quiet once everything
	// that came is decoded before the last picture counts as the screen
	// as it is: a still screen sends nothing.
	frameShotGap = 150 * time.Millisecond
	// A picture that takes frameShotSlow or more is logged with how it
	// went, at most once every frameShotLogEvery for a stream.
	frameShotSlow     = time.Second
	frameShotLogEvery = 15 * time.Second
)

// shotOf takes a screenshot of the screen dev shows (the phone's own, or
// the lease's background display when background is set): from the video
// first when the driver prefers it (driver.FrameShooter: an iPhone over
// Wi-Fi), and when the driver cannot take one.
func (g *Gateway) shotOf(ctx context.Context, d *device, dev driver.Device, background bool) (image.Image, error) {
	if fs, ok := dev.(driver.FrameShooter); ok {
		key := hubKey(d.id, background)
		if img, ok := fs.ScreenshotFromFrame(ctx, func(ctx context.Context) (image.Image, error) { return g.frameShot(ctx, key, dev) }); ok {
			return img, nil
		}
	}
	img, err := dev.Screenshot(ctx)
	if err == nil || !errors.Is(err, driver.ErrUnsupported) {
		return img, err
	}
	if img, ferr := g.frameShot(ctx, hubKey(d.id, background), dev); ferr == nil {
		return img, nil
	}
	return nil, err
}

// shotBefore is shotOf for a caller that goes on by end, within its call's
// budget: the driver's call gets end as its deadline, and a picture that
// comes later is dropped, for drivers that do not heed it everywhere (an
// iPhone's screenshot waits its turn behind another one, and wakes a
// resting phone and dials a service with bounds of their own). It takes
// none when less than minShotTime is left before end. Either way it
// returns errShotTooSlow.
func (g *Gateway) shotBefore(ctx context.Context, d *device, dev driver.Device, background bool, end time.Time) (image.Image, error) {
	if time.Until(end) < minShotTime {
		return nil, errShotTooSlow
	}
	sctx, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	done := make(chan shotResult, 1)
	go func() {
		img, err := g.shotOf(sctx, d, dev, background)
		done <- shotResult{img, err}
	}()
	var r shotResult
	select {
	case r = <-done:
	case <-sctx.Done():
		select {
		case r = <-done: // it came as the time ran out
		default:
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return nil, errShotTooSlow
		}
	}
	if r.err != nil && ctx.Err() == nil && sctx.Err() != nil {
		// Cut off at end; the driver says so in its own words.
		return nil, fmt.Errorf("%w (%v)", errShotTooSlow, r.err)
	}
	return r.img, r.err
}

// frameShot decodes a picture of the screen as it is from its video: it
// joins the screen's shared stream, or opens it, and returns shotFrom's
// picture.
func (g *Gateway) frameShot(ctx context.Context, key string, dev driver.Device) (image.Image, error) {
	if err := video.Load(); err != nil {
		return nil, fmt.Errorf("no screenshot: FFmpeg is missing (%v): %w", err, driver.ErrUnsupported)
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, frameShotTimeout)
	defer cancel()
	v, err := g.watchShot(ctx, key, dev)
	if err != nil {
		return nil, err
	}
	return g.shotFrom(ctx, key, v, start)
}

// frameShotOpen is frameShot from a stream that is open already: it never
// opens one, which waits for the phone's input (dragfollow.go).
func (g *Gateway) frameShotOpen(ctx context.Context, key string) (image.Image, error) {
	if err := video.Load(); err != nil {
		return nil, fmt.Errorf("no screenshot: FFmpeg is missing (%v): %w", err, driver.ErrUnsupported)
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, frameShotTimeout)
	defer cancel()
	v, err := g.watchShotOpen(key)
	if err != nil {
		return nil, err
	}
	return g.shotFrom(ctx, key, v, start)
}

// shotFrom returns a picture of the screen as it is from v's stream: the
// keeper's, when someone else watches the stream (keeper.go), with v
// holding the stream open until it answers, or else newestFrame's from v.
// It logs how it went when it took frameShotSlow or more, at most once
// every frameShotLogEvery for a stream.
func (g *Gateway) shotFrom(ctx context.Context, key string, v *viewer, start time.Time) (image.Image, error) {
	joined := time.Since(start)
	var img image.Image
	var note frameNote
	var err error
	if k, a := v.h.askKeeper(); k != nil {
		img, note, err = k.picture(ctx, a)
		v.Close()
	} else {
		img, note, err = newestFrame(ctx, v)
	}
	if took := time.Since(start); took >= frameShotSlow && g.slowShotDue(key) {
		args := []any{"stream", key, "took", took.Round(time.Millisecond), "join", joined.Round(time.Millisecond),
			"ended", note.ended, "burst", note.burst, "skipped", note.skipped, "decoded", note.decoded, "asks", note.asks}
		if note.keeper != "" {
			args = append(args, "keeper", note.keeper)
		}
		if err != nil {
			args = append(args, "err", err)
		}
		g.log.Info("video: slow picture from the video", args...)
	}
	if err != nil {
		return nil, err
	}
	return img, nil
}

// slowShotDue reports whether a slow picture of the stream under key may
// be logged now, and notes that it is.
func (g *Gateway) slowShotDue(key string) bool {
	g.hubMu.Lock()
	defer g.hubMu.Unlock()
	if at, ok := g.slowShots[key]; ok && time.Since(at) < frameShotLogEvery {
		return false
	}
	if g.slowShots == nil {
		g.slowShots = map[string]time.Time{}
	}
	g.slowShots[key] = time.Now()
	return true
}

// frameNote says how newestFrame or the keeper got its picture, for the
// log.
type frameNote struct {
	ended   string // live, quiet, end or deadline; the keeper's error too
	burst   int    // pictures from before the viewer joined; the keeper's yet to decode when asked
	skipped int    // pictures passed over for a newer key frame
	decoded int    // pictures decoded
	asks    int    // key frames it asked the phone for
	keeper  string // "new" when the request started the keeper, "warm" when it ran already, "" for newestFrame
}

// shotPacket is a packet newestFrame has yet to decode, and whether it
// arrived after the viewer joined.
type shotPacket struct {
	p    driver.Packet
	live bool
}

// newestFrame decodes a picture of the screen as it is from a shot viewer,
// and closes the viewer. Its burst, the packets since the last key frame,
// shows the screen as it was, maybe seconds ago, and may take as long to
// decode; a packet that arrived after it joined shows the screen as it is
// (a moving screen sends one every frame; a stream opened for the viewer
// starts with a key frame of it). So newestFrame asks the phone for a key
// frame when there is a burst, decodes in order but skips to a live key
// frame as soon as one comes, and returns the first live picture. A still
// screen sends nothing: once everything that came is decoded and the video
// stays quiet for frameShotGap, the last picture is the screen as it is.
// It never returns a picture from the middle of the burst.
func newestFrame(ctx context.Context, v *viewer) (image.Image, frameNote, error) {
	defer v.Close()
	var note frameNote
	dec, err := video.NewDecoder(v.Codec(), video.DecoderOptions{})
	if err != nil {
		return nil, note, err
	}
	defer dec.Close()
	burst := v.takeBurst()
	todo := make([]shotPacket, 0, len(burst)+16)
	for _, p := range burst {
		todo = append(todo, shotPacket{p: p})
		if !p.Config {
			note.burst++
		}
	}
	if note.burst > 0 && v.h.canRequestKeyFrame() {
		// An iPhone answers within a fraction of a second, sooner than a
		// long burst decodes. (The hub asked already when it had no key
		// frame to start the viewer from.)
		note.asks++
		v.h.requestKeyFrame()
	}
	// arrive queues a live packet. A key frame makes what is still to be
	// decoded before it needless, save the newest configuration.
	arrive := func(p driver.Packet) {
		if p.KeyFrame && len(todo) > 0 {
			var cfg *shotPacket
			for i := range todo {
				if todo[i].p.Config {
					cfg = &todo[i]
				} else {
					note.skipped++
				}
			}
			n := 0
			if cfg != nil {
				todo[0], n = *cfg, 1
			}
			clear(todo[n:])
			todo = todo[:n]
		}
		todo = append(todo, shotPacket{p: p, live: true})
	}
	packets := v.Packets()
	var img *image.RGBA
	keyed := false // the decoder has had a key frame, so its pictures are whole
	var quiet <-chan time.Time
	for {
		if err := ctx.Err(); err != nil {
			note.ended = "deadline"
			if img != nil {
				return img, note, nil
			}
			return nil, note, fmt.Errorf("no picture from the video: %w", err)
		}
	take: // what has arrived, without waiting
		for packets != nil {
			select {
			case p, ok := <-packets:
				if !ok {
					packets = nil
					break take
				}
				arrive(p)
				quiet = nil
			default:
				break take
			}
		}
		if len(todo) > 0 {
			sp := todo[0]
			todo[0] = shotPacket{}
			todo = todo[1:]
			// A configuration waits in the decoder for the next picture; a
			// packet the decoder refused is passed over until a key frame.
			if err := dec.Send(sp.p); err != nil || sp.p.Config {
				continue
			}
			note.decoded++
			keyed = keyed || sp.p.KeyFrame
			// Of the burst, only the last picture is kept, for a still
			// screen; Receive drops the one before.
			last := sp.live || len(todo) == 0 || todo[0].live
			for {
				pic, ok, err := dec.Receive()
				if err != nil || !ok {
					break
				}
				if !keyed || !last {
					continue
				}
				if img == nil || img.Rect.Dx() != pic.Width || img.Rect.Dy() != pic.Height {
					img = image.NewRGBA(image.Rect(0, 0, pic.Width, pic.Height))
				}
				if err := dec.Convert(img); err != nil {
					return nil, note, err
				}
				if sp.live {
					note.ended = "live"
					return img, note, nil
				}
			}
			continue
		}
		if packets == nil {
			note.ended = "end"
			if img != nil {
				return img, note, nil
			}
			if err := v.Err(); err != nil {
				return nil, note, err
			}
			return nil, note, errors.New("the video ended before a picture")
		}
		if img != nil && quiet == nil {
			quiet = time.After(frameShotGap)
		}
		select {
		case p, ok := <-packets:
			if !ok {
				packets = nil
				break
			}
			arrive(p)
			quiet = nil
		case <-quiet:
			note.ended = "quiet"
			return img, note, nil
		case <-ctx.Done():
		}
	}
}
