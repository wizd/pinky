package gateway

import (
	"context"
	"errors"
	"fmt"

	"github.com/DIYgod/pinky/internal/driver"
)

// A foldable phone's fold (driver.SwitchFold) is one more switch of
// phone_device, asked, recorded and put back like the others
// (docs/notes/device-switches.md). The driver sets it through
// driver.Folder rather than driver.Switcher, since an iPhone over
// CoreDevice folds but has no other switch: switcherOf puts the two
// together, so the rest of the gateway sees one driver.Switcher, and a
// change of the fold alone never moves the task to the helper.

// switcherOf returns dev's switches, its fold among them when it folds; nil
// when it has none.
func switcherOf(dev driver.Device) driver.Switcher {
	sw, _ := dev.(driver.Switcher)
	if f, ok := dev.(driver.Folder); ok && f.Foldable() {
		return folding{sw: sw, f: f}
	}
	return sw
}

// switchNames lists the switches of sw, in the order they are set.
func switchNames(sw driver.Switcher) []string {
	if _, ok := sw.(folding); ok {
		return append(append([]string(nil), driver.Switches...), driver.SwitchFold)
	}
	return driver.Switches
}

// needsSwitcher reports whether want sets a switch other than the fold:
// one a phone without a driver.Switcher only has through the helper.
func needsSwitcher(want []switchSet) bool {
	for _, w := range want {
		if w.name != driver.SwitchFold {
			return true
		}
	}
	return false
}

// folding is a phone's switches with its fold.
type folding struct {
	sw driver.Switcher // nil: the phone has no other switch
	f  driver.Folder
}

func (s folding) Switch(ctx context.Context, name string) (string, error) {
	if name == driver.SwitchFold {
		return s.f.Fold(ctx)
	}
	if s.sw == nil {
		return "", noOtherSwitch(name)
	}
	return s.sw.Switch(ctx, name)
}

func (s folding) SetSwitch(ctx context.Context, name, value string) error {
	if name == driver.SwitchFold {
		return s.f.SetFold(ctx, value)
	}
	if s.sw == nil {
		return noOtherSwitch(name)
	}
	return s.sw.SetSwitch(ctx, name, value)
}

// noOtherSwitch is what a foldable without a driver.Switcher (an iPhone
// over CoreDevice) says of another switch: a change of it moves the task
// to the helper (Session.Device), a read cannot.
func noOtherSwitch(name string) error {
	return fmt.Errorf("an iPhone or iPad on CoreDevice has %s through Pinky on the iPhone, which a change moves the task to when it is installed: %w", switchNoun(name), driver.ErrUnsupported)
}

// noteMaybeChanged adds a fold that failed to the task's change log when
// the phone may have folded all the same: the hinge's reports went out
// before the driver could tell (the read back failed, or the wait ran
// out). The fold read now is what is put back from, unless the read fails
// too; putting back compares as always, so a fold the person made
// meanwhile stays.
func (g *Gateway) noteMaybeChanged(ctx context.Context, l *lease, sw driver.Switcher, w switchSet, err error) {
	if w.name != driver.SwitchFold || errors.Is(err, driver.ErrUnsupported) {
		return
	}
	set := w.value
	if now, err := sw.Switch(context.WithoutCancel(ctx), w.name); err == nil {
		if now == w.was {
			return // nothing moved
		}
		set = now
	}
	g.mu.Lock()
	g.noteSwitchLocked(l, w.name, w.was, set)
	g.mu.Unlock()
}
