package ios

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	goios "github.com/danielpaulus/go-ios/ios"
	"github.com/danielpaulus/go-ios/ios/xpc"
)

// set gives the catalog a list, as a read that ended now would.
func (c *appCatalog) set(l appList) {
	c.mu.Lock()
	now := time.Now()
	c.apps, c.byPath, c.schemes, c.at, c.from = l.apps, l.byPath, l.schemes, now, now
	c.mu.Unlock()
}

// fakeBrowse plays the phone's app list: each read waits until the test
// answers it, and the reads are counted.
type fakeBrowse struct {
	calls atomic.Int32
	asked chan chan browseAnswer // each read, for the test to answer
}

type browseAnswer struct {
	list appList
	err  error
}

func newFakeBrowse() *fakeBrowse { return &fakeBrowse{asked: make(chan chan browseAnswer, 8)} }

func (f *fakeBrowse) browse() (appList, error) {
	f.calls.Add(1)
	ch := make(chan browseAnswer)
	f.asked <- ch
	a := <-ch
	return a.list, a.err
}

// next returns the next read of the list, for the test to answer.
func (f *fakeBrowse) next(t *testing.T) chan<- browseAnswer {
	t.Helper()
	select {
	case ch := <-f.asked:
		return ch
	case <-time.After(5 * time.Second):
		t.Fatal("the app list was not read")
		return nil
	}
}

var (
	oldApp = driver.App{ID: "com.example.old", Name: "Old"}
	newApp = driver.App{ID: "com.example.new", Name: "New"}
)

// bundleOf is where listOf puts an app's bundle.
func bundleOf(a driver.App) string {
	return "/private/var/containers/Bundle/Application/" + a.Name + "/" + a.Name + ".app"
}

func listOf(apps ...driver.App) appList {
	l := appList{byPath: map[string]driver.App{}}
	for _, a := range apps {
		l.apps = append(l.apps, a)
		l.byPath[bundleOf(a)] = a
	}
	return l
}

// oldDevice is a Device whose app list, of apps, came a second more than
// appCacheTTL ago, and which reads the list again through f.
func oldDevice(f *fakeBrowse, apps ...driver.App) *Device {
	d := &Device{browseFn: f.browse, apps: &appCatalog{}}
	d.apps.set(listOf(apps...))
	d.apps.at = time.Now().Add(-appCacheTTL - time.Second)
	return d
}

func lists(c *appCatalog, id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(c.apps, func(a driver.App) bool { return a.ID == id })
}

// running returns the read of the list that runs; it fails without one.
func running(t *testing.T, c *appCatalog) *catalogRead {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reading == nil {
		t.Fatal("no read of the app list runs")
	}
	return c.reading
}

func ended(t *testing.T, r *catalogRead) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the read of the app list did not end")
	}
}

// receive returns what ch gives, failing when it gives nothing within 5 s.
func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: still waiting", what)
		var zero T
		return zero
	}
}

// waits fails when ch gives something within 50 ms: what sends on it is
// expected to wait.
func waits[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case <-ch:
		t.Fatalf("%s did not wait", what)
	case <-time.After(50 * time.Millisecond):
	}
}

