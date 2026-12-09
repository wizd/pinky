package gateway

import (
	"context"
	"errors"
	"fmt"

	"github.com/DIYgod/pinky/internal/driver"
)

// ErrPhoneInUse means an agent holds the phone, so an automatic update of
// its companion app waits.
var ErrPhoneInUse = errors.New("an agent is using the phone")

// UpdateCompanion updates a phone's companion app without asking the
// person, for the client's automatic updates (driver.CompanionUpdater). It
// refuses while an agent holds the phone, and holds the phone's action lock
// while it installs, so an agent that connects meanwhile waits for the
// update rather than reading the screen through an app being replaced. An
// app signed with another key stays as it is (driver.ErrNeedsReplace). The
// person's own Update button uses InstallCompanion, and their Reinstall
// ReplaceCompanion.
//
// The driver puts in the log what each update it runs did
// (docs/notes/android.md); an update that never reaches it is logged here,
// with the reason, so that each automatic update leaves a line.
func (g *Gateway) UpdateCompanion(ctx context.Context, deviceID string) (driver.CompanionUpdate, error) {
	notTried := func(err error) (driver.CompanionUpdate, error) {
		g.log.Info("companion automatic update not tried", "device", deviceID, "err", err)
		return driver.CompanionUpdate{}, err
	}
	d, err := g.device(deviceID)
	if err != nil {
		return notTried(err)
	}
	d.act.Lock()
	defer d.act.Unlock()
	g.mu.Lock()
	dev, leased := d.dev, d.lease != nil
	g.mu.Unlock()
	if dev == nil {
		return notTried(driver.ErrOffline)
	}
	if leased {
		return notTried(ErrPhoneInUse)
	}
	cu, ok := dev.(driver.CompanionUpdater)
	if !ok {
		return notTried(fmt.Errorf("%s cannot update its companion app by itself: %w", d.name(), driver.ErrUnsupported))
	}
	res, err := cu.UpdateCompanion(ctx)
	if res.Updated {
		g.emit(Event{Kind: EventDevices, DeviceID: deviceID})
	}
	return res, err
}
