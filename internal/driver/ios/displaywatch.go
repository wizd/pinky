package ios

import (
	"context"
	"time"
)

// Following a foldable's displays as they change: displayinfoupdates on
// the device info service pushes the whole display info (the reply
// getdisplayinfo gives) at once and again on every change, so Pinky moves
// to the screen in use when the phone is folded or unfolded, from the
// computer or by the person, without waiting for its next read. Measured
// on an iPhone Duo, iOS 27.2: three or four pushes per fold within a
// second, the outer screen in use 0.3 s after the fold began; none in a
// minute without one. See cdstream.go for the stream itself.
//
// Only a phone with several displays of its own is followed (multiLocked);
// on one with a single display, nothing changes. The reads of the display
// info stay as they were (orientLoop, freshDisplay): a push only makes the
// next read come sooner. The stream uses the tunnel as it is (cur), so it
// keeps no phone from resting, and stops while it rests.

const featureDisplayInfoUpdates = "com.apple.coredevice.feature.displayinfoupdates"

// watchRetryMin and watchRetryMax bound the wait before following the
// displays again after the stream failed, doubling in between.
const (
	watchRetryMin = time.Second
	watchRetryMax = time.Minute
)

// startWatch notes that the device runs, and follows its displays when it
// has several of its own; once, however often it is called (run, the
// phone's own core, a hinge found later).
func (d *Device) startWatch() {
	d.mu.Lock()
	d.running = true
	multi := d.multiLocked()
	d.mu.Unlock()
	if multi {
		d.watchOnce.Do(func() { go d.watchDisplays() })
	}
}

// watchDisplays follows the displays until the device closes. Moving the
// stream to another display can take a while (live restarts it), so a
// loop of its own does it, the pushes meanwhile noted and one move
// pending at most.
func (d *Device) watchDisplays() {
	wait := watchRetryMin
	failed := ""
	open, closeAll := context.WithCancel(context.Background())
	defer closeAll()
	go func() {
		select {
		case <-d.done:
			closeAll()
		case <-open.Done():
		}
	}()
	moved := make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-moved:
				if d.displayMoved() {
					d.live(context.Background())
				}
			case <-open.Done():
				return
			}
		}
	}()
	push := func(el map[string]any) bool {
		if d.noteDisplayPush(el) {
			select {
			case moved <- struct{}{}:
			default: // a move is pending already; it reads the latest
			}
		}
		return true
	}
	for {
		if d.Resting() {
			if !d.sleep(5 * time.Second) {
				return
			}
			continue
		}
		start := time.Now()
		err := streamCoreDevice(open, d.cur().entry, deviceInfoService, featureDisplayInfoUpdates, "", map[string]any{}, push)
		if open.Err() != nil {
			return
		}
		if err != nil && err.Error() != failed && !d.Resting() {
			failed = err.Error()
			d.log.Info("iphone: following the displays stopped; reading them as before", "device", d.info.ID, "err", err)
		}
		if time.Since(start) > watchRetryMax {
			wait = watchRetryMin
		}
		if !d.sleep(wait) {
			return
		}
		wait = min(2*wait, watchRetryMax)
	}
}

// noteDisplayPush keeps one push of the display info, as a read would,
// and reports whether the stream now shows another display than the one in
// use.
func (d *Device) noteDisplayPush(el map[string]any) bool {
	d.mu.Lock()
	keep := d.want
	d.mu.Unlock()
	di, err := parseDisplayInfo(el, keep)
	if err != nil {
		return false
	}
	d.noteDisplays(di)
	return d.displayMoved()
}

// sleep waits for dur, and reports false when the device closed first.
func (d *Device) sleep(dur time.Duration) bool {
	t := time.NewTimer(dur)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-d.done:
		return false
	}
}

// FollowDisplays calls each with a description of the displays on every
// push until ctx ends: a debugging aid (iosctl displays).
func (d *Device) FollowDisplays(ctx context.Context, each func(string)) error {
	return streamCoreDevice(ctx, d.link().entry, deviceInfoService, featureDisplayInfoUpdates, "", map[string]any{}, func(el map[string]any) bool {
		each(describeDisplays(parseDisplays(el)))
		return true
	})
}
