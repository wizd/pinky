package android

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/driver/android/scrcpy"
)

type fakeAppList struct {
	calls atomic.Int32
	asked chan chan listAnswer
}

type listAnswer struct {
	apps []scrcpy.App
	err  error
}

func newFakeAppList() *fakeAppList {
	return &fakeAppList{asked: make(chan chan listAnswer, 8)}
}

func (f *fakeAppList) list(ctx context.Context) ([]scrcpy.App, error) {
	f.calls.Add(1)
	ch := make(chan listAnswer, 1)
	f.asked <- ch
	select {
	case ans := <-ch:
		return ans.apps, ans.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (f *fakeAppList) next(t *testing.T) chan listAnswer {
	t.Helper()
	select {
	case ch := <-f.asked:
		return ch
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for app list read")
		return nil
	}
}

func newAppsNowDevice(t *testing.T, f *fakeAppList) *Device {
	t.Helper()
	p := newClonePhone()
	p.users = "Users:\n\tUserInfo{0:Owner:c13} running\n"
	d := newCloneDevice(t, p)
	d.listApps = f.list
	return d
}

func appIDs(apps []driver.App) []string {
	out := make([]string, len(apps))
	for i, a := range apps {
		out[i] = a.ID
	}
	return out
}

func TestAppsNowServesOldListAndJoinsRefresh(t *testing.T) {
	f := newFakeAppList()
	d := newAppsNowDevice(t, f)
	oldApps := []driver.App{{ID: "com.example.old", Name: "Old"}}
	d.apps = oldApps
	d.appsAt = time.Now().Add(-2 * appsTTL)

	ctx := context.Background()
	got, err := d.AppsNow(ctx)
	if err != nil {
		t.Fatalf("AppsNow: %v", err)
	}
	if !slices.Equal(appIDs(got), []string{"com.example.old"}) {
		t.Fatalf("AppsNow = %v; want old list", got)
	}

	// Background refresh started once; repeated AppsNow calls and appName do
	// not block on I/O and do not start a second read.
	answer := f.next(t)
	for range 3 {
		got, err = d.AppsNow(ctx)
		if err != nil || !slices.Equal(appIDs(got), []string{"com.example.old"}) {
			t.Fatalf("AppsNow during refresh = %v, %v", got, err)
		}
		if name := d.appName("com.example.old"); name != "Old" {
			t.Fatalf("appName during refresh = %q; want Old", name)
		}
	}
	select {
	case <-f.asked:
		t.Fatal("started a second app list read while one was running")
	case <-time.After(40 * time.Millisecond):
	}

	// Apps joins the in-flight background refresh instead of starting another.
	listed := make(chan []driver.App, 1)
	go func() {
		apps, err := d.Apps(ctx)
		if err != nil {
			t.Errorf("Apps: %v", err)
		}
		listed <- apps
	}()
	select {
	case <-listed:
		t.Fatal("Apps returned before background refresh finished")
	case <-time.After(40 * time.Millisecond):
	}

	answer <- listAnswer{apps: []scrcpy.App{
		{Package: "com.example.old", Name: "Old"},
		{Package: "com.example.new", Name: "New"},
	}}
	select {
	case apps := <-listed:
		if !slices.Equal(appIDs(apps), []string{"com.example.old", "com.example.new"}) {
			t.Fatalf("Apps = %v; want refreshed list", apps)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Apps")
	}

	got, err = d.AppsNow(ctx)
	if err != nil || !slices.Equal(appIDs(got), []string{"com.example.old", "com.example.new"}) {
		t.Fatalf("AppsNow after refresh = %v, %v", got, err)
	}
	if n := f.calls.Load(); n != 1 {
		t.Fatalf("listApps called %d times; want 1", n)
	}
}

func TestAppsNowWaitsForFirstListAndAppsChanged(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*Device)
	}{
		{"no list yet", func(*Device) {}},
		{"after appsChanged", func(d *Device) {
			d.apps = []driver.App{{ID: "com.example.old", Name: "Old"}}
			d.appsAt = time.Now()
			d.appsChanged()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeAppList()
			d := newAppsNowDevice(t, f)
			tc.setup(d)

			done := make(chan []driver.App, 1)
			go func() {
				apps, err := d.AppsNow(context.Background())
				if err != nil {
					t.Errorf("AppsNow: %v", err)
				}
				done <- apps
			}()
			answer := f.next(t)
			select {
			case <-done:
				t.Fatal("AppsNow returned before read finished")
			case <-time.After(40 * time.Millisecond):
			}
			answer <- listAnswer{apps: []scrcpy.App{{Package: "com.example.fresh", Name: "Fresh"}}}
			select {
			case apps := <-done:
				if !slices.Equal(appIDs(apps), []string{"com.example.fresh"}) {
					t.Fatalf("AppsNow = %v; want fresh list", apps)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for AppsNow")
			}
		})
	}
}

func TestAppsChangedDiscardsInFlightRead(t *testing.T) {
	f := newFakeAppList()
	d := newAppsNowDevice(t, f)
	d.apps = []driver.App{{ID: "com.example.old", Name: "Old"}}
	d.appsAt = time.Now().Add(-2 * appsTTL)

	// Start a background refresh from the stale list.
	if _, err := d.AppsNow(context.Background()); err != nil {
		t.Fatalf("AppsNow: %v", err)
	}
	first := f.next(t)

	// An install/uninstall invalidates the cache while the first read is in flight.
	d.appsChanged()

	done := make(chan []driver.App, 1)
	go func() {
		apps, err := d.AppsNow(context.Background())
		if err != nil {
			t.Errorf("AppsNow after appsChanged: %v", err)
		}
		done <- apps
	}()
	second := f.next(t)

	// Finishing the stale read must not satisfy the post-invalidation caller or
	// overwrite the cache.
	first <- listAnswer{apps: []scrcpy.App{{Package: "com.example.stale", Name: "Stale"}}}
	select {
	case got := <-done:
		t.Fatalf("AppsNow accepted pre-invalidation read: %v", got)
	case <-time.After(40 * time.Millisecond):
	}

	second <- listAnswer{apps: []scrcpy.App{{Package: "com.example.installed", Name: "Installed"}}}
	select {
	case got := <-done:
		if !slices.Equal(appIDs(got), []string{"com.example.installed"}) {
			t.Fatalf("AppsNow = %v; want post-install list", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for post-install AppsNow")
	}
}

func TestResolveAppIDUsesAppsNowAndBackgroundDelegates(t *testing.T) {
	f := newFakeAppList()
	d := newAppsNowDevice(t, f)
	d.apps = []driver.App{{ID: "com.example.old", Name: "Old"}}
	d.appsAt = time.Now().Add(-2 * appsMaxAge) // older than both appsTTL and appsMaxAge

	ctx := context.Background()
	bg := &Background{d: d}
	var an driver.AppsNower = bg
	got, err := an.AppsNow(ctx)
	if err != nil || !slices.Equal(appIDs(got), []string{"com.example.old"}) {
		t.Fatalf("Background.AppsNow = %v, %v", got, err)
	}
	answer := f.next(t)

	// Existing app resolves immediately from the cached list even past appsMaxAge.
	id, err := d.resolveAppID(ctx, "Old")
	if err != nil || id != "com.example.old" {
		t.Fatalf("resolveAppID(Old) = %q, %v", id, err)
	}

	// Missing app joins the in-flight refresh once and finds the newly installed app.
	resolved := make(chan string, 1)
	go func() {
		id, err := d.resolveAppID(ctx, "New")
		if err != nil {
			t.Errorf("resolveAppID(New): %v", err)
		}
		resolved <- id
	}()
	select {
	case <-resolved:
		t.Fatal("resolveAppID(New) returned before refresh completed")
	case <-time.After(40 * time.Millisecond):
	}
	answer <- listAnswer{apps: []scrcpy.App{
		{Package: "com.example.old", Name: "Old"},
		{Package: "com.example.new", Name: "New"},
	}}
	select {
	case id := <-resolved:
		if id != "com.example.new" {
			t.Fatalf("resolveAppID(New) = %q; want com.example.new", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for resolveAppID(New)")
	}
	if n := f.calls.Load(); n != 1 {
		t.Fatalf("listApps called %d times; want 1", n)
	}
}
