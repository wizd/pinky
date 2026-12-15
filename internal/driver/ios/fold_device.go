package ios

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"math"
	"strings"
	"sync"
	"time"

	goios "github.com/danielpaulus/go-ios/ios"

	"github.com/DIYgod/pinky/internal/driver"
)

var (
	_ driver.Folder = (*Device)(nil)
	_ driver.Folder = (*WDADevice)(nil)
)

// foldAskAgain is how long after a question about the hinge that got no
// answer either way Pinky asks again.
const foldAskAgain = time.Minute

// mayFold reports whether a phone of this model and system could fold: an
// iPhone on iOS 27 or later. No other is asked: no foldable iPhone runs
// anything older.
func mayFold(model, osVersion string) bool {
	return strings.HasPrefix(model, "iPhone") && parseVersion(osVersion).Major >= 27
}

// errNoHinge is what a phone without a hinge answers.
var errNoHinge = fmt.Errorf("this phone does not fold: only a foldable iPhone, such as the iPhone Duo, opens and closes: %w", driver.ErrUnsupported)

// hinges keeps what each phone, by its id, answered about its hinge, for
// the helper's device of the same phone (WDADevice.Foldable), which then
// need not ask.
var hinges sync.Map // string → bool

// hingeOf returns what the phone with this id answered, if it did.
func hingeOf(id string) (has, known bool) {
	v, ok := hinges.Load(id)
	if !ok {
		return false, false
	}
	return v.(bool), true
}

// initHinge points the hinge at the device's tunnel.
func (d *Device) initHinge() {
	d.hinge.entry = func() (goios.DeviceEntry, error) { return d.link().entry, nil }
	d.hinge.log = d.log.Info
	d.foldFirst = make(chan struct{})
}

// askHingeLater asks the phone whether it has a hinge, in the background
// and on a connection of its own: every iPhone on iOS 27 is asked when its
// displays are first read, and opening the phone or reading its displays
// must not wait for the answer, which takes up to hingeAsk when the phone
// gives none. Callers set foldAsked.
func (d *Device) askHingeLater(e goios.DeviceEntry) {
	go func() {
		svc := coreDevice(e, deviceInfoService)
		defer svc.Close()
		d.askHinge(context.Background(), svc)
	}()
}

// askHinge asks the phone whether it has a hinge, over svc. A phone with
// one has two screens whatever its model, and its displays are followed
// once the device runs (watchDisplays).
func (d *Device) askHinge(ctx context.Context, svc *cdService) {
	defer d.foldOnce.Do(func() {
		if d.foldFirst != nil {
			close(d.foldFirst)
		}
	})
	has, known := d.hinge.ask(ctx, svc)
	if !known {
		return
	}
	hinges.Store(d.info.ID, has)
	d.foldKnown.Store(true)
	if !has {
		return
	}
	d.foldable.Store(true)
	d.mu.Lock()
	d.two = true
	running := d.running
	d.mu.Unlock()
	select {
	case <-d.done:
		return
	default:
	}
	if running {
		d.startWatch()
	}
}

// Foldable implements driver.Folder: the phone said it has a hinge. When
// it gave no answer when its displays were first read, it is asked again
// in the background, at most once a foldAskAgain.
func (d *Device) Foldable() bool {
	if d.foldable.Load() {
		return true
	}
	if d.foldKnown.Load() || !mayFold(d.info.Model, d.info.OSVersion) {
		return false
	}
	asked := d.foldAsked.Load()
	if asked != 0 && d.foldFirst != nil {
		// The first question may still be under way, just after the
		// phone was opened: wait for its answer.
		t := time.NewTimer(hingeAsk)
		select {
		case <-d.foldFirst:
		case <-t.C:
		}
		t.Stop()
		if d.foldable.Load() {
			return true
		}
		if d.foldKnown.Load() {
			return false
		}
	}
	if asked != 0 && time.Since(time.Unix(0, asked)) < foldAskAgain {
		return false
	}
	if d.foldAsked.CompareAndSwap(asked, time.Now().UnixNano()) {
		go func() {
			// link may wake a resting phone: no call waits for that.
			if l := d.link(); l != nil {
				d.askHingeLater(l.entry)
			}
		}()
	}
	return false
}

// Fold implements driver.Folder.
func (d *Device) Fold(ctx context.Context) (string, error) {
	if !d.Foldable() {
		return "", errNoHinge
	}
	return d.hinge.fold(ctx)
}

// SetFold implements driver.Folder. It returns once the hinge reads the
// posture and the phone shows its screen: the outer one closed, the inner
// one half open and open; the stream moves to it as it does when the
// person folds the phone. When the phone does not list both its screens,
// the hinge alone says.
func (d *Device) SetFold(ctx context.Context, value string) error {
	if !d.Foldable() {
		return errNoHinge
	}
	return d.hinge.setFold(ctx, value, func(ctx context.Context, value string) bool {
		if _, err := d.readDisplayNow(ctx); err != nil {
			return false
		}
		d.mu.Lock()
		ds := d.dinfo.Displays
		d.mu.Unlock()
		cover, ok := coverInFront(ds)
		return !ok || cover == (value == driver.FoldClosed)
	})
}

