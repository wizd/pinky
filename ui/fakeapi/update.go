package fakeapi

import (
	"context"
	"fmt"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/gateway"
)

// SetCompanion sets a fake Android phone's companion app, such as
// driver.CompanionOutdated for an older build.
func (a *API) SetCompanion(deviceID string, s driver.CompanionState) {
	a.mu.Lock()
	if d := a.device(deviceID); d != nil {
		d.companion = s
	}
	a.mu.Unlock()
	a.emit(gateway.Event{Kind: gateway.EventDevices, DeviceID: deviceID})
}

// SetCompanionSignedElsewhere makes a fake Android phone's companion app one
// signed with another key, which UpdateCompanion and InstallCompanion leave
// as it is (driver.ErrNeedsReplace) and ReplaceCompanion replaces. cs is
// what its state says: driver.CompanionPublicKey for the old public key,
// driver.CompanionSignedElsewhere for another, or driver.CompanionOutdated
// for a key Android does not show, which the first install finds out
// (signed_elsewhere then). driver.CompanionNewerElsewhere is a build newer
// than the bundled one, which not even ReplaceCompanion replaces
// (driver.ErrNewerElsewhere).
func (a *API) SetCompanionSignedElsewhere(deviceID string, cs driver.CompanionState) {
	a.mu.Lock()
	if d := a.device(deviceID); d != nil {
		d.companion, d.replace, d.hiddenKey = cs, true, cs == driver.CompanionOutdated
	}
	a.mu.Unlock()
	a.emit(gateway.Event{Kind: gateway.EventDevices, DeviceID: deviceID})
}

// SetReplaceError makes ReplaceCompanion fail on the phone with err after it
// removed the app signed with another key: the phone has no app then.
func (a *API) SetReplaceError(deviceID string, err error) {
	a.mu.Lock()
	if d := a.device(deviceID); d != nil {
		d.replaceErr = err
	}
	a.mu.Unlock()
}

// errSignedElsewhere is what an update or install of an app signed with
// another key fails with at once, where its state says so.
var errSignedElsewhere = fmt.Errorf("fakeapi: the installed companion is signed with another key: %w", driver.ErrNeedsReplace)

// errNewerElsewhere is what an update, install or reinstall of an app signed
// with another key and newer than the bundled build fails with at once,
// changing nothing.
var errNewerElsewhere = fmt.Errorf("fakeapi: the installed companion is newer than the bundled one and signed with another key: %w", driver.ErrNewerElsewhere)

// refuseInPlace is how an update or install in place of an app signed with
// another key ends: a key its state did not show, Android's refusal makes
// known (signed_elsewhere).
func (d *device) refuseInPlace() error {
	if !d.hiddenKey {
		return errSignedElsewhere
	}
	d.companion, d.hiddenKey = driver.CompanionSignedElsewhere, false
	return fmt.Errorf("fakeapi: install: Failure [INSTALL_FAILED_UPDATE_INCOMPATIBLE: signatures do not match]: %w", driver.ErrNeedsReplace)
}

// SetCompanionUpdateAsks makes a fake Android phone ask before installs
// over USB, as phones do whose Google Play Protect checks them:
// UpdateCompanion refuses with driver.ErrNeedsPerson, and the person's
// Update (InstallCompanion) goes through.
func (a *API) SetCompanionUpdateAsks(deviceID string) {
	a.mu.Lock()
	if d := a.device(deviceID); d != nil {
		d.updateAsks = true
	}
	a.mu.Unlock()
}

