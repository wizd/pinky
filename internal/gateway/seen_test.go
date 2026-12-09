package gateway

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/demo"
	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/history"
)

// TestSeenAfterRestart: a phone Pinky had stays on the list after a
// restart while it is away: offline, under the name and the connection it
// had, saying when Pinky last had it, which for one connected as Pinky
// quit is when it quit. An agent that names no phone gets the one that is
// connected, and one that names the away phone hears it is offline. Back,
// the phone connects as before.
func TestSeenAfterRestart(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	p, _, _ := newTwoPhones()
	g := twoPhones(t, dir, p)
	waitOpen(t, g, "pixel")
	waitOpen(t, g, "mi")
	g.Flush()
	quit := time.Now().Truncate(time.Millisecond)
	g.Close()

	p2, _, _ := newTwoPhones()
	p2.unplugged["mi"] = true
	g = twoPhones(t, dir, p2)
	waitIDs(t, g, "mi", "pixel")
	waitOpen(t, g, "pixel")
	v, _ := viewOf(g, "mi")
	if v.Status != DeviceOffline || v.StatusLine != "Offline" || v.Info.State != driver.StateOffline ||
		v.Info.Name != "Mi 10 Pro" || v.Info.Platform != driver.Android || v.Info.Connection != "wifi" {
		t.Errorf("the Mi after a restart: %+v", v)
	}
	if v.LastSeen.Before(quit) || v.LastSeen.After(time.Now()) {
		t.Errorf("the Mi was last seen %v, want when Pinky quit, %v", v.LastSeen, quit)
	}
	if v, _ := viewOf(g, "pixel"); !v.LastSeen.IsZero() {
		t.Errorf("the Pixel, connected, says it was last seen %v", v.LastSeen)
	}

	s := g.OpenSession(agent)
	defer s.Close()
	res := s.Connect(ctx, ConnectRequest{Task: "Look at the menu"})
	mustStatus(t, res, StatusSettled)
	if res.Device != "pixel" {
		t.Errorf("an agent that named no phone got %q, want the Pixel", res.Device)
	}
	s2 := g.OpenSession(agent)
	defer s2.Close()
	if res := s2.Connect(ctx, ConnectRequest{Call: Call{Device: "mi"}, Task: "Read the news"}); res.Error != ErrDeviceOffline {
		t.Errorf("connecting to the away Mi: %+v", res)
	}

	p2.set(func(p *netProvider) { delete(p.unplugged, "mi") })
	waitOpen(t, g, "mi")
	if v, _ := viewOf(g, "mi"); v.Status == DeviceOffline || !v.LastSeen.IsZero() {
		t.Errorf("the Mi back: %+v", v)
	}
}

// limitedNet is a netProvider that may use only some phones
// (limitedProvider), as under PINKY_DEVICES.
type limitedNet struct {
	*netProvider
	deny string
}

func (l *limitedNet) MayUse(id string) bool { return id != l.deny }

