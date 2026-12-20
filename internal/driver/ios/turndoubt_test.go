package ios

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/screen"
	"github.com/DIYgod/pinky/internal/telemetry"
	goios "github.com/danielpaulus/go-ios/ios"
)

// GitHub issue #258: an iPhone 11 Pro on iOS 27.2.1 with Messages in
// landscape, whose display info said rot0. The tests use the report's
// numbers: a display of 1125x2436 pixels at 3 pixels per point, and the
// app's frame of 812x375 points.

// reply258 is a getdisplayinfo reply as iOS 27.2 sends it (backlightState
// next to the displays): the phone's display, w by h pixels in its own
// frame and turned orient from it, and the wireless display a stream makes.
func reply258(orient, native string, w, h, scale float64) map[string]any {
	return map[string]any{
		"backlightState": "activeOn",
		"displays": []any{
			map[string]any{
				"displayId": uint64(1), "deviceName": "primary", "type": map[string]any{"integrated": map[string]any{}},
				"primary": true, "bounds": []any{[]any{0.0, 0.0}, []any{w, h}}, "frame": []any{[]any{0.0, 0.0}, []any{w, h}},
				"pointScale": scale, "currentOrientation": orient, "nativeOrientation": native,
			},
			map[string]any{
				"displayId": uint64(2), "deviceName": "wireless0", "type": map[string]any{"wireless": map[string]any{}},
				"external": true, "bounds": []any{[]any{0.0, 0.0}, []any{0.0, 0.0}},
			},
		},
	}
}

// turnPhone is a phone for these tests. Its display info says what its
// fields say, frontFrame reads frame, and the stream that any input asks
// for fails to start, so nothing reaches a HID session.
type turnPhone struct {
	d    *Device
	logs *syncBuffer

	orient, native string
	w, h, scale    float64
	reply          map[string]any // read instead of reply258's, when set
	readErr        error          // display info reads fail with it, when set
	frame          raxElement     // the app in front, as frontFrame reads it
	frameErr       error
	locked         bool

	starts, hids atomic.Int32
}

var errTestNoStream = errors.New("test: no stream")

// newTurnPhone opens a phone of model whose display info says rot0 of a
// 1125x2436 display while the app in front is 812x375 points, as reported.
func newTurnPhone(t *testing.T, model string) *turnPhone {
	t.Helper()
	p := &turnPhone{logs: &syncBuffer{}, orient: "rot0", native: "rot0", w: 1125, h: 2436, scale: 3, frame: raxApp(812, 375)}
	p.d = &Device{
		info:    driver.Info{ID: "00008030-0011223344556677", Model: model, Connection: "usb"},
		hasInfo: true,
		done:    make(chan struct{}),
		log:     slog.New(slog.NewTextHandler(p.logs, nil)),
		l:       &link{},
		readInfo: func(_ context.Context, keep string) (displayInfo, error) {
			if p.readErr != nil {
				return displayInfo{}, p.readErr
			}
			out := p.reply
			if out == nil {
				out = reply258(p.orient, p.native, p.w, p.h, p.scale)
			}
			return parseDisplayInfo(out, keep)
		},
		appFrameFn: func(context.Context) (raxElement, error) { return p.frame, p.frameErr },
		lockedFn:   func(context.Context) (bool, error) { return p.locked, nil },
		startFn: func(context.Context, *link, int) (*media, error) {
			p.starts.Add(1)
			return nil, errTestNoStream
		},
		hidFn: func(goios.DeviceEntry) (*hidSession, error) {
			p.hids.Add(1)
			return nil, errTestNoStream
		},
	}
	p.read(t)
	return p
}