// UpdateCompanion updates an older fake companion app without asking, as
// Gateway.UpdateCompanion does, taking a second; it refuses while an agent
// task runs on the phone, and leaves one signed with another key.
func (a *API) UpdateCompanion(ctx context.Context, deviceID string) (driver.CompanionUpdate, error) {
	cs, err := a.CompanionState(ctx, deviceID)
	if err != nil {
		return driver.CompanionUpdate{}, err
	}
	res := driver.CompanionUpdate{From: "0.1.0 (75)", To: "0.1.0 (130)"}
	switch cs {
	case driver.CompanionOutdated:
	case driver.CompanionPublicKey, driver.CompanionSignedElsewhere:
		res.To = res.From
		return res, errSignedElsewhere
	case driver.CompanionNewerElsewhere:
		res.To = res.From
		return res, errNewerElsewhere
	default:
		res.From = res.To
		return res, nil
	}
	a.mu.Lock()
	if d := a.device(deviceID); d != nil && d.updateAsks {
		a.mu.Unlock()
		return driver.CompanionUpdate{}, fmt.Errorf("Google Play Protect checks installs over USB on this phone: %w", driver.ErrNeedsPerson)
	}
	// A phone that blocks installs over USB (SetInstallError) blocks
	// updates too.
	if d := a.device(deviceID); d != nil && d.installErr != nil {
		err := d.installErr
		a.mu.Unlock()
		return res, err
	}
	for _, t := range a.tasks {
		if t.view.DeviceID == deviceID && t.view.Ended.IsZero() {
			a.mu.Unlock()
			return driver.CompanionUpdate{}, gateway.ErrPhoneInUse
		}
	}
	a.mu.Unlock()
	select {
	case <-ctx.Done():
		return driver.CompanionUpdate{}, ctx.Err()
	case <-time.After(time.Duration(float64(time.Second) / a.opt.Speed)):
	}
	a.mu.Lock()
	d := a.device(deviceID)
	if d == nil {
		a.mu.Unlock()
		return driver.CompanionUpdate{}, fmt.Errorf("fakeapi: no device %q: %w", deviceID, driver.ErrNotFound)
	}
	if d.replace {
		err := d.refuseInPlace()
		a.mu.Unlock()
		a.emit(gateway.Event{Kind: gateway.EventDevices, DeviceID: deviceID})
		res.To = res.From
		return res, err
	}
	d.companion = driver.CompanionReady
	a.updates = append(a.updates, deviceID)
	a.mu.Unlock()
	a.emit(gateway.Event{Kind: gateway.EventDevices, DeviceID: deviceID})
	res.Updated = true
	return res, nil
}

// CompanionUpdates lists the phones UpdateCompanion updated.
func (a *API) CompanionUpdates() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.updates...)
}

// ReplaceCompanion reinstalls the fake companion app, as
// Gateway.ReplaceCompanion does, taking a few seconds: one signed with
// another key is removed, data and all, and the new one installed.
// SetInstallError's error refuses it before anything is removed, as the
// phone refuses the install that checks it takes the new app, and
// SetReplaceError's fails the install after the removal. An app signed
// with the same key it installs as InstallCompanion does; a newer one
// signed with another key it leaves as it is (driver.ErrNewerElsewhere).
func (a *API) ReplaceCompanion(ctx context.Context, deviceID string) (driver.CompanionReplace, error) {
	cs, err := a.CompanionState(ctx, deviceID)
	if err != nil {
		return driver.CompanionReplace{}, err
	}
	res := driver.CompanionReplace{From: "0.1.0 (75)", To: "0.1.0 (130)"}
	switch cs {
	case driver.CompanionMissing:
		res.From = ""
	case driver.CompanionNewerElsewhere:
		res.From = "0.1.0 (150)"
		res.To = res.From
		return res, errNewerElsewhere
	}
	a.mu.Lock()
	d := a.device(deviceID)
	replace := d != nil && d.replace
	a.mu.Unlock()
	if !replace {
		if err := a.InstallCompanion(ctx, deviceID); err != nil {
			res.To = res.From
			return res, err
		}
		return res, nil
	}
	select {
	case <-ctx.Done():
		res.To = res.From
		return res, ctx.Err()
	case <-time.After(time.Duration(float64(4*time.Second) / a.opt.Speed)):
	}
	a.mu.Lock()
	d = a.device(deviceID)
	switch {
	case d == nil:
		a.mu.Unlock()
		return driver.CompanionReplace{}, fmt.Errorf("fakeapi: no device %q: %w", deviceID, driver.ErrNotFound)
	case d.installErr != nil:
		err := d.installErr
		a.mu.Unlock()
		res.To = res.From
		return res, err
	}
	res.OldPublicKey = d.companion == driver.CompanionPublicKey
	d.replace, d.hiddenKey = false, false
	a.replaces = append(a.replaces, deviceID)
	err = d.replaceErr
	if err != nil {
		d.companion = driver.CompanionMissing
		res.To, res.Removed, res.OldPublicKey = "", true, false
	} else {
		// Its service is off again after the check, as after an install.
		d.companion, res.Replaced = driver.CompanionReady, true
	}
	a.mu.Unlock()
	a.emit(gateway.Event{Kind: gateway.EventDevices, DeviceID: deviceID})
	return res, err
}

// Replaces lists the phones whose companion app ReplaceCompanion removed.
func (a *API) Replaces() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.replaces...)
}
