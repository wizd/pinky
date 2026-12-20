package ios

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/screen"
	"github.com/danielpaulus/go-ios/ios/xpc"
)

// sentTouch is one touch report the fake HID session wrote.
type sentTouch struct {
	down bool
	x, y uint16
	at   time.Time
}

// touchPhone is a turnPhone (portrait, the app in front agreeing, so no
// doubt) with a running stream and a HID session whose touch reports are
// recorded with when they went out.
type touchPhone struct {
	*turnPhone
	mu      sync.Mutex
	touches []sentTouch
}

func newTouchPhone(t *testing.T) *touchPhone {
	t.Helper()
	tp := newTurnPhone(t, "iPhone 16 Pro")
	tp.frame = raxApp(375, 812)
	p := &touchPhone{turnPhone: tp}
	conn, err := xpc.New(writeFunc(p.write), readOnly{dropped()}, nil, closeFunc(func() error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	p.d.mu.Lock()
	p.d.m = &media{}
	p.d.hid = &hidSession{touch: &xpcLink{name: "touch", conn: conn, done: make(chan struct{})}}
	p.d.mu.Unlock()
	return p
}

// write finds a touch report (touchReport) in what the HID session wrote.
func (p *touchPhone) write(b []byte) (int, error) {
	for _, state := range []byte{touchContact, touchRelease} {
		i := bytes.Index(b, []byte{0x09, 1, 5, state})
		if i < 0 || i+8 > len(b) {
			continue
		}
		p.mu.Lock()
		p.touches = append(p.touches, sentTouch{down: state == touchContact,
			x: binary.LittleEndian.Uint16(b[i+4:]), y: binary.LittleEndian.Uint16(b[i+6:]), at: time.Now()})
		p.mu.Unlock()
	}
	return len(b), nil
}

func (p *touchPhone) sent() []sentTouch {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]sentTouch(nil), p.touches...)
}

// TestMultiTapIsOneGesture (GitHub issue #374): two phone_tap steps landed
// seconds apart, which no iPhone takes as a double tap. A tap with Count
// sends every tap's down and up in one gesture: at one place, each held
// about driver.MultiTapHold, about driver.MultiTapGap apart, the whole of
// it well inside iOS's double-tap window.
func TestMultiTapIsOneGesture(t *testing.T) {
	for _, n := range []int{0, 1, 2, 3} {
		p := newTouchPhone(t)
		at := screen.Point{X: 562, Y: 2400}
		start := time.Now()
		if err := p.d.Tap(t.Context(), at, driver.TapOptions{Count: n}); err != nil {
			t.Fatalf("count %d: %v", n, err)
		}
		took := time.Since(start)
		got := p.sent()
		taps := max(n, 1)
		if len(got) != 2*taps {
			t.Fatalf("count %d: %d touch reports, want %d: %+v", n, len(got), 2*taps, got)
		}
		for i, s := range got {
			if s.down != (i%2 == 0) {
				t.Fatalf("count %d: report %d down=%v; want down and up in turn: %+v", n, i, s.down, got)
			}
			if s.x != got[0].x || s.y != got[0].y {
				t.Fatalf("count %d: report %d at %d,%d, the first at %d,%d", n, i, s.x, s.y, got[0].x, got[0].y)
			}
		}
		// Slack for a coarse clock and a busy test machine.
		early, late := 2*time.Millisecond, 150*time.Millisecond
		for i := 0; i < len(got); i += 2 {
			if hold := got[i+1].at.Sub(got[i].at); hold < driver.MultiTapHold-early || hold > driver.MultiTapHold+late {
				t.Errorf("count %d: tap %d held %v", n, i/2+1, hold)
			}
			if i > 0 {
				if gap := got[i].at.Sub(got[i-1].at); gap < driver.MultiTapGap-early || gap > driver.MultiTapGap+late {
					t.Errorf("count %d: tap %d came %v after the one before lifted", n, i/2+1, gap)
				}
			}
		}
		want := time.Duration(taps)*driver.MultiTapHold + time.Duration(taps-1)*driver.MultiTapGap
		if took > want+400*time.Millisecond {
			t.Errorf("count %d: the tap took %v; want about %v", n, took, want)
		}
		if p.d.lastInputAt().IsZero() {
			t.Errorf("count %d: input was not marked as sent", n)
		}
	}
}

// A long press presses once: with a count it sends nothing.
func TestLongPressWithCountSendsNothing(t *testing.T) {
	p := newTouchPhone(t)
	if err := p.d.Tap(t.Context(), screen.Point{X: 10, Y: 10}, driver.TapOptions{LongPress: true, Count: 2}); err == nil {
		t.Fatal("a long press with a count went through")
	}
	if got := p.sent(); len(got) != 0 {
		t.Fatalf("sent %+v", got)
	}
}

// A multi-tap the context ends during lifts the finger and taps no more.
func TestMultiTapStopsWithItsContext(t *testing.T) {
	p := newTouchPhone(t)
	ctx, cancel := context.WithTimeout(t.Context(), driver.MultiTapHold+driver.MultiTapGap/2)
	defer cancel()
	if err := p.d.Tap(ctx, screen.Point{X: 562, Y: 2400}, driver.TapOptions{Count: 3}); err == nil {
		t.Fatal("no error")
	}
	got := p.sent()
	if len(got) != 2 || !got[0].down || got[1].down {
		t.Fatalf("sent %+v; want one tap, lifted", got)
	}
}

// TestWDAMultiTap: through WebDriverAgent, a double tap is one W3C action
// chain that XCTest plays on the phone: down, hold, up, a gap, and again.
func TestWDAMultiTap(t *testing.T) {
	f := &fakeWDA{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	d := &WDADevice{c: newWDAURL(srv.URL, ""), scale: 3, width: 1179, height: 2556}
	if err := d.Tap(context.Background(), screen.Point{X: 600, Y: 2400}, driver.TapOptions{Count: 2}); err != nil {
		t.Fatal(err)
	}
	var body pointerActions
	if err := json.Unmarshal([]byte(f.bodies["POST /actions"][0]), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Actions) != 1 || body.Actions[0].Parameters.PointerType != "touch" {
		t.Fatalf("pointers: %+v", body.Actions)
	}
	var kinds []string
	var pauses []float64
	for _, a := range body.Actions[0].Actions {
		kinds = append(kinds, a["type"].(string))
		if a["type"] == "pause" {
			pauses = append(pauses, a["duration"].(float64))
		}
	}
	want := []string{"pointerMove", "pointerDown", "pause", "pointerUp", "pause", "pointerDown", "pause", "pointerUp"}
	if strings.Join(kinds, " ") != strings.Join(want, " ") {
		t.Fatalf("actions %v, want %v", kinds, want)
	}
	hold, gap := float64(driver.MultiTapHold.Milliseconds()), float64(driver.MultiTapGap.Milliseconds())
	if len(pauses) != 3 || pauses[0] != hold || pauses[1] != gap || pauses[2] != hold {
		t.Fatalf("pauses %v ms, want %v, %v, %v", pauses, hold, gap, hold)
	}
	if err := d.Tap(context.Background(), screen.Point{X: 600, Y: 2400}, driver.TapOptions{LongPress: true, Count: 2}); err == nil {
		t.Fatal("a long press with a count went through")
	}
	if n := len(f.bodies["POST /actions"]); n != 1 {
		t.Fatalf("%d action requests, want 1", n)
	}
}