// read has the phone read its display info again.
func (p *turnPhone) read(t *testing.T) screenInfo {
	t.Helper()
	si, err := p.d.readDisplayNow(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return si
}

// beginDoubt has a read find the app in front landscape while the display
// info says portrait, as in the report.
func (p *turnPhone) beginDoubt(t *testing.T) screenInfo {
	t.Helper()
	si, doubt, began := p.d.checkTurn(t.Context(), raxApp(812, 375), p.d.display())
	if doubt == nil || !began {
		t.Fatalf("no doubt began: read as %dx%d", si.Width, si.Height)
	}
	return si
}

func TestTurnDoubtReadsTheAppsWay(t *testing.T) {
	p := newTurnPhone(t, "iPhone 11 Pro")
	raw := p.d.display()
	if raw.Width != 1125 || raw.Height != 2436 || raw.Scale != 3 || raw.Orientation != "rot0" {
		t.Fatalf("display info read as %+v", raw)
	}
	si, doubt, began := p.d.checkTurn(t.Context(), raxApp(812, 375), raw)
	if doubt == nil || !began {
		t.Fatalf("no doubt began")
	}
	if si.Width != 2436 || si.Height != 1125 || orientationOf(si.Width, si.Height) != "landscape" {
		t.Fatalf("read as %dx%d %s; want 2436x1125 landscape", si.Width, si.Height, orientationOf(si.Width, si.Height))
	}
	if s := p.d.screen(); s.Width != 2436 || s.Height != 1125 {
		t.Fatalf("screen() = %dx%d; want 2436x1125", s.Width, s.Height)
	}
	// The display info itself stays as the phone said it: the video keeps
	// the phone's turn, and the doubt is keyed to it.
	if got := p.d.display(); got != raw {
		t.Fatalf("display() = %+v; want %+v", got, raw)
	}
	// Reads of the display info that say the same, as orientLoop and
	// freshDisplay make every second, keep the doubt.
	for range 3 {
		p.read(t)
	}
	if !p.d.turnInDoubt() {
		t.Fatal("a read saying the same ended the doubt")
	}
	if s := p.d.screen(); s.Width != 2436 || s.Height != 1125 {
		t.Fatalf("screen() after reads = %dx%d", s.Width, s.Height)
	}
	// The next tree read that finds the app the same way keeps it, and
	// does not begin another.
	si2, doubt2, began2 := p.d.checkTurn(t.Context(), raxApp(812, 375), p.d.display())
	if doubt2 != doubt || began2 || si2.Width != 2436 {
		t.Fatalf("second read: doubt %p (want %p), began %v, width %d", doubt2, doubt, began2, si2.Width)
	}
}

// The log line a doubt writes, and the failures before it, survive the
// redaction of Help › Send Feedback… with what tells the cause.
func TestTurnDoubtLog(t *testing.T) {
	p := newTurnPhone(t, "iPhone 11 Pro")
	p.readErr = errors.New("deviceinfo: connection reset by peer") // the read again before the doubt
	p.beginDoubt(t)
	p.d.logTurnDoubt(pictureNote(&image.Gray{Rect: image.Rect(0, 0, 2436, 1125)}, "screenshot"))

	tail := p.logs.String()
	if n := strings.Count(tail, "a quarter turn from the display info"); n != 1 {
		t.Fatalf("%d doubt lines; want 1:\n%s", n, tail)
	}
	red := telemetry.NewRedactor()
	red.Learn(tail)
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(tail), "\n") {
		lines = append(lines, red.String(l))
	}
	out := strings.Join(lines, "\n")
	if strings.Contains(out, p.d.info.ID) {
		t.Errorf("the phone's id survived the redaction:\n%s", out)
	}
	for _, want := range []string{
		"display=", "id 1 [1 1125x2436], 1125x2436, scale 3, currentOrientation rot0, nativeOrientation rot0",
		"app_frame=", "812x375 at 0,0 points",
		"displays=", "2 displays: id 1 1125x2436 primary, id 2 0x0 external wireless",
		"picture=", "2436x1125 from the screenshot",
		"failed_reads=1", "read_err=", "connection reset by peer",
		"reply=",
		`\"currentOrientation\":\"rot0\"`, `\"nativeOrientation\":\"rot0\"`, `\"bounds\":[[0,0],[1125,2436]]`,
		`\"pointScale\":3`, `\"backlightState\":\"activeOn\"`, `\"deviceName\":\"wireless0\"`,
		"display info read failed; going on with the last one read", "failures=1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the redacted log lacks %q:\n%s", want, out)
		}
	}
}

