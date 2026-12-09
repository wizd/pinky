package gateway

import (
	"context"
	"strings"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/history"
)

// The phones Pinky has seen stay on the list across restarts. While Pinky
// runs, a phone that leaves stays on the list, offline (discover), and
// Pinky keeps a record of each phone it opened, or saw on its cable
// trusting the computer (knowLocked). At start the records give the
// phones that are not back their offline cards (loadSeen), the ones they
// would have had had Pinky kept running: the iPhone left at home, the
// Android phone on Wi-Fi that the adb server cannot reach. A phone a
// provider lists connects as usual, and agents choose among the phones
// that are connected, as before (Connect).
//
// Not every record makes a card:
//   - a virtual phone's: a Simulator or an emulator is listed while it
//     runs, and the person starts it again from Add phone › Virtual phone
//     (an emulator's adb serial even names a port its next run may not
//     have, emulatorGrace);
//   - one under the adb serial of an Android phone's connection
//     (connectionSerial), which older versions, and phones whose serial
//     the shell may not read, recorded: the phone is listed under its own
//     serial, or under that address again once it is back there;
//   - a phone its provider may not use (PINKY_DEVICES, limitedProvider);
//   - a phone of a platform no provider here serves;
//   - a phone the person removed, whose record went with it
//     (RemoveDevice), and which the records leave out besides
//     (history.Store.SeenDevices).
//
// The card says when Pinky last had the phone (DeviceView.LastSeen): the
// record's last sighting, which Pinky keeps when the phone connects
// (open), when it disconnects (setOffline) and when Pinky quits with it
// connected (Close).

// limitedProvider is a provider that may use only some phones, as under
// PINKY_DEVICES (cmd/pinky): the records of the others give no cards.
type limitedProvider interface {
	MayUse(id string) bool
}

// loadSeen gives the phones Pinky has seen, and the person did not
// remove (loadKnown reads no removed phone's record), their offline cards
// before the first discovery, which lists
// those that are back. After loadKnown, which reads the records, and
// loadPaused, whose cards stay as they are. As a paused phone's card, one
// counts as away from its cable (unlistedAt) only once a listing leaves
// it out: one that failed says nothing of a phone that never left its
// cable (discover).
func (g *Gateway) loadSeen() {
	for id, rec := range g.names {
		if rec.Virtual || g.devices[id] != nil || connectionSerial(rec) {
			continue
		}
		var p driver.Provider
		for _, x := range g.opt.Providers {
			if string(x.Platform()) == rec.Platform {
				p = x
				break
			}
		}
		if p == nil {
			continue
		}
		if l, ok := p.(limitedProvider); ok && !l.MayUse(id) {
			continue
		}
		d := newDevice(p, driver.Info{ID: id, Platform: driver.Platform(rec.Platform), Name: rec.Name, Model: rec.Model,
			OSVersion: rec.OSVersion, Backend: rec.Backend, Connection: rec.Connection, State: driver.StateOffline})
		d.lastSeen = rec.LastSeen
		g.devices[id] = d
	}
}

// connectionSerial reports whether an Android phone's record is under the
// adb serial of one of its connections rather than under the phone's own
// serial: an address ("192.168.1.42:5555", "[fe80::1]:5555"), a name that
// Wireless debugging's discovery gave ("adb-<serial>-<suffix>._adb-tls-
// connect._tcp"), or the entry the driver lists for a phone whose USB
// driver is missing ("usbdriver:…"), told as adb.DeviceEntry.Wireless
// tells them.
func connectionSerial(rec history.Device) bool {
	if rec.Platform != string(driver.Android) {
		return false
	}
	id := rec.ID
	return strings.Contains(id, ":") || strings.Contains(id, "._adb-tls-connect.") || strings.Contains(id, "._adb._tcp")
}

// seenNowLocked records that Pinky had the phone until at, when it
// disconnected, also in its record. The caller holds g.mu.
func (g *Gateway) seenNowLocked(d *device, at time.Time) {
	d.lastSeen = at
	if g.store == nil {
		return
	}
	id := d.id
	g.rec.do(func(ctx context.Context) error {
		return g.store.SeenDevicesAt(ctx, []string{id}, at)
	})
}