// TestCatalogNowServesOldList: naming the app takes an app list older than
// appCacheTTL as it is, without waiting, and the list is read again in the
// background (GitHub issue #276: every read after it expired waited for
// the phone's whole app list).
func TestCatalogNowServesOldList(t *testing.T) {
	f := newFakeBrowse()
	d := oldDevice(f, oldApp)
	ctx, lookups := withLookups(context.Background())
	named := make(chan bool, 1)
	go func() {
		_, ok := d.listedApp(ctx, oldApp.ID)
		named <- ok
	}()
	if !receive(t, named, "naming the app") {
		t.Error("the app in the old list was not found")
	}
	answer := f.next(t) // the background read, which named did not wait for
	r := running(t, d.apps)
	answer <- browseAnswer{list: listOf(oldApp, newApp)}
	ended(t, r)
	if !r.kept || !lists(d.apps, newApp.ID) {
		t.Error("the list read in the background was not kept")
	}
	if procs, apps := lookups.totals(); procs != 0 || apps != 0 {
		t.Errorf("the read waited %v for the process list and %v for the app list; want neither", procs, apps)
	}
	if got, want := lookups.String(), "lists from the phone: app list 31s old (read again in the background)"; got != want {
		t.Errorf("note %q; want %q", got, want)
	}
	if _, ok := d.listedApp(ctx, newApp.ID); !ok || f.calls.Load() != 1 {
		t.Errorf("found %v after %d reads of the list; want the new app from the one read", ok, f.calls.Load())
	}
}

// TestCatalogReadsOneAtATime: reads that find the list old while it is read
// again start no other read, and a caller that waits for the list (the app
// list, Launch) joins the one that runs.
func TestCatalogReadsOneAtATime(t *testing.T) {
	f := newFakeBrowse()
	d := oldDevice(f, oldApp)
	ctx := context.Background()
	for range 5 {
		if _, ok := d.listedApp(ctx, oldApp.ID); !ok {
			t.Fatal("the app in the old list was not found")
		}
	}
	answer := f.next(t)
	got := make(chan []driver.App, 1)
	go func() {
		apps, err := d.listApps(ctx)
		if err != nil {
			t.Error(err)
		}
		got <- apps
	}()
	waits(t, got, "the app list")
	answer <- browseAnswer{list: listOf(oldApp, newApp)}
	if apps := receive(t, got, "the app list"); len(apps) != 2 {
		t.Errorf("app list %v; want the one read", apps)
	}
	if n := f.calls.Load(); n != 1 {
		t.Errorf("the list was read %d times; want once", n)
	}
}

// TestCatalogDropsReadAcrossInstall: a read of the app list begun before an
// install or uninstall is not kept, whether it ends before or after the
// next; naming the app then waits for a list read after it.
func TestCatalogDropsReadAcrossInstall(t *testing.T) {
	for _, oldEndsFirst := range []bool{true, false} {
		f := newFakeBrowse()
		d := oldDevice(f, oldApp)
		ctx := context.Background()
		d.listedApp(ctx, oldApp.ID) // starts a read in the background
		before := f.next(t)
		first := running(t, d.apps)
		d.appsChanged() // an install
		named := make(chan bool, 1)
		go func() {
			_, ok := d.listedApp(ctx, newApp.ID)
			named <- ok
		}()
		after := f.next(t) // the dropped list is not served
		if oldEndsFirst {
			before <- browseAnswer{list: listOf(oldApp)}
			ended(t, first)
			waits(t, named, "naming the app")
			after <- browseAnswer{list: listOf(oldApp, newApp)}
		} else {
			after <- browseAnswer{list: listOf(oldApp, newApp)}
			if !receive(t, named, "naming the app") {
				t.Errorf("old read ends first %v: the new app was not found", oldEndsFirst)
			}
			before <- browseAnswer{list: listOf(oldApp)}
			ended(t, first)
		}
		if oldEndsFirst && !receive(t, named, "naming the app") {
			t.Errorf("old read ends first %v: the new app was not found", oldEndsFirst)
		}
		if first.kept || !lists(d.apps, newApp.ID) {
			t.Errorf("old read ends first %v: the read begun before the install was kept", oldEndsFirst)
		}
		if n := f.calls.Load(); n != 2 {
			t.Errorf("old read ends first %v: %d reads of the list; want 2", oldEndsFirst, n)
		}
	}
}

