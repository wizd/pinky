package gateway

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/demo"
	"github.com/DIYgod/pinky/internal/driver"
)

// holdingProvider lists one Android phone as the Android driver does with
// adding new phones automatically off (driver.NewPhoneHolder): one not used
// (UseOverWiFi) is listed with driver.SetupConfirmNew and not opened.
type holdingProvider struct {
	*stepProvider
	hmu       sync.Mutex
	hold      bool
	holdFirst *bool // hold at the first List
	used      map[string]bool
	unused    []string
}

func newHoldingProvider(info driver.Info) *holdingProvider {
	p := &holdingProvider{stepProvider: &stepProvider{dev: demo.NewDevice(info.ID, info.Name, driver.Android)}, used: map[string]bool{}}
	p.list(&info)
	return p
}

func (p *holdingProvider) List(ctx context.Context) ([]driver.Info, error) {
	infos, err := p.stepProvider.List(ctx)
	p.hmu.Lock()
	defer p.hmu.Unlock()
	if p.holdFirst == nil {
		h := p.hold
		p.holdFirst = &h
	}
	for i := range infos {
		if p.heldLocked(infos[i]) {
			infos[i].State, infos[i].Setup, infos[i].Detail = driver.StateNeedsSetup, driver.SetupConfirmNew, "New."
		}
	}
	return infos, err
}

func (p *holdingProvider) heldLocked(info driver.Info) bool {
	return p.hold && !p.used[info.ID] && info.State == driver.StateOnline
}

func (p *holdingProvider) Open(ctx context.Context, id string) (driver.Device, error) {
	p.mu.Lock()
	info := p.info
	p.mu.Unlock()
	p.hmu.Lock()
	held := info != nil && p.heldLocked(*info)
	p.hmu.Unlock()
	if held {
		return nil, driver.ErrOffline
	}
	return p.stepProvider.Open(ctx, id)
}

func (p *holdingProvider) UseOverWiFi(id string) {
	p.hmu.Lock()
	p.used[id] = true
	p.hmu.Unlock()
}

func (p *holdingProvider) SetAutoAdd(on bool) {
	p.hmu.Lock()
	p.hold = !on
	p.hmu.Unlock()
}

func (p *holdingProvider) Unuse(id string) {
	p.hmu.Lock()
	delete(p.used, id)
	p.unused = append(p.unused, id)
	p.hmu.Unlock()
}

func (p *holdingProvider) state(id string) (used bool, holdFirst *bool, unused []string) {
	p.hmu.Lock()
	defer p.hmu.Unlock()
	return p.used[id], p.holdFirst, append([]string(nil), p.unused...)
}

var newPixel = driver.Info{ID: "pixel-new", Platform: driver.Android, Name: "Lab Pixel", Connection: "usb", Backend: "scrcpy", State: driver.StateOnline}

func holdingGateway(t *testing.T, p driver.Provider, dir string, hold bool) *Gateway {
	t.Helper()
	g, _ := newTestGateway(t, func(o *Options) {
		o.Providers = []driver.Provider{p}
		o.DataDir = dir
		o.HoldNewPhones = hold
	})
	return g
}

// TestNewPhoneWaitsForUse: with adding new phones automatically off from
// the start, a phone Pinky has not used waits for the person, unseen by
// agents and not recorded as theirs; Use opens it, and is remembered.
func TestNewPhoneWaitsForUse(t *testing.T) {
	dir := t.TempDir()
	p := newHoldingProvider(newPixel)
	g := holdingGateway(t, p, dir, true)
	if _, first, _ := p.state(newPixel.ID); first == nil || !*first {
		t.Fatal("the provider was not told before the first discovery")
	}
	if g.AutoAdd() {
		t.Fatal("AutoAdd on with HoldNewPhones")
	}
	v := viewUntil(t, g, newPixel.ID, "the new phone", func(v DeviceView) bool { return v.StatusLine == "New phone" })
	if v.Status != DeviceNeedsSetup || v.Info.Setup != driver.SetupConfirmNew {
		t.Fatalf("new phone = %+v", v)
	}
	time.Sleep(60 * time.Millisecond) // a few passes (DiscoverEvery 20 ms)
	if used, _, _ := p.state(newPixel.ID); used {
		t.Fatal("a new phone was made the person's before Use")
	}

	// Agents do not see it.
	s := g.OpenSession(agent)
	t.Cleanup(s.Close)
	for _, ref := range []string{"Lab Pixel", newPixel.ID, ""} {
		res := s.Connect(context.Background(), ConnectRequest{Task: "look", Device: ref})
		if _, list, _ := strings.Cut(res.Message, "Connected phones:"); !res.IsError() || strings.Contains(list, "Lab Pixel") {
			t.Fatalf("an agent reached or saw the new phone with %q: %+v", ref, res)
		}
	}

	if err := g.UseFoundPhone(newPixel.ID); err != nil {
		t.Fatal(err)
	}
	waitOnline(t, g, newPixel.ID)
	if used, _, _ := p.state(newPixel.ID); !used {
		t.Fatal("Use did not reach the provider")
	}
	g.Flush()
	g.Close()

	// Remembered: after a restart the provider knows it before it lists.
	p2 := newHoldingProvider(newPixel)
	g2 := holdingGateway(t, p2, dir, true)
	if used, _, _ := p2.state(newPixel.ID); !used {
		t.Fatal("after a restart the phone is not the person's")
	}
	waitOnline(t, g2, newPixel.ID)
}

