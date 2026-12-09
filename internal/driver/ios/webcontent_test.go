package ios

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestIsWebContent(t *testing.T) {
	for exe, want := range map[string]bool{
		"/private/preboot/Cryptexes/OS/System/Library/ExtensionKit/Extensions/WebContentExtension.appex/com.apple.WebKit.WebContent":                                  true,
		"/private/preboot/Cryptexes/OS/System/Library/ExtensionKit/Extensions/WebContentEnhancedSecurityExtension.appex/com.apple.WebKit.WebContent.EnhancedSecurity": true,
		"/private/var/containers/Bundle/Application/X/MobileSafari.app/MobileSafari":                                                                                  false,
		"/System/Library/PrivateFrameworks/WidgetKit.framework/XPCServices/com.apple.chronod":                                                                         false,
		"": false,
	} {
		if got := isWebContent(exe); got != want {
			t.Errorf("isWebContent(%q) = %v", exe, got)
		}
	}
}

// Processes in the process list: WebKit's web content, and a widget, whose
// elements have no host either.
const (
	webContentExe = "/System/Library/ExtensionKit/Extensions/WebContentExtension.appex/com.apple.WebKit.WebContent"
	widgetExtExe  = "/System/Library/ExtensionKit/Extensions/Widget.appex/Widget"
)

// A process id given to another process, once the first one is gone, does
// not keep the first one's classification: one older than webTTL is read
// again, and one older than webKeep counts as none.
func TestWebCacheFollowsProcessIDs(t *testing.T) {
	t0 := time.Now()
	var c webCache

	if unknown, old := c.stale([]int{7, 8, 7}, t0); len(unknown) != 2 || len(old) != 0 {
		t.Fatalf("stale before any learning: %v, %v", unknown, old)
	}
	c.learn([]int{7, 8}, map[uint64]string{7: webContentExe, 8: widgetExtExe}, t0)
	if !c.m[7].web || c.m[8].web {
		t.Fatalf("learned %+v", c.m)
	}
	if unknown, old := c.stale([]int{7, 8}, t0.Add(webTTL-time.Second)); len(unknown)+len(old) != 0 {
		t.Fatalf("stale within the lifetime: %v, %v", unknown, old)
	}

	// Later 7 is a widget and 8 is a page; 9 is not listed at all.
	later := t0.Add(webTTL + time.Second)
	unknown, old := c.stale([]int{7, 8, 9}, later)
	if !slices.Equal(unknown, []int{9}) || !slices.Equal(old, []int{7, 8}) {
		t.Fatalf("stale after the lifetime: %v, %v; want 9 unknown, 7 and 8 old", unknown, old)
	}
	c.learn([]int{7, 8, 9}, map[uint64]string{7: widgetExtExe, 8: webContentExe}, later)
	if c.m[7].web || !c.m[8].web {
		t.Errorf("after the processes changed: %+v", c.m)
	}
	if _, ok := c.m[9]; ok {
		t.Errorf("an unlisted process is classified: %+v", c.m)
	}
	if unknown, old := c.stale([]int{7, 8}, later.Add(webKeep)); len(unknown) != 2 || len(old) != 0 {
		t.Errorf("stale after webKeep: %v, %v; want both unknown", unknown, old)
	}
}

// A classification that expires while the process list is being read is
// made again from that list, not dropped.
func TestWebCacheKeepsWhatExpiresDuringTheRead(t *testing.T) {
	t0 := time.Now()
	var c webCache
	c.learn([]int{7}, map[uint64]string{7: webContentExe}, t0)

	pids := []int{7, 8}
	if unknown, _ := c.stale(pids, t0.Add(webKeep-time.Second)); !slices.Equal(unknown, []int{8}) {
		t.Fatalf("unknown = %v", unknown)
	}
	c.learn(pids, map[uint64]string{7: webContentExe, 8: "/usr/libexec/keyboard"}, t0.Add(webKeep+time.Second))
	if e, ok := c.m[8]; !c.m[7].web || !ok || e.web {
		t.Errorf("after the read: %+v", c.m)
	}
}

// The classification of a process another walk had (another app's page)
// is kept until webKeep, so going back to that app need not wait for the
// process list.
func TestWebCacheKeepsOtherWalks(t *testing.T) {
	t0 := time.Now()
	var c webCache
	c.learn([]int{7}, map[uint64]string{7: webContentExe}, t0)
	later := t0.Add(webTTL + time.Second)
	c.learn([]int{8}, map[uint64]string{7: webContentExe, 8: widgetExtExe}, later)
	if unknown, old := c.stale([]int{7}, later); len(unknown) != 0 || !slices.Equal(old, []int{7}) {
		t.Errorf("stale %v, %v; want 7 old, still classified", unknown, old)
	}
	c.learn([]int{8}, map[uint64]string{8: widgetExtExe}, t0.Add(webKeep))
	if _, ok := c.m[7]; ok {
		t.Errorf("7 is classified after webKeep: %+v", c.m)
	}
}