// A Compose button where the report found it: at 1125/812 of its place in
// points while the display info is believed, at 3 times once the app's
// frame is.
func TestTurnDoubtPlacesElements(t *testing.T) {
	app := raxElement{Object: &axpObject{PID: 5, ID: 100, IsApp: true}, Parent: -1, Label: "Messages",
		Frame: axpRect{W: 812, H: 375}, HasFrame: true, Type: 1}
	compose := raxElement{Object: &axpObject{PID: 5, ID: 1}, Parent: 0, Type: xcButton, AXRole: axpRoleButton,
		Label: "Compose", Frame: axpRect{X: 734, Y: 311, W: 36, H: 36}, HasFrame: true, IsElement: true, Enabled: true, Visible: true}
	place := func(si screenInfo) screen.Point {
		t.Helper()
		scale := raxScale(app, si)
		els := turnRaxFrames([]raxElement{app, compose}, si, scale)
		out, _, _ := raxScreenElements(els, scale, si.Width, si.Height, "com.apple.MobileSMS")
		for _, e := range out {
			if e.Label == "Compose" {
				return e.Bounds.Center()
			}
		}
		t.Fatalf("no Compose among %+v", out)
		return screen.Point{}
	}
	within := func(a, b int) bool { return a-b <= 6 && b-a <= 6 }

	p := newTurnPhone(t, "iPhone 11 Pro")
	raw := p.d.display()
	// As reported: the ref's center at 1042,456.
	if c := place(raw.upright()); c.X != 1042 || c.Y != 456 {
		t.Fatalf("by the display info, Compose at %d,%d; want the report's 1042,456", c.X, c.Y)
	}
	si, doubt, _ := p.d.checkTurn(t.Context(), app, raw)
	if doubt == nil {
		t.Fatal("no doubt")
	}
	if s := raxScale(app, si); s != 3 {
		t.Fatalf("scale %g; want 3", s)
	}
	// In the report's screenshot, about 2254,984.
	if c := place(si); !within(c.X, 2254) || !within(c.Y, 984) {
		t.Fatalf("by the app, Compose at %d,%d; want about 2254,984", c.X, c.Y)
	}
}

func TestTurnDoubtRefusesGestures(t *testing.T) {
	from, to := screen.Point{X: 1800, Y: 600}, screen.Point{X: 600, Y: 600}
	for _, c := range []struct {
		name string
		do   func(context.Context, *Device) error
	}{
		{"tap", func(ctx context.Context, d *Device) error {
			return d.Tap(ctx, screen.Point{X: 2256, Y: 987}, driver.TapOptions{})
		}},
		{"long press", func(ctx context.Context, d *Device) error {
			return d.Tap(ctx, screen.Point{X: 2256, Y: 987}, driver.TapOptions{LongPress: true})
		}},
		{"double tap", func(ctx context.Context, d *Device) error {
			return d.Tap(ctx, screen.Point{X: 2256, Y: 987}, driver.TapOptions{Count: 2})
		}},
		{"swipe", func(ctx context.Context, d *Device) error { return d.Swipe(ctx, from, to, 300*time.Millisecond) }},
		{"drag", func(ctx context.Context, d *Device) error {
			return d.Drag(ctx, driver.Drag{From: from, Stops: []driver.DragStop{{Point: to, Move: 100 * time.Millisecond}}})
		}},
		{"back", func(ctx context.Context, d *Device) error { return d.Key(ctx, driver.KeyBack) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newTurnPhone(t, "iPhone 11 Pro")
			p.beginDoubt(t)
			err := c.do(t.Context(), p.d)
			var tu turnUnknownError
			if !errors.As(err, &tu) || !errors.Is(err, driver.ErrUnsupported) {
				t.Fatalf("err = %v; want turnUnknownError, a driver.ErrUnsupported", err)
			}
			if n, h := p.starts.Load(), p.hids.Load(); n != 0 || h != 0 {
				t.Fatalf("%d stream starts and %d HID sessions; want none", n, h)
			}
			if !p.d.lastInputAt().IsZero() {
				t.Fatal("input was marked as sent")
			}
			if !p.d.turnInDoubt() {
				t.Fatal("the doubt ended")
			}
		})
	}
	msg := turnUnknownError{}.Error()
	for _, want := range []string{"sent none", "hold the iPhone upright", "Help › Send Feedback…"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, "uncertain") {
		t.Errorf("error %q says uncertain", msg)
	}
}