// TestSeenNoCard: the records that give no card at start: a virtual
// phone's, also one from before records said so; one under the adb serial
// of an Android phone's connection; a phone's that its provider may not
// use, or that no provider here serves; a removed phone's. A phone's own
// record gives one, which stays past discovery passes.
func TestSeenNoCard(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	st, err := history.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	seen := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	for _, d := range []history.Device{
		{ID: "kept", Platform: "android", Name: "Kept", Connection: "usb"},
		{ID: "emu", Platform: "android", Name: "Pixel 9 emulator", Virtual: true},
		{ID: "emulator-5554", Platform: "android", Name: "An emulator, recorded before version 10"},
		{ID: "192.168.1.42:5555", Platform: "android", Name: "Over adb tcpip"},
		{ID: "[fe80::1]:5555", Platform: "android", Name: "Over IPv6"},
		{ID: "adb-3e8be48e-AbCdEf._adb-tls-connect._tcp", Platform: "android", Name: "Wireless debugging"},
		{ID: "usbdriver:USB\\VID_18D1&PID_4EE7\\FA6C20303860", Platform: "android", Name: "No USB driver"},
		{ID: "denied", Platform: "android", Name: "Not in PINKY_DEVICES"},
		{ID: "00008110-001E30C9262A801E", Platform: "ios", Name: "An iPhone, no iOS provider here"},
		{ID: "gone", Platform: "android", Name: "Removed"},
	} {
		d.LastSeen = seen
		if err := st.SaveDevice(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetDeviceRemoved(ctx, "gone", true); err != nil {
		t.Fatal(err)
	}
	st.Close()

	g := twoPhones(t, dir, &limitedNet{netProvider: newNetProvider(), deny: "denied"})
	waitIDs(t, g, "kept")
	v, _ := viewOf(g, "kept")
	if v.Status != DeviceOffline || v.Info.Name != "Kept" || v.Info.Connection != "usb" || !v.LastSeen.Equal(seen) {
		t.Errorf("the kept phone: %+v", v)
	}
	time.Sleep(100 * time.Millisecond) // discovery passes, every 20ms
	if got := ids(g); !slices.Equal(got, []string{"kept"}) {
		t.Errorf("after discovery passes: %q", got)
	}
}

// TestSeenVirtual: an emulator Pinky opened gets no card at the next start
// once it is shut down: its record says it is virtual.
func TestSeenVirtual(t *testing.T) {
	dir := t.TempDir()
	phones := func() *netProvider {
		emu := demo.NewDevice("emu", "Pixel 9 emulator", driver.Android)
		emu.SetVirtual(true)
		return newNetProvider(demo.NewDevice("pixel", "Pixel 9", driver.Android), emu)
	}
	g := twoPhones(t, dir, phones())
	waitOpen(t, g, "emu")
	waitOpen(t, g, "pixel")
	g.Flush()
	g.Close()

	p := phones()
	p.unplugged["emu"] = true
	g = twoPhones(t, dir, p)
	waitIDs(t, g, "pixel")
	time.Sleep(100 * time.Millisecond)
	if got := ids(g); !slices.Equal(got, []string{"pixel"}) {
		t.Errorf("after discovery passes: %q", got)
	}
}

// TestSeenLastSeen: a phone that leaves while Pinky runs says when Pinky
// last had it, and its record keeps that for the next start: it was not
// connected as Pinky quit, so its card says when it left.
func TestSeenLastSeen(t *testing.T) {
	dir := t.TempDir()
	p, _, _ := newTwoPhones()
	g := twoPhones(t, dir, p)
	waitOpen(t, g, "pixel")
	left := time.Now()
	p.set(func(p *netProvider) { p.unplugged["pixel"] = true })
	waitFor(t, "the Pixel offline", func() bool {
		v, _ := viewOf(g, "pixel")
		return v.Status == DeviceOffline
	})
	v, _ := viewOf(g, "pixel")
	if v.LastSeen.Before(left) || v.LastSeen.After(time.Now()) {
		t.Errorf("the Pixel left at %v, says it was last seen %v", left, v.LastSeen)
	}
	was := v.LastSeen.Truncate(time.Millisecond)
	g.Flush()
	time.Sleep(50 * time.Millisecond) // past the time Pinky quits at
	g.Close()

	p2, _, _ := newTwoPhones()
	p2.unplugged["pixel"] = true
	g = twoPhones(t, dir, p2)
	waitIDs(t, g, "mi", "pixel")
	if v, _ := viewOf(g, "pixel"); v.Status != DeviceOffline || !v.LastSeen.Equal(was) {
		t.Errorf("the Pixel after a restart: %+v, want it last seen %v", v, was)
	}
}

// TestSeenRemove: removing a phone that is away after a restart takes it
// off the list, also at the next start, while the provider lists it over
// Wi-Fi again; a phone on a cable removed so is back once it is plugged in
// (remove.go).
func TestSeenRemove(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	p, _, _ := newTwoPhones()
	g := twoPhones(t, dir, p)
	waitOpen(t, g, "pixel")
	waitOpen(t, g, "mi")
	g.Flush()
	g.Close()

	p2, _, _ := newTwoPhones()
	p2.unplugged["mi"] = true
	p2.unplugged["pixel"] = true
	g = twoPhones(t, dir, p2)
	waitIDs(t, g, "mi", "pixel")
	for _, id := range []string{"mi", "pixel"} {
		if err := g.RemoveDevice(ctx, id, RemoveOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	waitIDs(t, g)
	g.Flush()
	g.Close()

	p3, _, _ := newTwoPhones()
	p3.unplugged["pixel"] = true
	g = twoPhones(t, dir, p3)
	time.Sleep(100 * time.Millisecond)
	if got := ids(g); len(got) != 0 {
		t.Fatalf("removed phones back after a restart: %q", got)
	}
	p3.set(func(p *netProvider) { delete(p.unplugged, "pixel") })
	waitIDs(t, g, "pixel")
	waitOpen(t, g, "pixel")
}

// TestSeenPaused: a paused phone that is away after a restart keeps the
// card loadPaused gives it.
func TestSeenPaused(t *testing.T) {
	dir := t.TempDir()
	p, _, _ := newTwoPhones()
	g := twoPhones(t, dir, p)
	waitOpen(t, g, "mi")
	if err := g.PauseDevice("mi"); err != nil {
		t.Fatal(err)
	}
	g.Flush()
	g.Close()

	p2, _, _ := newTwoPhones()
	p2.unplugged["mi"] = true
	g = twoPhones(t, dir, p2)
	waitIDs(t, g, "mi", "pixel")
	mustPaused(t, g, "mi")
	g.mu.Lock()
	why := g.devices["mi"].offlineWhy
	g.mu.Unlock()
	if why != pausedWhy {
		t.Errorf("the paused Mi's card is offline for %q, want %q", why, pausedWhy)
	}
	stayClosed(t, g, "mi")
}

// failingOpen is an airProvider whose phones do not open, as an iPhone
// that waits for a step its driver does not say.
type failingOpen struct{ *airProvider }

func (failingOpen) Open(context.Context, string) (driver.Device, error) {
	return nil, errors.New("not now")
}

// TestSeenOnACable: an iPhone seen on its cable trusting the computer has
// a record though Pinky never opened it (knowLocked), and at the next
// start a card that says it was on the cable.
func TestSeenOnACable(t *testing.T) {
	dir := t.TempDir()
	g := twoPhones(t, dir, failingOpen{newAirProvider(demo.NewDevice("iphone", "iPhone 17", driver.IOS))})
	waitIDs(t, g, "iphone")
	waitFor(t, "the iPhone's record", func() bool {
		g.Flush()
		recs, _ := g.store.SeenDevices(context.Background())
		return len(recs) == 1
	})
	g.Close()

	g = twoPhones(t, dir, newAirProvider())
	waitIDs(t, g, "iphone")
	if v, _ := viewOf(g, "iphone"); v.Status != DeviceOffline || v.Info.Connection != "usb" || v.Info.Platform != driver.IOS || v.LastSeen.IsZero() {
		t.Errorf("the iPhone after a restart: %+v", v)
	}
}