// fakeProcs plays the phone's process list: each read waits until the test
// answers it, and the reads are counted.
type fakeProcs struct {
	calls atomic.Int32
	asked chan chan procsAnswer // each read, for the test to answer
}

type procsAnswer struct {
	procs map[uint64]string
	err   error
}

func newFakeProcs() *fakeProcs { return &fakeProcs{asked: make(chan chan procsAnswer, 8)} }

func (f *fakeProcs) list(context.Context) (map[uint64]string, error) {
	f.calls.Add(1)
	ch := make(chan procsAnswer)
	f.asked <- ch
	a := <-ch
	return a.procs, a.err
}

// next returns the next read of the list, for the test to answer.
func (f *fakeProcs) next(t *testing.T) chan<- procsAnswer {
	t.Helper()
	return receive(t, f.asked, "the read of the process list")
}

// webDevice is a Device that classified process 952 as web content age
// ago, and reads the process list again through f.
func webDevice(f *fakeProcs, age time.Duration) *Device {
	d := &Device{procsFn: f.list}
	d.web.m = map[int]webEntry{952: {web: true, at: time.Now().Add(-age)}}
	return d
}

// pageWalk is a walk of the app in front (process 900) with an element of
// each of pids.
func pageWalk(pids ...int) []raxElement {
	els := []raxElement{front(900, "Browser")}
	for _, pid := range pids {
		els = append(els, raxElement{Object: &axpObject{PID: pid, ID: 2}, Label: "Page"})
	}
	return els
}

// webPIDs lists the processes of the elements marked Web.
func webPIDs(els []raxElement) []int {
	var out []int
	for _, e := range els {
		if e.Web {
			out = append(out, e.Object.PID)
		}
	}
	return out
}

// webReading returns what closes as the read of the process list in the
// background ends; it fails without one.
func webReading(t *testing.T, d *Device) <-chan struct{} {
	t.Helper()
	d.svcMu.Lock()
	defer d.svcMu.Unlock()
	if d.web.reading == nil {
		t.Fatal("the process list is not read in the background")
	}
	return d.web.reading
}

// soon returns what f returns, failing when f waits 5 s for it.
func soon[T any](t *testing.T, what string, f func() T) T {
	t.Helper()
	ch := make(chan T, 1)
	go func() { ch <- f() }()
	return receive(t, ch, what)
}

// TestMarkWebContentServesOldClassification: a read takes a classification
// older than webTTL as it is, without waiting, and the process list is
// read again in the background, once however many reads find it old
// meanwhile (GitHub issue #276: each read with a page or the keyboard on
// screen waited for the process list once its classification was 30
// seconds old).
func TestMarkWebContentServesOldClassification(t *testing.T) {
	f := newFakeProcs()
	d := webDevice(f, webTTL+time.Second)
	ctx, lookups := withLookups(context.Background())
	mark := func() []int {
		return webPIDs(soon(t, "marking web content", func() []raxElement { return d.markWebContent(ctx, pageWalk(952)) }))
	}
	if got := mark(); !slices.Equal(got, []int{952}) {
		t.Errorf("web content %v; want 952, by its old classification", got)
	}
	answer := f.next(t) // the read in the background
	done := webReading(t, d)
	for range 3 {
		if got := mark(); !slices.Equal(got, []int{952}) {
			t.Errorf("web content %v while the list is read again; want 952", got)
		}
	}
	if !soon(t, "the inspector's walk", func() bool { return d.webProcess(ctx, 952) }) {
		t.Error("the inspector's walk did not take the old classification")
	}
	select {
	case <-f.asked:
		t.Fatal("the process list was read again while it was read in the background")
	case <-time.After(50 * time.Millisecond):
	}
	// 952 went to another process meanwhile; the read in the background
	// finds it out.
	answer <- procsAnswer{procs: map[uint64]string{952: widgetExtExe}}
	receive(t, done, "the read in the background")
	if got := mark(); len(got) != 0 {
		t.Errorf("web content %v after the list was read again; want none", got)
	}
	if n := f.calls.Load(); n != 1 {
		t.Errorf("the process list was read %d times; want once", n)
	}
	if note := lookups.String(); note != "" {
		t.Errorf("note %q; want none, the reads waited for no list", note)
	}
}

// TestMarkWebContentWaitsForUnknown: a process with no classification, or
// with one older than webKeep, has the read wait for the process list,
// which classifies the walk's other processes again too.
func TestMarkWebContentWaitsForUnknown(t *testing.T) {
	for _, c := range []struct {
		name string
		age  time.Duration // of 952's classification
		walk []int
	}{
		{"new process", webTTL + time.Second, []int{952, 953}},
		{"older than webKeep", webKeep + time.Second, []int{952}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeProcs()
			d := webDevice(f, c.age)
			ctx, lookups := withLookups(context.Background())
			marked := make(chan []raxElement, 1)
			go func() { marked <- d.markWebContent(ctx, pageWalk(c.walk...)) }()
			answer := f.next(t)
			waits(t, marked, "marking web content")
			answer <- procsAnswer{procs: map[uint64]string{952: webContentExe, 953: "/usr/libexec/keyboard"}}
			if got := webPIDs(receive(t, marked, "marking web content")); !slices.Equal(got, []int{952}) {
				t.Errorf("web content %v; want 952", got)
			}
			d.svcMu.Lock()
			age, reading := time.Since(d.web.m[952].at), d.web.reading
			d.svcMu.Unlock()
			if age >= webTTL {
				t.Errorf("952's classification is %v old after the read; want it made again", age)
			}
			if reading != nil || f.calls.Load() != 1 {
				t.Errorf("%d reads of the process list, one in the background %v; want the one read waited for", f.calls.Load(), reading != nil)
			}
			if procs, _ := lookups.totals(); procs < 50*time.Millisecond {
				t.Errorf("the read waited %v for the process list; want the read it waited for counted", procs)
			}
		})
	}
}