// TestAppForPIDMissReadsList: a process of an app the old list lacks (one
// installed since) still has the list read for it, once, by joining the
// read in the background, and is named; a process of no app does not have
// the list read again within appRecheck.
func TestAppForPIDMissReadsList(t *testing.T) {
	f := newFakeBrowse()
	d := oldDevice(f, oldApp)
	d.procsFn = func(context.Context) (map[uint64]string, error) {
		return map[uint64]string{700: bundleOf(newApp) + "/New", 701: "/usr/libexec/helper"}, nil
	}
	ctx := context.Background()
	got := make(chan driver.App, 1)
	go func() {
		app, _ := d.appForPID(ctx, 700)
		got <- app
	}()
	answer := f.next(t)
	waits(t, got, "naming a process the old list lacks")
	answer <- browseAnswer{list: listOf(oldApp, newApp)}
	if app := receive(t, got, "naming the process"); app.ID != newApp.ID {
		t.Errorf("process 700 is %+v; want the app installed since", app)
	}
	if _, ok := d.appForPID(ctx, 701); ok {
		t.Error("a process of no app was named")
	}
	if n := f.calls.Load(); n != 1 {
		t.Errorf("the list was read %d times; want once", n)
	}
}

// TestCatalogReadFails: a read that fails leaves the old list, and the
// next read that finds it old tries again.
func TestCatalogReadFails(t *testing.T) {
	f := newFakeBrowse()
	d := oldDevice(f, oldApp)
	ctx := context.Background()
	d.listedApp(ctx, oldApp.ID)
	answer := f.next(t)
	r := running(t, d.apps)
	answer <- browseAnswer{err: errors.New("list apps: connection reset")}
	ended(t, r)
	if _, ok := d.listedApp(ctx, oldApp.ID); !ok {
		t.Error("the old list was dropped")
	}
	answer = f.next(t)
	r = running(t, d.apps)
	answer <- browseAnswer{list: listOf(oldApp, newApp)}
	ended(t, r)
	if n := f.calls.Load(); n != 2 || !lists(d.apps, newApp.ID) {
		t.Errorf("%d reads; want a second that is kept", n)
	}
}

// TestScreenAppNotesLookups: the trace says how long naming the app waited
// for the phone's lists, in durations alone.
func TestScreenAppNotesLookups(t *testing.T) {
	d := appDevice(nil, nil)
	d.procsFn = func(context.Context) (map[uint64]string, error) {
		time.Sleep(20 * time.Millisecond)
		return map[uint64]string{900: "/private/var/containers/Bundle/Application/X/Preferences.app/Preferences"}, nil
	}
	ctx, lookups := withLookups(context.Background())
	var notes []string
	app, _ := d.screenApp(ctx, []raxElement{front(900, "Settings")}, false, func(format string, args ...any) {
		notes = append(notes, fmt.Sprintf(format, args...))
	})
	if app.ID != "com.apple.Preferences" {
		t.Errorf("app %+v", app)
	}
	last := notes[len(notes)-1]
	if !strings.HasPrefix(last, "lists from the phone: process list ") {
		t.Fatalf("notes %q; want the process list's time last", notes)
	}
	for _, leak := range []string{"Settings", "Preferences", "com.apple", "/"} {
		if strings.Contains(last, leak) {
			t.Errorf("note %q names %q", last, leak)
		}
	}
	if procs, _ := lookups.totals(); procs < 20*time.Millisecond {
		t.Errorf("process list took %v; want the 20ms it waited", procs)
	}
}

func TestLookupsNote(t *testing.T) {
	var none *appLookups
	none.listed(time.Second, nil) // outside a read: counts nothing
	if none.String() != "" {
		t.Error("a nil appLookups says something")
	}
	l := &appLookups{}
	if l.String() != "" {
		t.Errorf("a read that asked for nothing notes %q", l.String())
	}
	l.listed(412*time.Millisecond, nil)
	l.listed(380*time.Millisecond, errors.New("connection reset"))
	l.waited(1310 * time.Millisecond)
	l.servedOld(31400 * time.Millisecond)
	want := "lists from the phone: process list 412ms, process list 380ms (failed), app list 1.31s, app list 31s old (read again in the background)"
	if got := l.String(); got != want {
		t.Errorf("note %q; want %q", got, want)
	}
	if procs, apps := l.totals(); procs != 792*time.Millisecond || apps != 1310*time.Millisecond {
		t.Errorf("totals %v, %v", procs, apps)
	}
}

