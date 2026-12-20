package android

import (
	"fmt"
	"sync"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/driver/android/adb"
)

// Adding new phones automatically (driver.NewPhoneHolder; Settings ›
// Phones, GitHub DIYgod/pinky#355). On, which is how the provider starts,
// a phone on a cable or on this computer is the person's: the gateway says
// so (UseOverWiFi) as soon as it is listed, and the driver marks it
// (identity.go) and the gateway opens it, which starts scrcpy, installs
// the companion app and so on. Someone who plugs in phones or runs
// emulators for other work turns it off: a phone the driver has not used
// is then listed with driver.SetupConfirmNew, read no further than
// deviceProps' getprop, and left alone until the gateway says it is the
// person's, as one found over Wireless debugging is.
//
// "Used" is what the gateway says (UseOverWiFi): the phones Pinky has
// seen before, those the person chose Use for, and those it opened. An
// emulator Pinky started (avdLauncher.mine), or that the person started or
// used from Add phone (StartVirtual), is used too. The gateway takes a
// phone back (Unuse) when it forgets it by itself, as an emulator that
// went away, whose next run is likely another phone under the same adb
// serial; the person's removal does too (Forget).

// newPhones is the provider's side of the switch.
type newPhones struct {
	mu   sync.Mutex
	hold bool            // adding new phones automatically is off
	used map[string]bool // the phones the person uses, by id
	// avds are the AVDs the person started or used from Add phone, by
	// name, until List sees their emulator.
	avds map[string]bool
	said map[string]bool // the phones held that the log told of
}

// SetAutoAdd implements driver.NewPhoneHolder.
func (p *Provider) SetAutoAdd(on bool) {
	n := &p.newp
	n.mu.Lock()
	changed := n.hold == on
	n.hold = !on
	if on {
		n.said = nil
	}
	n.mu.Unlock()
	if changed {
		p.cfg.infof("android: adding new phones automatically: %v", on)
	}
}

// Unuse implements driver.NewPhoneHolder.
func (p *Provider) Unuse(id string) { p.newp.unuse(id) }

func (n *newPhones) use(id string) {
	if id == "" {
		return
	}
	n.mu.Lock()
	if n.used == nil {
		n.used = map[string]bool{}
	}
	n.used[id] = true
	delete(n.said, id)
	n.mu.Unlock()
}

func (n *newPhones) unuse(id string) {
	n.mu.Lock()
	delete(n.used, id)
	n.mu.Unlock()
}

// chooseAVD notes that the person started or used an AVD from Add phone.
func (n *newPhones) chooseAVD(name string) {
	n.mu.Lock()
	if n.avds == nil {
		n.avds = map[string]bool{}
	}
	n.avds[name] = true
	n.mu.Unlock()
}

// holds reports whether the driver leaves alone the phone with this id at
// a connection on a cable or this computer (trusted): adding new phones
// automatically is off and the phone is not used. An emulator Pinky
// started, or one whose AVD the person chose in Add phone, becomes used
// here. said reports, for a phone held, whether the log was told already.
func (p *Provider) holds(e adb.DeviceEntry, id string, pr *deviceProps) (held, said bool) {
	n := &p.newp
	n.mu.Lock()
	defer n.mu.Unlock()
	if pr != nil && pr.AVD != "" && n.avds[pr.AVD] {
		delete(n.avds, pr.AVD)
		n.useLocked(id)
	}
	if !n.hold || id == "" || n.used[id] || !trusted(e) {
		return false, false
	}
	if p.avd.mine(e.Serial) {
		n.useLocked(id)
		return false, false
	}
	said = n.said[id]
	if n.said == nil {
		n.said = map[string]bool{}
	}
	n.said[id] = true
	return true, said
}

func (n *newPhones) useLocked(id string) {
	if n.used == nil {
		n.used = map[string]bool{}
	}
	n.used[id] = true
}

// newDetail is what List says of a phone it holds.
const newDetail = "Pinky has not used this phone, and adding new phones automatically is off (Settings › Phones): it leaves the phone alone until the person chooses Use."

// holdNew lists the phones a List found online on a cable or this
// computer that the driver holds as waiting for the person, before
// anything else is done on them (identity.go marks only the others).
func (p *Provider) holdNew(entries []adb.DeviceEntry, infos []driver.Info, props []*deviceProps) {
	for i, e := range entries {
		if props[i] == nil || e.State != adb.StateDevice || infos[i].State != driver.StateOnline {
			continue
		}
		held, said := p.holds(e, infos[i].ID, props[i])
		if !held {
			continue
		}
		infos[i].State, infos[i].Setup, infos[i].Detail = driver.StateNeedsSetup, driver.SetupConfirmNew, newDetail
		if !said {
			p.cfg.infof("android: %s at %s (%s) is new to Pinky, and adding new phones automatically is off: waiting for the person", infos[i].ID, e.Serial, infos[i].Name)
		}
	}
}

// refuseHeld is Open's check that the phone at a connection is not one
// the driver holds (holdNew): the gateway opens only phones listed
// online, so this guards against a listing out of date.
func (p *Provider) refuseHeld(e adb.DeviceEntry, id string, pr deviceProps) error {
	n := &p.newp
	n.mu.Lock()
	hold, used := n.hold, n.used[id]
	chosen := pr.AVD != "" && n.avds[pr.AVD]
	n.mu.Unlock()
	if !hold || used || chosen || !trusted(e) || p.avd.mine(e.Serial) {
		return nil
	}
	return fmt.Errorf("android: %s: %s: %w", id, newDetail, driver.ErrOffline)
}

var _ driver.NewPhoneHolder = (*Provider)(nil)
