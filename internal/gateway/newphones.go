package gateway

import (
	"github.com/DIYgod/pinky/internal/driver"
)

// New phones while adding new phones automatically is off.
//
// With the switch off (Options.HoldNewPhones, SetAutoAdd), a provider that
// implements driver.NewPhoneHolder lists a phone Pinky has not used, on a
// cable or on this computer, with driver.SetupConfirmNew and does nothing
// on it. The gateway treats it as a found phone (foundLocked): agents do
// not see it, nothing records it as the person's, and it leaves the list
// once it is gone. Use (UseFoundPhone) makes it the person's like any
// phone Pinky used. Ignore (IgnoreFoundPhone) takes it off the list while
// it stays listed: unplugging it, quitting the emulator, restarting
// Pinky, turning the switch back on, or starting or using the emulator
// from Add phone (unremove) brings it back. Ignore does not remove it as
// RemoveDevice does, because an emulator's id (its adb serial) is reused
// by the next emulator on that port.

// initAutoAdd sets the switch before the first discovery (New).
func (g *Gateway) initAutoAdd(on bool) {
	g.autoAdd = on
	for _, p := range g.opt.Providers {
		if h, ok := p.(driver.NewPhoneHolder); ok {
			h.SetAutoAdd(on)
		}
	}
}

// SetAutoAdd turns adding new phones automatically on or off. Off, a phone
// Pinky has not used waits for the person's Use before Pinky does anything
// on it; on, such phones are added again as they connect, ignored ones
// included.
func (g *Gateway) SetAutoAdd(on bool) {
	g.mu.Lock()
	changed := g.autoAdd != on
	g.autoAdd = on
	if on {
		clear(g.ignored)
	}
	g.mu.Unlock()
	for _, p := range g.opt.Providers {
		if h, ok := p.(driver.NewPhoneHolder); ok {
			h.SetAutoAdd(on)
		}
	}
	if changed {
		g.log.Info("add new phones automatically", "on", on)
		g.discoverSoon()
	}
}

// AutoAdd reports whether new phones are added automatically.
func (g *Gateway) AutoAdd() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.autoAdd
}

// newLocked reports whether the phone is new and waits for the person's
// Use or Ignore. The caller holds g.mu.
func newLocked(d *device) bool {
	return foundLocked(d) && d.info.Setup == driver.SetupConfirmNew
}

// ignoredLocked reports whether a listing is a new phone the person
// ignored, which stays off the list. A listing of the phone that is no
// longer new (it was used, or the switch is on) ends the ignoring. The
// caller holds g.mu.
func (g *Gateway) ignoredLocked(info driver.Info) bool {
	if !g.ignored[info.ID] {
		return false
	}
	if info.State == driver.StateNeedsSetup && info.Setup == driver.SetupConfirmNew {
		return true
	}
	delete(g.ignored, info.ID)
	return false
}

// ignoreNewLocked takes a new phone off the list while it stays listed.
// The caller holds g.mu.
func (g *Gateway) ignoreNewLocked(d *device) {
	g.ignored[d.id] = true
	g.dropWindowLocked(d.id)
	delete(g.devices, d.id)
}

// unuse tells the provider that a phone the gateway forgot by itself (an
// emulator that went away) is new again.
func unuse(p driver.Provider, id string) {
	if h, ok := p.(driver.NewPhoneHolder); ok {
		h.Unuse(id)
	}
}