// The mirror's touches (in the video's own frame, turned by
// nativeOrientation alone) and keys other than back go on: they reach for
// the stream, which these phones fail to start.
func TestTurnDoubtKeepsOtherInput(t *testing.T) {
	for _, c := range []struct {
		name string
		do   func(context.Context, *Device) error
	}{
		{"mirror touch", func(ctx context.Context, d *Device) error {
			return d.Touch(ctx, driver.TouchDown, screen.Point{X: 500, Y: 1200})
		}},
		{"home", func(ctx context.Context, d *Device) error { return d.Key(ctx, driver.KeyHome) }},
		{"enter", func(ctx context.Context, d *Device) error { return d.Key(ctx, driver.KeyEnter) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newTurnPhone(t, "iPhone 11 Pro")
			p.beginDoubt(t)
			err := c.do(t.Context(), p.d)
			var tu turnUnknownError
			if errors.As(err, &tu) {
				t.Fatalf("refused: %v", err)
			}
			if p.starts.Load() == 0 {
				t.Fatalf("no stream was asked for (err %v)", err)
			}
		})
	}
}

func TestTurnDoubtEnds(t *testing.T) {
	t.Run("a read finds the app portrait", func(t *testing.T) {
		p := newTurnPhone(t, "iPhone 11 Pro")
		p.beginDoubt(t)
		si, doubt, _ := p.d.checkTurn(t.Context(), raxApp(375, 812), p.d.display())
		if doubt != nil || si.Width != 1125 || si.Height != 2436 {
			t.Fatalf("read as %dx%d, doubt %v", si.Width, si.Height, doubt != nil)
		}
		if s := p.d.screen(); s.Width != 1125 || s.Height != 2436 {
			t.Fatalf("screen() = %dx%d", s.Width, s.Height)
		}
		if !strings.Contains(p.logs.String(), "the display info is believed again") {
			t.Fatalf("no end logged:\n%s", p.logs)
		}
	})
	for _, rot := range []string{"rot90", "rot270"} {
		t.Run("the phone says "+rot, func(t *testing.T) {
			p := newTurnPhone(t, "iPhone 11 Pro")
			p.beginDoubt(t)
			p.orient = rot
			p.read(t)
			if p.d.turnInDoubt() {
				t.Fatal("still in doubt")
			}
			if s := p.d.screen(); s.Width != 2436 || s.Height != 1125 {
				t.Fatalf("screen() = %dx%d", s.Width, s.Height)
			}
			if _, doubt, _ := p.d.checkTurn(t.Context(), raxApp(812, 375), p.d.display()); doubt != nil {
				t.Fatal("the next read doubted the display info again")
			}
			if !strings.Contains(p.logs.String(), "the phone now says "+rot) {
				t.Fatalf("no end logged:\n%s", p.logs)
			}
		})
	}
	t.Run("another display", func(t *testing.T) {
		p := newTurnPhone(t, "iPhone 11 Pro")
		p.beginDoubt(t)
		p.w, p.h = 960, 2079 // Display Zoom
		p.read(t)
		if p.d.turnInDoubt() {
			t.Fatal("still in doubt")
		}
	})
	t.Run("the app turned before a gesture", func(t *testing.T) {
		p := newTurnPhone(t, "iPhone 11 Pro")
		p.beginDoubt(t)
		p.frame = raxApp(375, 812)
		err := p.d.Tap(t.Context(), screen.Point{X: 500, Y: 1200}, driver.TapOptions{})
		var tu turnUnknownError
		if errors.As(err, &tu) || p.starts.Load() == 0 {
			t.Fatalf("refused: %v (%d stream starts)", err, p.starts.Load())
		}
		if p.d.turnInDoubt() {
			t.Fatal("still in doubt")
		}
	})
	t.Run("locked before a gesture", func(t *testing.T) {
		p := newTurnPhone(t, "iPhone 11 Pro")
		p.beginDoubt(t)
		p.locked = true
		if err := p.d.turnKnown(t.Context()); err != nil {
			t.Fatal(err)
		}
		if p.d.turnInDoubt() {
			t.Fatal("still in doubt")
		}
	})
	t.Run("no app frame before a gesture", func(t *testing.T) {
		p := newTurnPhone(t, "iPhone 11 Pro")
		p.beginDoubt(t)
		p.frameErr = errors.New("remoteAX: no app")
		var tu turnUnknownError
		if err := p.d.turnKnown(t.Context()); !errors.As(err, &tu) {
			t.Fatalf("err = %v", err)
		}
		if !p.d.turnInDoubt() {
			t.Fatal("the doubt ended")
		}
	})
}