func TestNoteReadLookups(t *testing.T) {
	var buf bytes.Buffer
	d := &Device{log: slog.New(slog.NewTextHandler(&buf, nil))}
	d.info.ID = "phone"
	ctx := context.Background()
	st := ObserveStats{Source: "remoteax", Elements: 12, Complete: true, ProcessList: 412 * time.Millisecond, AppList: 1310 * time.Millisecond}
	d.noteRead(ctx, 4*time.Second, st, nil)
	if got := buf.String(); !strings.Contains(got, "process_list=412ms") || !strings.Contains(got, "app_list=1.31s") {
		t.Errorf("logged %q; want the process list's and the app list's times", got)
	}
	buf.Reset()
	st.ProcessList, st.AppList = 0, 0
	d.noteRead(ctx, 4*time.Second, st, nil)
	if got := buf.String(); strings.Contains(got, "process_list") || strings.Contains(got, "app_list") {
		t.Errorf("logged %q; want no list times for a read that had the lists", got)
	}
}

// procFake plays the app service for procConn: each dial gets the next of
// its streams (the last one repeats), and dials and closes are counted.
type procFake struct {
	streams []func() io.Reader
	dials   atomic.Int32
	closed  atomic.Int32
}

func (f *procFake) dial(goios.DeviceEntry, string) (*xpc.Connection, error) {
	i := int(f.dials.Add(1)) - 1
	r := f.streams[min(i, len(f.streams)-1)]()
	return xpc.New(writeFunc(func(p []byte) (int, error) { return len(p), nil }), readOnly{r}, nil,
		closeFunc(func() error { f.closed.Add(1); return nil }))
}

var processList = map[string]any{"CoreDevice.output": map[string]any{
	"processTokens": []any{map[string]any{
		"processIdentifier": int64(42),
		"executableURL":     map[string]any{"relative": "file:///private/var/containers/Bundle/Application/X/Calc.app/Calc"},
	}},
}}

// processLists carries n process lists, and then ends: the phone closed the
// connection.
func processLists(n int) func() io.Reader {
	return func() io.Reader {
		var b bytes.Buffer
		for range n {
			b.Write(reply(processList)().(*bytes.Buffer).Bytes())
		}
		return &b
	}
}

// heldReader holds its first read until release closes, and says when it
// begins.
type heldReader struct {
	reading, release chan struct{}
	once             sync.Once
	r                io.Reader
}

func (h *heldReader) Read(p []byte) (int, error) {
	h.once.Do(func() {
		close(h.reading)
		<-h.release
	})
	return h.r.Read(p)
}

func listsProcess42(t *testing.T, out map[string]any, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if got := readProcesses(out); got[42] != "/private/var/containers/Bundle/Application/X/Calc.app/Calc" {
		t.Fatalf("processes %v", got)
	}
}

// TestProcessListKeepsConnection: the process list is read on one
// connection from one list to the next; when the phone closed it in
// between, the next list dials again at once.
func TestProcessListKeepsConnection(t *testing.T) {
	f := &procFake{streams: []func() io.Reader{processLists(2)}}
	p := &procConn{dial: f.dial}
	l := &link{}
	ctx := context.Background()
	for range 2 {
		out, err := p.list(ctx, l)
		listsProcess42(t, out, err)
	}
	if f.dials.Load() != 1 || f.closed.Load() != 0 {
		t.Errorf("%d dials, %d closed; want one connection, kept", f.dials.Load(), f.closed.Load())
	}
	start := time.Now()
	out, err := p.list(ctx, l) // the first connection has ended
	listsProcess42(t, out, err)
	if took := time.Since(start); took >= redialPause {
		t.Errorf("the list took %v; want no pause before dialling again", took)
	}
	if f.dials.Load() != 2 || f.closed.Load() != 1 {
		t.Errorf("%d dials, %d closed; want the closed connection replaced", f.dials.Load(), f.closed.Load())
	}
}