// coverInFront reports whether the display Pinky shows (chooseDisplay) is
// the smaller of the phone's own: a foldable's outer screen. ok is false
// when the phone lists fewer than two of its own with a size.
func coverInFront(ds []displayEntry) (cover, ok bool) {
	e, found := chooseDisplay(ds)
	if !found || !e.own() {
		return false, false
	}
	area := func(d displayEntry) int { return d.Width * d.Height }
	others := 0
	larger := false
	for _, o := range ds {
		if !o.own() || o.Width <= 0 || o.Height <= 0 || o.key() == e.key() {
			continue
		}
		others++
		larger = larger || area(o) > area(e)
	}
	if others == 0 {
		return false, false
	}
	return larger, true
}

// The helper's device folds the same way, over its tunnel: a task that
// moved to the helper (to turn the screen, say) still folds, and puts the
// fold back when it ends. When WebDriverAgent was running already and the
// device has no tunnel (l), the hinge dials one of its own the first time
// it needs it, which Close ends. A Simulator has neither, and never folds.

// Foldable implements driver.Folder. It takes the answer the phone gave
// the CoreDevice device (hinges), and otherwise asks in the background,
// as every iPhone on iOS 27 is asked: a phone_device call does not wait
// for a tunnel and an answer.
func (d *WDADevice) Foldable() bool {
	if !mayFold(d.info.Model, d.info.OSVersion) || (d.l == nil && d.entry.Properties.SerialNumber == "") {
		return false
	}
	d.foldMu.Lock()
	defer d.foldMu.Unlock()
	if d.hinge.entry == nil {
		d.hinge.entry = d.foldEntry
		if d.log != nil {
			d.hinge.log = d.log.Info
		}
	}
	if has, known := hingeOf(d.info.ID); known {
		return has
	}
	if d.foldKnown {
		return d.foldable
	}
	if !d.foldAsked.IsZero() && time.Since(d.foldAsked) < foldAskAgain {
		return false
	}
	d.foldAsked = time.Now()
	go d.askHinge()
	return false
}

// askHinge asks the phone whether it has a hinge, over the hinge's tunnel.
func (d *WDADevice) askHinge() {
	e, err := d.foldEntry()
	if err != nil {
		return
	}
	svc := coreDevice(e, deviceInfoService)
	defer svc.Close()
	has, known := d.hinge.ask(context.Background(), svc)
	if known {
		hinges.Store(d.info.ID, has)
	}
	d.foldMu.Lock()
	d.foldKnown, d.foldable = known, has
	d.foldMu.Unlock()
}

// foldEntry returns the tunnel's entry for the hinge: the device's tunnel,
// else one of the hinge's own.
func (d *WDADevice) foldEntry() (goios.DeviceEntry, error) {
	if d.l != nil {
		return d.l.entry, nil
	}
	d.foldLMu.Lock()
	defer d.foldLMu.Unlock()
	if d.foldClosed {
		return goios.DeviceEntry{}, errors.New("a tunnel for the hinge: the device is closed")
	}
	if d.foldL == nil {
		ctx, cancel := context.WithTimeout(context.Background(), wakeTimeout)
		defer cancel()
		l, err := dialLinkEntry(ctx, d.entry)
		if err != nil {
			return goios.DeviceEntry{}, fmt.Errorf("a tunnel for the hinge: %w", err)
		}
		d.foldL = l
	}
	return d.foldL.entry, nil
}

// closeFoldLink ends the hinge's own tunnel, if it dialed one.
func (d *WDADevice) closeFoldLink() {
	d.foldLMu.Lock()
	defer d.foldLMu.Unlock()
	d.foldClosed = true // a question still under way dials none
	if d.foldL != nil {
		d.foldL.Close()
		d.foldL = nil
	}
}

// Fold implements driver.Folder.
func (d *WDADevice) Fold(ctx context.Context) (string, error) {
	if !d.Foldable() {
		return "", errNoHinge
	}
	return d.hinge.fold(ctx)
}

// SetFold implements driver.Folder; the hinge says when it is done. The
// other screen has another size, so the device reads its geometry again.
func (d *WDADevice) SetFold(ctx context.Context, value string) error {
	if !d.Foldable() {
		return errNoHinge
	}
	if err := d.hinge.setFold(ctx, value, nil); err != nil {
		return err
	}
	d.readGeometry(ctx)
	return nil
}

// readGeometry reads the screen's size again, as openWDA does: the
// screenshot's size when there is one, else points times scale.
func (d *WDADevice) readGeometry(ctx context.Context) {
	scr, err := d.c.screenInfo(ctx)
	if err != nil {
		return
	}
	w := int(math.Round(scr.ScreenSize.Width * scr.Scale))
	h := int(math.Round(scr.ScreenSize.Height * scr.Scale))
	if b, err := d.c.screenshot(ctx); err == nil {
		if cfg, err := png.DecodeConfig(bytes.NewReader(b)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
			w, h = cfg.Width, cfg.Height
		}
	}
	if w <= 0 || h <= 0 {
		return
	}
	d.geomMu.Lock()
	d.width, d.height = w, h
	d.geomMu.Unlock()
}