// A read of the tree and of the display info side by side may straddle a
// turn of the phone: both are read again before a doubt begins.
func TestTurnDoubtReadsAgainFirst(t *testing.T) {
	t.Run("the display info turned", func(t *testing.T) {
		p := newTurnPhone(t, "iPhone 11 Pro")
		raw := p.d.display() // rot0
		p.orient = "rot90"
		si, doubt, _ := p.d.checkTurn(t.Context(), raxApp(812, 375), raw)
		if doubt != nil || si.Width != 2436 || si.Height != 1125 {
			t.Fatalf("read as %dx%d, doubt %v", si.Width, si.Height, doubt != nil)
		}
	})
	t.Run("the app turned", func(t *testing.T) {
		p := newTurnPhone(t, "iPhone 11 Pro")
		p.frame = raxApp(375, 812)
		si, doubt, _ := p.d.checkTurn(t.Context(), raxApp(812, 375), p.d.display())
		if doubt != nil || si.Width != 1125 || si.Height != 2436 {
			t.Fatalf("read as %dx%d, doubt %v", si.Width, si.Height, doubt != nil)
		}
	})
}

// What must not change: display info that agrees with the app, iPads, the
// second display and phones with two screens, and reads without an app
// frame that fills the screen.
func TestTurnDoubtLeavesAlone(t *testing.T) {
	const iPhone, iPad = "iPhone 13 mini", "iPad Pro 11-inch (4th generation)"
	turned := func(rot string) func(*turnPhone) { return func(p *turnPhone) { p.orient = rot } }
	ipadDisplay := func(orient string) func(*turnPhone) {
		return func(p *turnPhone) { p.orient, p.native, p.w, p.h, p.scale = orient, "rot270", 2388, 1668, 2 }
	}
	for _, c := range []struct {
		name  string
		model string
		setup func(*turnPhone)
		app   raxElement
		w, h  int
	}{
		{"iPhone 13 mini in landscape, rot270", iPhone, turned("rot270"), raxApp(812, 375), 2436, 1125},
		{"iPhone 13 mini in landscape, rot90", iPhone, turned("rot90"), raxApp(812, 375), 2436, 1125},
		{"iPhone upright", iPhone, nil, raxApp(375, 812), 1125, 2436},
		{"iPad Pro held upright: rot90 of a rot270 panel", iPad, ipadDisplay("rot90"), raxApp(834, 1194), 1668, 2388},
		{"iPad in landscape, an app in split view", iPad, ipadDisplay("rot0"), raxApp(592, 834), 2388, 1668},
		{"a phone with two screens", "iPhone 11 Pro", func(p *turnPhone) { p.d.two = true }, raxApp(812, 375), 1125, 2436},
		{"below iOS 27", "iPhone 11 Pro", func(p *turnPhone) { p.d.hasInfo = false }, raxApp(812, 375), 1125, 2436},
		{"no app frame", "iPhone 11 Pro", nil, raxElement{}, 1125, 2436},
		{"a frame not from the top left corner", "iPhone 11 Pro", nil, rect(0, 20, 812, 375), 1125, 2436},
		{"a frame of other proportions", "iPhone 11 Pro", nil, raxApp(700, 375), 1125, 2436},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newTurnPhone(t, c.model)
			if c.setup != nil {
				c.setup(p)
			}
			p.frame = c.app
			p.read(t)
			si, doubt, _ := p.d.checkTurn(t.Context(), c.app, p.d.display())
			if doubt != nil || si.Width != c.w || si.Height != c.h {
				t.Fatalf("read as %dx%d, doubt %v; want %dx%d", si.Width, si.Height, doubt != nil, c.w, c.h)
			}
			if s := p.d.screen(); s.Width != c.w || s.Height != c.h {
				t.Fatalf("screen() = %dx%d", s.Width, s.Height)
			}
			if err := p.d.turnKnown(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
	// The split view's frame is within 3% of the screen turned: on an iPad
	// it is the model that keeps it from being read as one.
	if !appTurned(raxApp(592, 834), screenInfo{Width: 2388, Height: 1668, Orientation: "rot0", Native: "rot270"}) {
		t.Error("the split view no longer looks turned: this test no longer tells why iPads are left out")
	}

	// A second display is turnRaxFrames' (the iPhone Duo).
	p := newTurnPhone(t, "iPhone 11 Pro")
	if si, doubt, _ := p.d.checkTurn(t.Context(), raxApp(812, 375), withID(p.d.display(), 2)); doubt != nil || si.Width != 1125 {
		t.Fatalf("display 2: read as %dx%d, doubt %v", si.Width, si.Height, doubt != nil)
	}

	// axframes.go's case: a one-screen phone in landscape, its display info
	// right, whose elements (a scrolled list on the left) fit the turned
	// frame, keeps them where they are.
	p = newTurnPhone(t, iPhone)
	p.orient = "rot90"
	p.read(t)
	app := raxApp(812, 375)
	si, doubt, _ := p.d.checkTurn(t.Context(), app, p.d.display())
	if doubt != nil || si.Width != 2436 {
		t.Fatalf("landscape: read as %dx%d, doubt %v", si.Width, si.Height, doubt != nil)
	}
	els := []raxElement{app, rect(0, 300, 300, 400)}
	if got := turnRaxFrames(els, si, raxScale(app, si)); got[1].Frame != els[1].Frame {
		t.Fatalf("frame turned to %+v", got[1].Frame)
	}
}

// Over Wi-Fi, OCR reads a frame of the video, turned upright by the
// display info; while that is in doubt, the phone's screenshot instead.
func TestTurnDoubtSkipsVideoFrames(t *testing.T) {
	p := newTurnPhone(t, "iPhone 11 Pro")
	p.d.info.Connection = "wifi"
	var asked atomic.Int32
	frame := func(context.Context) (image.Image, error) {
		asked.Add(1)
		return nil, errors.New("test: no frame")
	}
	p.beginDoubt(t)
	if _, ok := p.d.videoFrame(t.Context(), frame); ok || asked.Load() != 0 {
		t.Fatalf("a frame was asked for while in doubt (%d)", asked.Load())
	}
	p.d.endTurnDoubt("test")
	p.d.videoFrame(t.Context(), frame)
	if asked.Load() != 1 {
		t.Fatalf("%d frames asked for after the doubt; want 1", asked.Load())
	}
}

func TestDisplayReadFailuresLogged(t *testing.T) {
	p := newTurnPhone(t, "iPhone 11 Pro")
	failed := func() int { return strings.Count(p.logs.String(), "display info read failed") }
	fails := func() int {
		p.d.mu.Lock()
		defer p.d.mu.Unlock()
		return p.d.readFail.n
	}
	fail := func(err error) {
		t.Helper()
		p.readErr = err
		before := p.d.display()
		si, got := p.d.readDisplayNow(t.Context())
		if !errors.Is(got, err) || si != before {
			t.Fatalf("read = %+v, %v; want the last reading and %v", si, got, err)
		}
	}

	// Windows' words for a connection the phone dropped (WSAECONNABORTED).
	fail(errors.New("deviceinfo: wsarecv: An established connection was aborted by the software in your host machine. (after 1200 ms)"))
	if failed() != 1 {
		t.Fatalf("%d lines after the first failure; want 1:\n%s", failed(), p.logs)
	}
	fail(errors.New("deviceinfo: wsarecv: An established connection was aborted by the software in your host machine. (after 1350 ms)"))
	if failed() != 1 {
		t.Fatalf("%d lines after the same failure; want 1", failed())
	}
	fail(errors.New("display info: dial: connection refused"))
	if failed() != 2 {
		t.Fatalf("%d lines after a new failure; want 2", failed())
	}
	p.d.mu.Lock()
	p.d.readFail.loggedAt = time.Now().Add(-readFailEvery)
	p.d.mu.Unlock()
	fail(errors.New("display info: dial: connection refused"))
	if failed() != 3 || !strings.Contains(p.logs.String(), "failures=4") {
		t.Fatalf("%d lines %v after the same failure past readFailEvery; want 3 with failures=4", failed(), readFailEvery)
	}
	fail(fmt.Errorf("deviceinfo: %w", context.Canceled))
	if fails() != 4 || failed() != 3 {
		t.Fatalf("a read given up on counted: %d failures, %d lines", fails(), failed())
	}

	p.readErr = nil
	p.read(t)
	if !strings.Contains(p.logs.String(), "display info read again") || !strings.Contains(p.logs.String(), "after_failures=4") || fails() != 0 {
		t.Fatalf("recovery: %d failures left, log:\n%s", fails(), p.logs)
	}

	// A reply Pinky cannot read goes to the log as it came.
	p.reply = map[string]any{"displays": []any{map[string]any{"primary": true, "currentOrientation": "rot0"}}}
	if _, err := p.d.readDisplayNow(t.Context()); err == nil {
		t.Fatal("a display without a size read")
	}
	if want := `reply="{\"displays\":[{\"currentOrientation\":\"rot0\",\"primary\":true}]}"`; !strings.Contains(p.logs.String(), want) {
		t.Fatalf("the log lacks %s:\n%s", want, p.logs)
	}

	// Phones without display info (below iOS 27), and closed ones, log nothing.
	q := newTurnPhone(t, "iPhone 11 Pro")
	q.d.svcMu.Lock()
	q.d.hasInfo = false
	q.d.svcMu.Unlock()
	q.readErr = errors.New("display info: offline")
	q.d.readDisplayNow(t.Context())
	r := newTurnPhone(t, "iPhone 11 Pro")
	r.d.mu.Lock()
	r.d.closed = true
	r.d.mu.Unlock()
	r.readErr = errors.New("display info: offline")
	r.d.readDisplayNow(t.Context())
	for _, x := range []*turnPhone{q, r} {
		if strings.Contains(x.logs.String(), "display info read failed") {
			t.Fatalf("logged:\n%s", x.logs)
		}
	}
}

// Home on a phone with several displays falls back to a swipe; a swipe
// refused while in doubt sent nothing, but the Home button went out, so
// the error is no "nothing was done".
func TestHomeSwipeOutcomeInDoubt(t *testing.T) {
	why := "the screen did not change after the Home button"
	note, err := homeSwipeOutcome(why, fmt.Errorf("swipe: %w", turnUnknownError{}), false)
	if note != "" || err == nil {
		t.Fatalf("note %q, err %v", note, err)
	}
	if errors.Is(err, driver.ErrUnsupported) {
		t.Fatalf("err %v is driver.ErrUnsupported", err)
	}
	for _, want := range []string{why, "sent no swipe up"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err %q lacks %q", err, want)
		}
	}
}

func TestReplyJSONCut(t *testing.T) {
	if got := replyJSON(map[string]any{"currentOrientation": "rot0"}, maxReplyLog); got != `{"currentOrientation":"rot0"}` {
		t.Fatalf("got %s", got)
	}
	got := replyJSON(map[string]any{"s": strings.Repeat("é", 100)}, 20)
	if !strings.HasSuffix(got, "…") || !utf8.ValidString(got) || len(got) > 20+len("…") {
		t.Fatalf("cut to %q", got)
	}
}