// TestProcessListAlongsideAnother: a list asked for while another waits for
// the phone goes on a connection of its own, closed after it, and the kept
// connection stays for the next.
func TestProcessListAlongsideAnother(t *testing.T) {
	reading, release := make(chan struct{}), make(chan struct{})
	held := func() io.Reader { return &heldReader{reading: reading, release: release, r: processLists(2)()} }
	f := &procFake{streams: []func() io.Reader{held, processLists(1)}}
	p := &procConn{dial: f.dial}
	l := &link{}
	ctx := context.Background()
	first := make(chan error, 1)
	go func() {
		out, err := p.list(ctx, l)
		if err == nil && readProcesses(out)[42] == "" {
			err = errors.New("no process 42")
		}
		first <- err
	}()
	receive(t, reading, "the first list")
	out, err := p.list(ctx, l)
	listsProcess42(t, out, err)
	if f.dials.Load() != 2 || f.closed.Load() != 1 {
		t.Errorf("%d dials, %d closed; want a connection of its own, closed", f.dials.Load(), f.closed.Load())
	}
	close(release)
	if err := receive(t, first, "the first list"); err != nil {
		t.Fatal(err)
	}
	out, err = p.list(ctx, l)
	listsProcess42(t, out, err)
	if f.dials.Load() != 2 {
		t.Errorf("%d dials; want the kept connection used", f.dials.Load())
	}
}

// TestProcessListClosedWhileRead: the device closes while a list waits for
// the phone: closing does not wait for it, and the list closes the
// connection as it ends.
func TestProcessListClosedWhileRead(t *testing.T) {
	reading, release := make(chan struct{}), make(chan struct{})
	f := &procFake{streams: []func() io.Reader{func() io.Reader {
		return &heldReader{reading: reading, release: release, r: processLists(1)()}
	}}}
	p := &procConn{dial: f.dial}
	listed := make(chan error, 1)
	go func() {
		_, err := p.list(context.Background(), &link{})
		listed <- err
	}()
	receive(t, reading, "the list")
	if s := p.take(true); s != nil {
		t.Fatal("closing took the connection a list is read on")
	}
	close(release)
	if err := receive(t, listed, "the list"); err != nil {
		t.Fatal(err)
	}
	if f.closed.Load() != 1 || p.take(true) != nil {
		t.Errorf("%d closed; want the connection closed by the list, and none kept", f.closed.Load())
	}
}

// TestProcessListConnectionLifetime: a new link (the phone woke) gets a new
// connection and closes the old; resting hands the kept one over to be
// closed; once the device closed, each list goes on its own connection.
func TestProcessListConnectionLifetime(t *testing.T) {
	f := &procFake{streams: []func() io.Reader{processLists(4)}}
	p := &procConn{dial: f.dial}
	ctx := context.Background()
	first, woken := &link{}, &link{}
	out, err := p.list(ctx, first)
	listsProcess42(t, out, err)
	out, err = p.list(ctx, woken)
	listsProcess42(t, out, err)
	if f.dials.Load() != 2 || f.closed.Load() != 1 {
		t.Errorf("%d dials, %d closed; want the old link's connection closed", f.dials.Load(), f.closed.Load())
	}
	if s := p.take(false); s == nil {
		t.Fatal("resting: no connection to close")
	} else {
		s.Close()
	}
	if f.closed.Load() != 2 {
		t.Errorf("%d closed after resting", f.closed.Load())
	}
	out, err = p.list(ctx, woken)
	listsProcess42(t, out, err)
	if s := p.take(true); s != nil {
		s.Close()
	}
	out, err = p.list(ctx, woken)
	listsProcess42(t, out, err)
	if f.dials.Load() != 4 || f.closed.Load() != 4 {
		t.Errorf("%d dials, %d closed; want a connection of its own after the device closed, closed after", f.dials.Load(), f.closed.Load())
	}
	if p.take(true) != nil {
		t.Error("a connection was kept after the device closed")
	}
}

