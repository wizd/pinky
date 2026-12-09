package driver

import (
	"context"
	"errors"
)

// CompanionUpdate says what an automatic update of the companion app did.
type CompanionUpdate struct {
	// From and To are the versions before and after, as people read them:
	// "0.1.0 (75)".
	From, To string
	// Updated is false when the phone already had the bundled build or a
	// newer one.
	Updated bool
	// Replaced and OldPublicKey are always false: an update no longer
	// replaces an app signed with another key, which only a reinstall the
	// person confirms does (CompanionReplacer, CompanionReplace). Until
	// 2026-12-06 an update removed such an app, with its data, and installed
	// the bundled one in its place (Replaced), saying whether its key was
	// the public one of the builds until 2026-11-08 (OldPublicKey).
	Replaced, OldPublicKey bool
	// ServiceOn: the app's accessibility service is on afterwards. An
	// update leaves it off, as the end of a task does: it comes on while an
	// agent works on the phone. What the end of a task leaves on, such as
	// a service Pinky on the phone keeps on (on-phone mode), stays on.
	ServiceOn bool
}

// CompanionUpdater updates an installed companion app without asking the
// person, for automatic updates while the phone is free. Unlike
// CompanionInstaller it never installs an app that is not there and never
// turns the service on. It refuses with ErrNeedsPerson when the phone would
// ask its owner (Google Play Protect checks installs over USB), and with
// ErrNeedsReplace, unchanged, when the app is signed with another key: only
// a reinstall, which deletes the app's data, replaces that, and only the
// person decides on it (CompanionReplacer); with ErrNewerElsewhere,
// unchanged, when the app is also newer than the bundled build
// (CompanionNewerElsewhere).
type CompanionUpdater interface {
	UpdateCompanion(ctx context.Context) (CompanionUpdate, error)
}

// ErrNeedsPerson means the update would ask the person on the phone, so it
// waits for them to click Update.
var ErrNeedsPerson = errors.New("the phone would ask its owner to allow the update")
