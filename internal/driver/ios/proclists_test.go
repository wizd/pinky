package ios

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// shortProcWait makes callers wait 50ms for a process list, for the test.
func shortProcWait(t *testing.T) {
	t.Helper()
	old := procListWait
	procListWait = 50 * time.Millisecond
	t.Cleanup(func() { procListWait = old })
}

// A read whose process list does not come in time waits for it once: its
// other lookups wait for the same list, not another, and not again. The
// list goes on after the read gave up, with a context of its own, and the
// next read has it (GitHub issue #330).
func TestProcListLateWaitsOnce(t *testing.T) {
	shortProcWait(t)
	f := newFakeProcs()
	var listCtx context.Context
	d := &Device{procsFn: func(ctx context.Context) (map[uint64]string, error) {
		listCtx = ctx
		return f.list(ctx)
	}}
	ctx, look := withLookups(context.Background())
	start := time.Now()
	if _, err := d.processPaths(ctx); !errors.Is(err, errProcListLate) {
		t.Fatalf("first lookup: %v; want errProcListLate", err)
	}
	answer := f.next(t)
	again := time.Now()
	if _, err := d.processPaths(ctx); !errors.Is(err, errProcListLate) {
		t.Fatalf("second lookup: %v; want errProcListLate", err)
	}
	if took := time.Since(again); took > 40*time.Millisecond {
		t.Errorf("the second lookup waited %v; want no wait", took)
	}
	if n := f.calls.Load(); n != 1 {
		t.Errorf("%d lists asked for; want one, which both lookups wait for", n)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("the read waited %v", took)
	}
	if s := look.String(); strings.Count(s, "(not in time)") != 2 {
		t.Errorf("trace %q; want both lists not in time", s)
	}
	if listCtx.Err() != nil {
		t.Fatal("the list was cut short as the read gave up")
	}
	answer <- procsAnswer{procs: map[uint64]string{900: "/App"}}
	// The next read waits for no list: it has the late one, then reads a
	// new one when it asks again.
	deadline := time.Now().Add(5 * time.Second)
	for {
		d.plists.mu.Lock()
		run, last := d.plists.run, d.plists.last
		d.plists.mu.Unlock()
		if run == nil && last != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the late list was not kept")
		}
		time.Sleep(5 * time.Millisecond)
	}
	ctx2, _ := withLookups(context.Background())
	got := make(chan map[uint64]string, 1)
	go func() {
		m, _ := d.processPaths(ctx2)
		got <- m
	}()
	f.next(t) <- procsAnswer{procs: map[uint64]string{901: "/Other"}}
	if m := receive(t, got, "the next read's list"); m[901] != "/Other" {
		t.Errorf("next read got %v; want the new list", m)
	}
}

// A read whose list does not come in time takes the last list that came,
// when it is younger than procLastKeep.
func TestProcListLateServesOlder(t *testing.T) {
	shortProcWait(t)
	f := newFakeProcs()
	d := &Device{procsFn: f.list}
	got := make(chan map[uint64]string, 1)
	go func() {
		m, _ := d.processPaths(context.Background())
		got <- m
	}()
	f.next(t) <- procsAnswer{procs: map[uint64]string{900: "/App"}}
	receive(t, got, "the first list")

	ctx, look := withLookups(context.Background())
	m, err := d.processPaths(ctx)
	if err != nil || m[900] != "/App" {
		t.Fatalf("late lookup: %v, %v; want the older list", m, err)
	}
	if s := look.String(); !strings.Contains(s, "(not in time: an older list served)") {
		t.Errorf("trace %q", s)
	}
	f.next(t) <- procsAnswer{procs: map[uint64]string{}}

	// One too old serves no read.
	deadline := time.Now().Add(5 * time.Second)
	for {
		d.plists.mu.Lock()
		run := d.plists.run
		d.plists.mu.Unlock()
		if run == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the list did not end")
		}
		time.Sleep(5 * time.Millisecond)
	}
	d.plists.mu.Lock()
	d.plists.lastAt = time.Now().Add(-procLastKeep)
	d.plists.mu.Unlock()
	ctx, _ = withLookups(context.Background())
	if _, err := d.processPaths(ctx); !errors.Is(err, errProcListLate) {
		t.Errorf("with an old list: %v; want errProcListLate", err)
	}
	f.next(t) <- procsAnswer{procs: map[uint64]string{}}
}

// A caller outside a screen read (stopping an app, say) has a list of its
// own, asked for now, and no older one.
func TestProcListOutsideReadOwnList(t *testing.T) {
	shortProcWait(t)
	f := newFakeProcs()
	d := &Device{procsFn: f.list}
	ctx, _ := withLookups(context.Background())
	if _, err := d.processPaths(ctx); !errors.Is(err, errProcListLate) {
		t.Fatalf("read: %v", err)
	}
	readList := f.next(t)
	got := make(chan error, 1)
	go func() {
		_, err := d.processPaths(context.Background())
		got <- err
	}()
	own := f.next(t)
	if n := f.calls.Load(); n != 2 {
		t.Errorf("%d lists; want the caller's own", n)
	}
	if err := receive(t, got, "the caller's wait"); !errors.Is(err, errProcListLate) {
		t.Errorf("caller: %v; want errProcListLate and no older list", err)
	}
	readList <- procsAnswer{procs: map[uint64]string{}}
	own <- procsAnswer{procs: map[uint64]string{}}
}