// TestResolveAppTakesOldList: Launch finds an app by name in the list as
// it is, an old one too, without waiting for the phone; the list is read
// again in the background.
func TestResolveAppTakesOldList(t *testing.T) {
	f := newFakeBrowse()
	d := oldDevice(f, oldApp)
	got := make(chan string, 1)
	go func() {
		id, err := d.resolveApp(context.Background(), " old ")
		if err != nil {
			t.Error(err)
		}
		got <- id
	}()
	if id := receive(t, got, "finding the app"); id != oldApp.ID {
		t.Errorf("found %q; want %q", id, oldApp.ID)
	}
	answer := f.next(t) // the background read, which Launch did not wait for
	r := running(t, d.apps)
	answer <- browseAnswer{list: listOf(oldApp)}
	ended(t, r)
}

// TestResolveAppMissReadsList: an app the old list lacks (one installed
// since) is looked for again in a list read now, which joins the read the
// old list started; an app missing from a list that came within appRecheck
// is not found, without the list read again.
func TestResolveAppMissReadsList(t *testing.T) {
	f := newFakeBrowse()
	d := oldDevice(f, oldApp)
	ctx := context.Background()
	got := make(chan string, 1)
	go func() {
		id, err := d.resolveApp(ctx, newApp.Name)
		if err != nil {
			t.Error(err)
		}
		got <- id
	}()
	answer := f.next(t)
	waits(t, got, "finding an app the old list lacks")
	answer <- browseAnswer{list: listOf(oldApp, newApp)}
	if id := receive(t, got, "finding the app"); id != newApp.ID {
		t.Errorf("found %q; want the app installed since", id)
	}
	if _, err := d.resolveApp(ctx, "Missing"); !errors.Is(err, driver.ErrNotFound) {
		t.Errorf("an app not on the phone: %v; want ErrNotFound", err)
	}
	if n := f.calls.Load(); n != 1 {
		t.Errorf("the list was read %d times; want once", n)
	}
	// A list past appRecheck, though within appCacheTTL, is read again for
	// an app it lacks.
	d.apps.mu.Lock()
	d.apps.at = time.Now().Add(-appRecheck - time.Second)
	d.apps.mu.Unlock()
	failed := make(chan error, 1)
	go func() {
		_, err := d.resolveApp(ctx, "Missing")
		failed <- err
	}()
	f.next(t) <- browseAnswer{list: listOf(oldApp, newApp)}
	if err := receive(t, failed, "looking for an app not on the phone"); !errors.Is(err, driver.ErrNotFound) {
		t.Errorf("an app not on the phone: %v; want ErrNotFound", err)
	}
	if n := f.calls.Load(); n != 2 {
		t.Errorf("the list was read %d times; want twice", n)
	}
}

// TestResolveAppWaitsForFirstList: with no list yet, or after an install
// dropped it, Launch waits for one.
func TestResolveAppWaitsForFirstList(t *testing.T) {
	f := newFakeBrowse()
	d := oldDevice(f, oldApp)
	d.appsChanged()
	got := make(chan string, 1)
	go func() {
		id, _ := d.resolveApp(context.Background(), newApp.ID)
		got <- id
	}()
	answer := f.next(t)
	waits(t, got, "finding an app after an install")
	answer <- browseAnswer{list: listOf(oldApp, newApp)}
	if id := receive(t, got, "finding the app"); id != newApp.ID {
		t.Errorf("found %q; want the app just installed", id)
	}
}

