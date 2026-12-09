package android

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
)

// TestBackgroundGone: a background display the companion no longer finds
// (GitHub issue #265, "no display 98") is reported through Ended, for the
// gateway to replace. The companion answered, so its service stays on:
// turning it off and on again would not bring the display back.
func TestBackgroundGone(t *testing.T) {
	ts := newTreeServer(t)
	ts.set(7, colorOSTree("com.android.settings"))
	d := hiddenDevice(t, &hiddenPhone{}, ts)
	ctx := context.Background()
	b := &Background{d: d, display: 7, w: scrW, h: scrH, l: &live{done: make(chan struct{})}, closed: make(chan struct{})}
	b.started.Store(true)
	if _, err := b.Observe(ctx, driver.ObserveOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Ended(); err != nil {
		t.Fatalf("Ended = %v while the display works", err)
	}

	ts.remove(7)
	_, err := b.Observe(ctx, driver.ObserveOptions{})
	if !errors.Is(err, driver.ErrNotFound) || errors.Is(err, driver.ErrOffline) {
		t.Fatalf("read of a display that is gone: %v", err)
	}
	if e := b.Ended(); e == nil || !strings.Contains(e.Error(), "no display 7") {
		t.Fatalf("Ended = %v", e)
	}
	d.comp.mu.Lock()
	on := d.comp.on
	d.comp.mu.Unlock()
	if !on {
		t.Fatal("the companion was turned off for a display that is gone")
	}
}

// TestBackgroundEndsByItself: a display whose session ends while the phone
// still answers ended by itself, and Ended says why. One Pinky closed, or
// one that went with the phone's connection, is not reported.
func TestBackgroundEndsByItself(t *testing.T) {
	ts := newTreeServer(t)
	p := &hiddenPhone{}
	d := hiddenDevice(t, p, ts)
	end := func(l *live, why error) {
		l.mu.Lock()
		l.err = why
		l.mu.Unlock()
		close(l.done)
	}
	watched := func(b *Background) chan struct{} {
		done := make(chan struct{})
		go func() {
			b.watch()
			close(done)
		}()
		return done
	}
	wait := func(done chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("watch did not return")
		}
	}

	l := &live{done: make(chan struct{})}
	b := &Background{d: d, display: 7, l: l, closed: make(chan struct{})}
	done := watched(b)
	end(l, errors.New("scrcpy: video stream: EOF"))
	wait(done)
	if e := b.Ended(); e == nil || e.Error() != "scrcpy: video stream: EOF" {
		t.Fatalf("Ended = %v", e)
	}

	l = &live{done: make(chan struct{})}
	b = &Background{d: d, display: 8, l: l, closed: make(chan struct{})}
	done = watched(b)
	b.closing.Store(true)
	end(l, errors.New("android: background display closed"))
	wait(done)
	if e := b.Ended(); e != nil {
		t.Fatalf("a display Pinky closed: Ended = %v", e)
	}

	p.mu.Lock()
	p.silent = true
	p.mu.Unlock()
	l = &live{done: make(chan struct{})}
	b = &Background{d: d, display: 9, l: l, closed: make(chan struct{})}
	done = watched(b)
	end(l, errors.New("scrcpy: video stream: EOF"))
	wait(done)
	if e := b.Ended(); e != nil {
		t.Fatalf("a display that went with the phone: Ended = %v", e)
	}
}

func TestLastWords(t *testing.T) {
	long := strings.Repeat("x", 400)
	for _, tc := range []struct {
		lines []string
		want  string
	}{
		{nil, "none"},
		{[]string{"", "  "}, "none"},
		{[]string{"INFO: Device: x", "", "ERROR: Exception on thread"}, "INFO: Device: x | ERROR: Exception on thread"},
		{[]string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10"}, "3 | 4 | 5 | 6 | 7 | 8 | 9 | 10"},
		{[]string{long}, strings.Repeat("x", 300) + "…"},
	} {
		if got := lastWords(tc.lines); got != tc.want {
			t.Errorf("lastWords(%q) = %q, want %q", tc.lines, got, tc.want)
		}
	}
}