// TestWebReadFails: a read of the process list that fails in the
// background leaves the old classification, and the next read that finds
// it old reads the list again; when a read that is waited for fails, the
// classification kept so far stands.
func TestWebReadFails(t *testing.T) {
	f := newFakeProcs()
	d := webDevice(f, webTTL+time.Second)
	ctx := context.Background()
	mark := func() []int {
		return webPIDs(soon(t, "marking web content", func() []raxElement { return d.markWebContent(ctx, pageWalk(952)) }))
	}
	mark()
	answer := f.next(t)
	done := webReading(t, d)
	answer <- procsAnswer{err: errors.New("list processes: connection reset")}
	receive(t, done, "the read in the background")
	if got := mark(); !slices.Equal(got, []int{952}) {
		t.Errorf("web content %v after the read failed; want 952, by its old classification", got)
	}
	answer = f.next(t) // read again
	done = webReading(t, d)
	answer <- procsAnswer{procs: map[uint64]string{952: webContentExe}}
	receive(t, done, "the read in the background")
	if n := f.calls.Load(); n != 2 {
		t.Errorf("the process list was read %d times; want twice", n)
	}

	d = webDevice(f, webKeep+time.Second)
	marked := make(chan []raxElement, 1)
	go func() { marked <- d.markWebContent(ctx, pageWalk(952)) }()
	f.next(t) <- procsAnswer{err: errors.New("list processes: connection reset")}
	if got := webPIDs(receive(t, marked, "marking web content")); !slices.Equal(got, []int{952}) {
		t.Errorf("web content %v after the read waited for failed; want 952, as classified before", got)
	}
}

// TestWebReadWaitsForTheKeptConnection: while another process list is read
// on the kept connection (procConn), a read that finds a classification
// older than webTTL takes it as it is and leaves reading the list again to
// a later read, which would otherwise dial a connection of its own; a
// process with no classification still has the read wait for the list.
func TestWebReadWaitsForTheKeptConnection(t *testing.T) {
	f := newFakeProcs()
	d := webDevice(f, webTTL+time.Second)
	setBusy := func(busy bool) {
		d.procs.mu.Lock()
		d.procs.busy = busy
		d.procs.mu.Unlock()
	}
	ctx := context.Background()
	mark := func(pids ...int) []int {
		return webPIDs(soon(t, "marking web content", func() []raxElement { return d.markWebContent(ctx, pageWalk(pids...)) }))
	}
	setBusy(true)
	for range 2 {
		if got := mark(952); !slices.Equal(got, []int{952}) {
			t.Errorf("web content %v while another list is read; want 952, by its old classification", got)
		}
	}
	select {
	case <-f.asked:
		t.Fatal("the process list was read in the background while another list was read on the kept connection")
	case <-time.After(50 * time.Millisecond):
	}
	d.svcMu.Lock()
	reading := d.web.reading
	d.svcMu.Unlock()
	if reading != nil {
		t.Fatal("a read in the background is begun while another list is read on the kept connection")
	}

	// A process never classified cannot wait for a later read.
	marked := make(chan []raxElement, 1)
	go func() { marked <- d.markWebContent(ctx, pageWalk(952, 953)) }()
	f.next(t) <- procsAnswer{procs: map[uint64]string{952: webContentExe, 953: webContentExe}}
	if got := webPIDs(receive(t, marked, "marking web content")); !slices.Equal(got, []int{952, 953}) {
		t.Errorf("web content %v; want 952 and 953, from the list the read waited for", got)
	}

	// Once the kept connection is free, the next read that finds the
	// classification old has the list read in the background.
	d.svcMu.Lock()
	d.web.m[952] = webEntry{web: true, at: time.Now().Add(-webTTL - time.Second)}
	d.svcMu.Unlock()
	setBusy(false)
	if got := mark(952); !slices.Equal(got, []int{952}) {
		t.Errorf("web content %v; want 952, by its old classification", got)
	}
	answer := f.next(t)
	done := webReading(t, d)
	answer <- procsAnswer{procs: map[uint64]string{952: webContentExe}}
	receive(t, done, "the read in the background")
	if n := f.calls.Load(); n != 2 {
		t.Errorf("the process list was read %d times; want twice, the one waited for and the one in the background", n)
	}
}
