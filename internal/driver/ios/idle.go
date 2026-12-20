package ios

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
)

// While the display stream runs, iOS tells apps that the screen is being
// shared (UIScreen.isCaptured), shows the screen-sharing indicator and
// keeps the camera and microphone from apps, and some banking apps refuse
// to run at all (DBS digibank, China Merchants Bank; seen in the field).
// A task that opens one of them, or the Camera, moves to the helper
// (internal/gateway/taskconn.go).
// HID input needs the stream, so it cannot stay off while Pinky types or
// taps, but nothing needs it while nobody watches the phone in Pinky,
// nothing records it and Pinky sends no input: then it stops, and the next
// view or input starts it again (about a second: see restartMedia).

// streamIdle is how long the stream runs on with no view open and no
// input from Pinky. Agents usually act within seconds of each other, and a
// task's recording keeps a view open for the whole task, so the stream
// rarely stops in the middle of one.
const streamIdle = 30 * time.Second

// idleCheck is how often the idle stream is looked for.
const idleCheck = 5 * time.Second

// watchedStream is a view of the stream that the device counts while it
// is open.
type watchedStream struct {
	*mediaStream
	d    *Device
	once sync.Once
}

// ScreenSize returns the display dimensions Touch uses, before CoreDevice
// pads the video frame.
func (w *watchedStream) ScreenSize() (int, int) {
	s := w.d.display()
	return s.Width, s.Height
}

func (w *watchedStream) Close() error {
	w.once.Do(func() { w.d.unwatch() })
	return w.mediaStream.Close()
}

// watch counts a view that is about to open. Callers that fail to open it
// call unwatch.
func (d *Device) watch() {
	d.mu.Lock()
	d.watchers++
	d.watchedAt = time.Now()
	d.mu.Unlock()
}

func (d *Device) unwatch() {
	d.mu.Lock()
	d.watchers--
	d.watchedAt = time.Now()
	d.mu.Unlock()
}

// idleLoop stops the stream once it is idle, and rests the device once it
// stayed so (rest.go), until the device closes.
func (d *Device) idleLoop() {
	t := time.NewTicker(idleCheck)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			now := time.Now()
			d.stopIfIdle(now)
			d.restIfIdle(now) // rest.go
		case <-d.done:
			return
		}
	}
}

// orientPoll is how often the display's orientation is read while anyone
// watches the video: the packets carry it, so the mirror turns with the
// device within about this long.
const orientPoll = time.Second

// orientLoop reads the display's orientation every orientPoll while a view
// of the video is open. Nothing else tells Pinky the device turned: the
// picture keeps the display's own frame and size. Nor that a foldable was
// folded or unfolded: the stream then goes on showing the display put
// away, and starts again on the one in use (live), which ends the views
// open on it; the mirror opens a new one.
func (d *Device) orientLoop() {
	t := time.NewTicker(orientPoll)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			d.mu.Lock()
			active := d.m != nil
			watched := d.watchers > 0 && active
			d.mu.Unlock()
			if active && d.releaseForCamera() {
				continue
			}
			if watched {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				d.readDisplayNow(ctx)
				cancel()
				if d.displayMoved() {
					d.live(context.Background())
				}
			}
		case <-d.done:
			return
		}
	}
}

func cameraBusy() error {
	return &driver.SetupError{Setup: driver.SetupMediaInUse, Detail: mediaInUseDetail}
}

// cameraInFront only reads app-state events already delivered by the
// inspector. Never wake a resting phone or read its screen to check this.
func (d *Device) cameraInFront() bool {
	var apps []axApp
	if d.foreground != nil {
		apps = d.foreground(context.Background())
	} else {
		a := d.axLive()
		if a == nil || !a.listening() {
			return false
		}
		apps = a.foregroundApps()
	}
	for _, app := range apps {
		if app.state == appForeground && strings.EqualFold(app.id, "com.apple.camera") {
			return true
		}
	}
	return false
}

// A person can open Camera directly, without any gateway action. Release
// even a watched stream and let the mirror retry once Camera leaves.
func (d *Device) releaseForCamera() bool {
	if !d.cameraInFront() || !d.restartMu.TryLock() {
		return false
	}
	defer d.restartMu.Unlock()
	if !d.inputMu.TryLock() {
		return false
	}
	defer d.inputMu.Unlock()
	if !d.cameraInFront() {
		return false
	}
	d.mu.Lock()
	m, h := d.m, d.hid
	if d.closed || m == nil {
		d.mu.Unlock()
		return false
	}
	d.m, d.hid = nil, nil
	d.mu.Unlock()
	d.logger().Info("iphone: releasing screen sharing for Camera", "device", d.info.ID)
	if h != nil {
		h.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.stop(ctx); err != nil {
		d.logger().Warn("iphone: stopping screen sharing for Camera", "err", err)
	}
	return true
}

// stopIfIdle stops the stream and the HID session on it when no view has
// been open and no input sent for streamIdle. It reports whether it did.
func (d *Device) stopIfIdle(now time.Time) bool {
	d.restartMu.Lock()
	defer d.restartMu.Unlock()
	m, h := d.takeIdle(now)
	if m == nil {
		return false
	}
	if h != nil {
		h.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	m.stop(ctx)
	cancel()
	return true
}

// takeIdle detaches the stream and its HID session when they are idle, for
// the caller to stop; the next view or input starts new ones (see live).
// Callers hold restartMu.
func (d *Device) takeIdle(now time.Time) (*media, *hidSession) {
	// Input in progress holds inputMu; it is not idle then.
	if !d.inputMu.TryLock() {
		return nil, nil
	}
	defer d.inputMu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	m, h := d.m, d.hid
	if d.closed || m == nil || m.stopped.Load() || d.watchers > 0 || !idleSince(now, streamIdle, d.watchedAt, d.lastInputAt(), m.started) {
		return nil, nil
	}
	d.m, d.hid = nil, nil
	return m, h
}

// idleSince reports whether at least idle passed since the latest of ts.
func idleSince(now time.Time, idle time.Duration, ts ...time.Time) bool {
	var last time.Time
	for _, t := range ts {
		if t.After(last) {
			last = t
		}
	}
	return now.Sub(last) >= idle
}

// Capturing implements driver.CaptureReporter: the display stream runs, so
// iOS shows the phone's screen as shared (see above).
func (d *Device) Capturing() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.closed && d.m != nil && !d.m.stopped.Load()
}

var _ driver.CaptureReporter = (*Device)(nil)

var _ driver.OverlayChecker = (*Device)(nil)