// appIDs lists the apps' ids.
func appIDs(apps []driver.App) []string {
	var out []string
	for _, a := range apps {
		out = append(out, a.ID)
	}
	return out
}

// appsNowOf returns the ids of the apps d.AppsNow returns, failing when it
// waits 5 s.
func appsNowOf(t *testing.T, ctx context.Context, d driver.AppsNower) []string {
	t.Helper()
	return soon(t, "the app list as it is", func() []string {
		apps, err := d.AppsNow(ctx)
		if err != nil {
			t.Error(err)
		}
		return appIDs(apps)
	})
}

// TestAppsNowServesOldList: the gateway's list for finding the app an agent
// names (AppsNow) is the one the phone gave, an old one too, at once; it is
// read again in the background, once however many calls find it old, and
// Apps joins that read (GitHub issue #276: phone_launch waited for the
// phone's whole app list once it was 30 seconds old).
func TestAppsNowServesOldList(t *testing.T) {
	f := newFakeBrowse()
	d := oldDevice(f, oldApp)
	ctx, lookups := withLookups(context.Background())
	if got := appsNowOf(t, ctx, d); !slices.Equal(got, []string{oldApp.ID}) {
		t.Errorf("apps %v; want the old list", got)
	}
	answer := f.next(t) // the read in the background
	r := running(t, d.apps)
	for range 3 {
		if got := appsNowOf(t, ctx, d); !slices.Equal(got, []string{oldApp.ID}) {
			t.Errorf("apps %v while the list is read again; want the old list", got)
		}
	}
	select {
	case <-f.asked:
		t.Fatal("the app list was read again while it was read in the background")
	case <-time.After(50 * time.Millisecond):
	}
	listed := make(chan []driver.App, 1)
	go func() {
		apps, err := d.Apps(context.Background())
		if err != nil {
			t.Error(err)
		}
		listed <- apps
	}()
	waits(t, listed, "the app list")
	answer <- browseAnswer{list: listOf(oldApp, newApp)}
	ended(t, r)
	if got := receive(t, listed, "the app list"); len(got) != 2 {
		t.Errorf("Apps gave %v; want the list read in the background", got)
	}
	if got := appsNowOf(t, ctx, d); len(got) != 2 {
		t.Errorf("apps %v after the read; want the new list", got)
	}
	if n := f.calls.Load(); n != 1 {
		t.Errorf("the list was read %d times; want once", n)
	}
	if procs, apps := lookups.totals(); procs != 0 || apps != 0 {
		t.Errorf("waited %v for the process list and %v for the app list; want neither", procs, apps)
	}
}

// TestAppsNowWaitsForFirstList: with no list yet, or after an install or
// uninstall dropped it, AppsNow waits for one.
func TestAppsNowWaitsForFirstList(t *testing.T) {
	for _, c := range []struct {
		name string
		dev  func(*fakeBrowse) *Device
	}{
		{"no list yet", func(f *fakeBrowse) *Device { return &Device{browseFn: f.browse} }},
		{"after an install", func(f *fakeBrowse) *Device {
			d := oldDevice(f, oldApp)
			d.appsChanged()
			return d
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeBrowse()
			d := c.dev(f)
			got := make(chan []driver.App, 1)
			go func() {
				apps, err := d.AppsNow(context.Background())
				if err != nil {
					t.Error(err)
				}
				got <- apps
			}()
			answer := f.next(t)
			waits(t, got, "the app list as it is")
			answer <- browseAnswer{list: listOf(oldApp, newApp)}
			if apps := receive(t, got, "the app list as it is"); len(apps) != 2 {
				t.Errorf("apps %v; want the list read", apps)
			}
			if n := f.calls.Load(); n != 1 {
				t.Errorf("the list was read %d times; want once", n)
			}
		})
	}
}

