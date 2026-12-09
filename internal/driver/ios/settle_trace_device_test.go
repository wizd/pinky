//go:build device

package ios

import (
	"bufio"
	"context"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/screen"
)

// TestDeviceSettleTrace records what settling can watch around a few
// actions (GitHub issue #266): every frame of the display stream as it
// arrives (its size, whether it is a key frame, the phone's own time for
// it), the audit daemon's notifications, and remoteAXService's
// notifications and pushed trees, and the grader's verdict on each frame's
// picture, graded as while an agent works (picture.go); and after each
// action how long WaitSettle took, how it ended and why, asked as the
// gateway asks. It writes them
// to /tmp/pinky-settle/<time>/ with the stream itself (stream.hevc), which a
// decoder turns into pictures to tell when the screen really stopped
// moving. The files hold the screen's content: delete them when done.
//
// It uses Settings (reading only: General and back, scrolls and drags, taps
// beside a row that change nothing), the home screen and Clock (looking
// only), paces its input, takes about a minute and a half and leaves the
// phone on the home screen. It touches nothing when the phone is locked.
//
//	PINKY_DEVICE=<udid> scripts/devlock.sh <udid> go test -tags device -count=1 -run TestDeviceSettleTrace -v ./internal/driver/ios/
func TestDeviceSettleTrace(t *testing.T) {
	var d *Device
	if conn := os.Getenv("PINKY_CONN"); conn != "" {
		// A session of its own over that connection ("usb" or "wifi"): run
		// the test alone.
		octx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		var err error
		d, err = Open(octx, driver.Info{ID: os.Getenv("PINKY_DEVICE"), Platform: driver.IOS, Connection: conn})
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
	} else {
		d = testDevice(t)
	}
	ctx := ctxFor(t, 3*time.Minute)
	if locked, err := d.Locked(ctx); err != nil || locked {
		t.Fatalf("locked %v (%v): not touching the phone", locked, err)
	}
	// As while an agent works: the phone never rests, and settling grades
	// the stream's pictures.
	d.AgentWorking(true)
	defer d.AgentWorking(false)
	dir := filepath.Join("/tmp/pinky-settle", time.Now().Format("150405"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Logf("writing %s; connection %s", dir, d.l.entry.Properties.ConnectionType)

	type event struct {
		at     time.Time
		kind   string
		detail string
	}
	var mu sync.Mutex
	var events []event
	add := func(kind string, at time.Time, detail string) {
		mu.Lock()
		events = append(events, event{at, kind, detail})
		mu.Unlock()
	}
	tracer := settleTracer(add)
	settleTrace.Store(&tracer)
	defer settleTrace.Store(nil)

	st, err := d.Stream(ctx, driver.StreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	video, err := os.Create(filepath.Join(dir, "stream.hevc"))
	if err != nil {
		t.Fatal(err)
	}
	vw := bufio.NewWriterSize(video, 1<<20)
	var frames int
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		for p := range st.Packets() {
			now := time.Now()
			vw.Write(p.Data)
			if p.Config {
				add("config", now, fmt.Sprintf("%d", len(p.Data)))
				continue
			}
			frames++
			add("frame", now, fmt.Sprintf("%d %v %d", len(p.Data), p.KeyFrame, p.PTS.Microseconds()))
		}
	}()
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			settleTrace.Store(nil)
			st.Close()
			<-streamDone
			vw.Flush()
			video.Close()
		})
	}
	defer stop()

	type step struct {
		name          string
		start, sent   time.Time
		settled       bool
		settle        driver.Settle
		waited        time.Duration
		err           error
		window        time.Duration
		settleErr     error
		settleStarted time.Time
	}
	var steps []step
	// readTrees reads the accessibility tree again and again until the
	// time given, each read as a "tree-read" event at its end: how long it
	// took, how many elements, and hashes of what they say and where they
	// are (treeDigest's, without the text), so that the trace shows when
	// the tree reached its final state.
	readTrees := func(until time.Time) {
		for time.Now().Before(until) {
			start := time.Now()
			s, err := d.Observe(ctx, driver.ObserveOptions{})
			end := time.Now()
			if err != nil {
				add("tree-read", end, fmt.Sprintf("%d error", end.Sub(start).Milliseconds()))
				continue
			}
			text, place := fnv.New64a(), fnv.New64a()
			for _, e := range s.Elements {
				fmt.Fprintf(text, "%s\x00%s\x00%v\x00", e.Label, e.Content, e.States)
				fmt.Fprintf(place, "%d,%d,%d,%d;", e.Bounds.X, e.Bounds.Y, e.Bounds.W, e.Bounds.H)
			}
			add("tree-read", end, fmt.Sprintf("%d elements %d text %08x place %08x", end.Sub(start).Milliseconds(),
				len(s.Elements), text.Sum64()&0xffffffff, place.Sum64()&0xffffffff))
		}
	}
	// act performs one action, then waits for the screen to settle as the
	// gateway does, and lets the stream run until window has passed since
	// the action started, so the trace shows the whole tail. With trees set
	// it reads the accessibility tree meanwhile, from the moment the input
	// went out until the window ends.
	act := func(name string, window time.Duration, f func() error, trees ...bool) error {
		s := step{name: name, start: time.Now(), window: window}
		add("action", s.start, name)
		s.err = f()
		s.sent = time.Now()
		add("sent", s.sent, name)
		var reads sync.WaitGroup
		if s.err == nil && len(trees) > 0 && trees[0] {
			reads.Add(1)
			go func() {
				defer reads.Done()
				readTrees(s.start.Add(window))
			}()
		}
		if s.err == nil {
			s.settleStarted = time.Now()
			// As the gateway waits (liveFrom): with the moment the action
			// began after a tap only.
			var since time.Time
			if strings.HasPrefix(name, "tap") {
				since = s.start
			}
			s.settle, s.settleErr = d.WaitSettle(ctx, 3*time.Second, since)
			s.settled = s.settle == driver.Settled
			s.waited = time.Since(s.settleStarted)
			add("settled", time.Now(), fmt.Sprintf("%s %v %v", name, s.settled, s.waited.Round(time.Millisecond)))
		}
		reads.Wait()
		steps = append(steps, s)
		if s.err != nil {
			return fmt.Errorf("%s: %w", name, s.err)
		}
		if wait := time.Until(s.start.Add(window)); wait > 0 {
			time.Sleep(wait)
		}
		return nil
	}
	// find returns the first element on the screen with one of labels (any
	// label when nil) that pick accepts.
	find := func(labels []string, pick func(screen.Element) bool) (screen.Element, bool) {
		s, err := d.Observe(ctx, driver.ObserveOptions{})
		if err != nil {
			t.Logf("observe: %v", err)
			return screen.Element{}, false
		}
		for _, e := range s.Elements {
			if !e.Bounds.Empty() && (labels == nil || slices.Contains(labels, e.Label)) && (pick == nil || pick(e)) {
				return e, true
			}
		}
		return screen.Element{}, false
	}
	general := []string{"General", "通用"}
	settingsTitle := []string{"Settings", "设置"}

	run := func() error {
		if err := act("launch Settings", 4*time.Second, func() error { return d.Launch(ctx, "com.apple.Preferences") }); err != nil {
			return err
		}
		w, h := d.screen().Width, d.screen().Height
		if w == 0 || h == 0 {
			w, h = 1125, 2436
		}
		// input sends input that belongs to no step and lets what it moves
		// come to rest. Its "input" event ends the trace of the step
		// before: what moves after it is not that step's doing.
		input := func(name string, f func() error) error {
			add("input", time.Now(), name)
			if err := f(); err != nil {
				return err
			}
			time.Sleep(2500 * time.Millisecond)
			return nil
		}
		swipeDown := func() error {
			return d.Swipe(ctx, screen.Point{X: w / 2, Y: h * 3 / 8}, screen.Point{X: w / 2, Y: h * 3 / 4}, 300*time.Millisecond)
		}
		// generalRow finds the General row of Settings' first page in the
		// middle of the screen, where the title of the General page, which
		// says General too, never is. It drags the list up slowly until the
		// row is there: on a small phone it lies below the screen's bottom
		// while the page is at its top.
		generalRow := func() (screen.Element, error) {
			for i := 0; ; i++ {
				g, ok := find(general, func(e screen.Element) bool {
					c := e.Bounds.Center()
					return c.Y > h/5 && c.Y < h*3/4
				})
				switch {
				case ok:
					return g, nil
				case i == 4:
					return screen.Element{}, fmt.Errorf("no General row in Settings")
				}
				from := screen.Point{X: w / 2, Y: h * 6 / 10}
				if err := input("drag up", func() error {
					return d.Drag(ctx, driver.Drag{From: from, Stops: []driver.DragStop{{
						Point: screen.Point{X: from.X, Y: from.Y - h/4}, Move: 800 * time.Millisecond, Pause: 300 * time.Millisecond,
					}}})
				}); err != nil {
					return screen.Element{}, err
				}
			}
		}
		// Settings opens where it was left: back to its first page, which
		// has no button at the top left, and to the top of it.
		for range 4 {
			if _, ok := find(nil, func(e screen.Element) bool {
				c := e.Bounds.Center()
				return e.Role == screen.RoleButton && c.X < w/3 && c.Y < 400
			}); !ok {
				break
			}
			if err := input("back key", func() error { return d.Key(ctx, driver.KeyBack) }); err != nil {
				return err
			}
		}
		for range 2 {
			if err := input("swipe down", swipeDown); err != nil {
				return err
			}
		}
		g, err := generalRow()
		if err != nil {
			return err
		}
		var back screen.Element
		goBack := func(i int) error {
			name, f := fmt.Sprintf("back key #%d", i), func() error { return d.Key(ctx, driver.KeyBack) }
			if i < 3 && !back.Bounds.Empty() {
				name, f = fmt.Sprintf("tap back #%d", i), func() error {
					return d.Tap(ctx, back.Bounds.Center(), driver.TapOptions{})
				}
			}
			return act(name, 4*time.Second, f)
		}
		for i := 1; i <= 2; i++ {
			// The second time, the tree is read all along: does it reach
			// the new page before the picture stops moving?
			if err := act(fmt.Sprintf("tap General #%d", i), 4*time.Second, func() error {
				return d.Tap(ctx, g.Bounds.Center(), driver.TapOptions{})
			}, i == 2); err != nil {
				return err
			}
			if i == 1 {
				// The back button, read after the tail (a read loads the phone).
				var ok bool
				back, ok = find(settingsTitle, func(e screen.Element) bool {
					return strings.Contains(e.Role, "button") && e.Bounds.Y < 400
				})
				if !ok {
					back, ok = find([]string{"Back", "返回"}, func(e screen.Element) bool { return e.Bounds.Y < 400 })
				}
				if !ok {
					t.Log("no back button found; going back by the edge swipe")
				}
			}
			if err := goBack(i); err != nil {
				return err
			}
		}
		if err := act("swipe up", 4*time.Second, func() error {
			return d.Swipe(ctx, screen.Point{X: w / 2, Y: h * 3 / 4}, screen.Point{X: w / 2, Y: h * 3 / 8}, 300*time.Millisecond)
		}); err != nil {
			return err
		}
		if err := act("swipe down", 4*time.Second, swipeDown); err != nil {
			return err
		}
		// Slow drags as phone_drag makes them, the finger resting 300 ms
		// before it lifts: over Wi-Fi one of 80 px in 800 ms flung the list
		// on and settled while it still moved. The last lifts the finger
		// while it moves, which flings the list after a slow drag.
		for _, g := range []struct {
			dy          int
			move, pause time.Duration
		}{{80, 800 * time.Millisecond, 300 * time.Millisecond}, {200, time.Second, 300 * time.Millisecond}, {120, 600 * time.Millisecond, 0}} {
			from := screen.Point{X: w / 2, Y: h * 6 / 10}
			drag := driver.Drag{From: from, Stops: []driver.DragStop{{
				Point: screen.Point{X: from.X, Y: from.Y - g.dy}, Move: g.move, Pause: g.pause,
			}}}
			name := fmt.Sprintf("drag %dpx %dms", g.dy, g.move.Milliseconds())
			if g.pause == 0 {
				name += " fling"
			}
			if err := act(name, 5*time.Second, func() error {
				return d.Drag(ctx, drag)
			}); err != nil {
				return err
			}
		}
		if err := act("swipe down again", 4*time.Second, swipeDown); err != nil {
			return err
		}
		// Once the phone stopped sending frames (about 7 s after the last
		// change): a tap that changes nothing, in the margin beside the
		// General row, which belongs to no row of the inset list; then
		// General itself, whose first frames show how soon an idle phone
		// answers; back by the back key; and two more taps in the margin
		// while the phone still sends frames. Should the margin tap open a
		// page after all, the test goes back and leaves the rest.
		g2, err := generalRow()
		if err != nil {
			return fmt.Errorf("after the scrolls: %w", err)
		}
		margin := screen.Point{X: max(4, w/90), Y: g2.Bounds.Center().Y}
		add("idle", time.Now(), "8s")
		time.Sleep(8 * time.Second)
		if err := act("tap margin #1", 3*time.Second, func() error {
			return d.Tap(ctx, margin, driver.TapOptions{})
		}); err != nil {
			return err
		}
		if _, ok := find(general, func(e screen.Element) bool { return e.Bounds == g2.Bounds }); !ok {
			t.Log("the margin tap changed the page: going back")
			if err := goBack(3); err != nil {
				return err
			}
		} else {
			if err := act("tap General #3", 4*time.Second, func() error {
				return d.Tap(ctx, g2.Bounds.Center(), driver.TapOptions{})
			}); err != nil {
				return err
			}
			if err := goBack(3); err != nil {
				return err
			}
			for i := 2; i <= 3; i++ {
				if err := act(fmt.Sprintf("tap margin #%d", i), 3*time.Second, func() error {
					return d.Tap(ctx, margin, driver.TapOptions{})
				}); err != nil {
					return err
				}
			}
		}
		if err := act("home", 6*time.Second, func() error { return d.Key(ctx, driver.KeyHome) }); err != nil {
			return err
		}
		if err := act("launch Clock", 5*time.Second, func() error { return d.Launch(ctx, "com.apple.mobiletimer") }); err != nil {
			return err
		}
		// The home screen kept changing in the first run: a longer look.
		return act("home again", 8*time.Second, func() error { return d.Key(ctx, driver.KeyHome) })
	}
	runErr := run()
	stop()
	if runErr != nil {
		home(ctx, d)
	}
	if len(steps) == 0 {
		t.Fatal(runErr)
	}

	mu.Lock()
	evs := append([]event(nil), events...)
	mu.Unlock()
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].at.Before(evs[j].at) })
	t0 := steps[0].start
	f, err := os.Create(filepath.Join(dir, "events.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fmt.Fprintln(f, "ms\tkind\tdetail")
	for _, e := range evs {
		fmt.Fprintf(f, "%.1f\t%s\t%s\n", float64(e.at.Sub(t0).Microseconds())/1000, e.kind, e.detail)
	}
	sf, err := os.Create(filepath.Join(dir, "steps.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer sf.Close()
	fmt.Fprintln(sf, "start_ms\tsent_ms\tname\tsettled\twaited_ms\terr\tsettle")
	ends := map[driver.Settle]string{driver.Settled: "settled", driver.SettleLive: "live", driver.SettleTimeout: "timeout"}
	for _, s := range steps {
		fmt.Fprintf(sf, "%d\t%d\t%s\t%v\t%d\t%v\t%s\n", s.start.Sub(t0).Milliseconds(), s.sent.Sub(t0).Milliseconds(), s.name, s.settled, s.waited.Milliseconds(), s.err, ends[s.settle])
		t.Logf("%-18s sent in %4dms, %-7s after %4dms", s.name, s.sent.Sub(s.start).Milliseconds(), ends[s.settle], s.waited.Milliseconds())
	}
	t.Logf("%d frames", frames)
	if runErr != nil {
		t.Fatal(runErr)
	}
}