// TestNewPhoneIgnore: Ignore takes a new phone off the list while it stays
// listed, without removing it; unplugged and plugged in again, it waits
// again; turning the switch on adds it.
func TestNewPhoneIgnore(t *testing.T) {
	p := newHoldingProvider(newPixel)
	g := holdingGateway(t, p, t.TempDir(), true)
	viewUntil(t, g, newPixel.ID, "the new phone", func(v DeviceView) bool { return v.StatusLine == "New phone" })
	if err := g.IgnoreFoundPhone(context.Background(), newPixel.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := viewOf(g, newPixel.ID); ok {
		t.Fatal("an ignored phone stayed on the list")
	}
	time.Sleep(80 * time.Millisecond) // a few passes still list it
	if _, ok := viewOf(g, newPixel.ID); ok {
		t.Fatal("an ignored phone came back while it stayed plugged in")
	}
	g.mu.Lock()
	removed := g.removed[newPixel.ID]
	g.mu.Unlock()
	if removed {
		t.Fatal("Ignore removed the phone")
	}

	// Unplugged, then plugged in again: new again.
	p.list(nil)
	waitFor(t, "the ignoring to end", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return !g.ignored[newPixel.ID]
	})
	p.list(&newPixel)
	viewUntil(t, g, newPixel.ID, "the new phone again", func(v DeviceView) bool { return v.StatusLine == "New phone" })

	// Ignored again, then the switch goes on: it is added.
	if err := g.IgnoreFoundPhone(context.Background(), newPixel.ID); err != nil {
		t.Fatal(err)
	}
	g.SetAutoAdd(true)
	waitOnline(t, g, newPixel.ID)
	if used, _, _ := p.state(newPixel.ID); !used {
		t.Fatal("with the switch on the phone was not made the person's")
	}
}

// TestNewPhoneGone: a new phone unplugged before the person chose leaves
// the list; nothing is kept of it.
func TestNewPhoneGone(t *testing.T) {
	p := newHoldingProvider(newPixel)
	g := holdingGateway(t, p, t.TempDir(), true)
	viewUntil(t, g, newPixel.ID, "the new phone", func(v DeviceView) bool { return v.StatusLine == "New phone" })
	p.list(nil)
	waitFor(t, "the new phone gone", func() bool { _, ok := viewOf(g, newPixel.ID); return !ok })
}

// TestNewPhoneSwitchOff: turned off while Pinky runs, a phone already used
// stays connected, and a new one plugged in afterwards waits.
func TestNewPhoneSwitchOff(t *testing.T) {
	p := newHoldingProvider(newPixel)
	g := holdingGateway(t, p, t.TempDir(), false)
	waitOnline(t, g, newPixel.ID)
	g.SetAutoAdd(false)
	if g.AutoAdd() {
		t.Fatal("AutoAdd still on")
	}
	time.Sleep(60 * time.Millisecond)
	if v, _ := viewOf(g, newPixel.ID); v.Info.State != driver.StateOnline {
		t.Fatalf("a used phone after the switch went off: %+v", v)
	}

	other := newHoldingProvider(driver.Info{ID: "pixel-other", Platform: driver.Android, Name: "Other Pixel", Connection: "usb", Backend: "scrcpy", State: driver.StateOnline})
	other.SetAutoAdd(false)
	g2 := holdingGateway(t, other, t.TempDir(), true)
	viewUntil(t, g2, "pixel-other", "the new phone", func(v DeviceView) bool { return v.Info.Setup == driver.SetupConfirmNew })
	if err := g2.UseFoundPhone("nobody"); !errors.Is(err, ErrUnknownDevice) {
		t.Fatalf("UseFoundPhone of an unknown phone: %v", err)
	}
}

// TestNewPhoneEmulatorForgotten: an emulator the gateway forgets by itself
// once it went away is new again for its provider (Unuse), and the next
// emulator under its serial waits for the person.
func TestNewPhoneEmulatorForgotten(t *testing.T) {
	saved := emulatorGrace
	emulatorGrace = 50 * time.Millisecond
	t.Cleanup(func() { emulatorGrace = saved })
	emu := driver.Info{ID: "emulator-5554", Platform: driver.Android, Name: "pinky-api36", Connection: "usb", Backend: "scrcpy",
		State: driver.StateOnline, Virtual: true}
	p := newHoldingProvider(emu)
	p.UseOverWiFi(emu.ID) // started from Add phone
	g := holdingGateway(t, p, t.TempDir(), true)
	waitOnline(t, g, emu.ID)
	p.list(nil)
	waitFor(t, "the emulator forgotten", func() bool { _, ok := viewOf(g, emu.ID); return !ok })
	waitFor(t, "Unuse", func() bool { _, _, unused := p.state(emu.ID); return len(unused) == 1 && unused[0] == emu.ID })
	p.list(&emu)
	viewUntil(t, g, emu.ID, "the next emulator new", func(v DeviceView) bool { return v.Info.Setup == driver.SetupConfirmNew })
}