// TestAppsNowWebDriverAgent: through WebDriverAgent the list is the one
// kept as on the CoreDevice path, a Simulator's comes from simctl, and a
// device with neither has none.
func TestAppsNowWebDriverAgent(t *testing.T) {
	phone := &WDADevice{entry: goios.DeviceEntry{DeviceID: 7}, apps: &appCatalog{}}
	phone.apps.set(listOf(oldApp))
	if got := appsNowOf(t, context.Background(), phone); !slices.Equal(got, []string{oldApp.ID}) {
		t.Errorf("phone: apps %v; want the kept list", got)
	}
	sim := &WDADevice{appsFn: func(context.Context) ([]driver.App, error) { return []driver.App{newApp}, nil }}
	if got := appsNowOf(t, context.Background(), sim); !slices.Equal(got, []string{newApp.ID}) {
		t.Errorf("Simulator: apps %v; want simctl's", got)
	}
	if _, err := (&WDADevice{}).AppsNow(context.Background()); !errors.Is(err, driver.ErrUnsupported) {
		t.Errorf("no list: %v; want ErrUnsupported", err)
	}
}

// TestAppListNotBehindServices: finding the app catalog takes no svcMu,
// which a service's dial holds for seconds without a context (GitHub issue
// #291), so the list as it is comes at once while one runs: for the
// gateway (AppsNow), for Launch by name (resolveApp) and for naming the
// app on screen (catalogNow); and an install's drop of the list
// (appsChanged) does not wait for one either.
func TestAppListNotBehindServices(t *testing.T) {
	f := newFakeBrowse()
	d := oldDevice(f, oldApp)
	d.svcMu.Lock() // a dial that takes its time
	defer d.svcMu.Unlock()
	ctx := context.Background()
	if got := appsNowOf(t, ctx, d); !slices.Equal(got, []string{oldApp.ID}) {
		t.Errorf("apps %v; want the old list", got)
	}
	answer := f.next(t) // the read in the background
	id := soon(t, "finding the app", func() string {
		id, err := d.resolveApp(ctx, "Old")
		if err != nil {
			t.Error(err)
		}
		return id
	})
	if id != oldApp.ID {
		t.Errorf("found %q; want %q", id, oldApp.ID)
	}
	if err := soon(t, "the catalog for naming the app on screen", func() error {
		_, err := d.catalogNow(ctx)
		return err
	}); err != nil {
		t.Error(err)
	}
	answer <- browseAnswer{list: listOf(oldApp)}
	soon(t, "dropping the list after an install", func() bool {
		d.appsChanged()
		return true
	})
}

func TestFindAppID(t *testing.T) {
	apps := []driver.App{
		{ID: "com.tencent.xin", Name: "微信", Aliases: []string{"WeChat"}},
		{ID: "com.apple.Preferences", Name: "Settings", System: true},
		{ID: "com.example.settings", Name: "com.apple.Preferences"}, // an id as a name loses to the id
	}
	for app, want := range map[string]string{
		"com.apple.Preferences": "com.apple.Preferences",
		"com.apple.preferences": "com.apple.Preferences",
		"settings":              "com.apple.Preferences",
		"微信":                    "com.tencent.xin",
		"wechat":                "com.tencent.xin",
		"Calculator":            "",
	} {
		if got, ok := findAppID(apps, app); got != want || ok != (want != "") {
			t.Errorf("findAppID(%q) = %q, %v; want %q", app, got, ok, want)
		}
	}
	w := &WDADevice{appsFn: func(context.Context) ([]driver.App, error) { return apps, nil }}
	if id, err := w.resolveApp(context.Background(), "WeChat"); err != nil || id != "com.tencent.xin" {
		t.Errorf("WebDriverAgent path: %q, %v", id, err)
	}
	if _, err := w.resolveApp(context.Background(), "Calculator"); !errors.Is(err, driver.ErrNotFound) {
		t.Errorf("WebDriverAgent path, an app not on the phone: %v", err)
	}
}
