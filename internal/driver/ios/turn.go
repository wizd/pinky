package ios

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
)

// Turning the screen over CoreDevice (driver.SwitchRotation), without the
// helper: the orientation feature of CoreDevice's device control service,
// which Xcode 27.2's `devicectl device orientation get|set|rotate` uses
// (docs/notes/ios.md, "Turning the screen over CoreDevice"). Its input is
// CoreDeviceUtilities' OrientationRequest, a Swift enum: one key, the
// case, its unlabelled value under "_0":
//
//	{"currentOrientation": {}}
//	{"changeOrientation": {"_0": "landscapeLeft"}}
//	{"rotate": {"_0": "right"}}
//
// Each answers an OrientationInfo: {"currentDeviceOrientation",
// "currentDeviceNonFlatOrientation", "currentDeviceOrientationLocked"}, the
// orientations UIDeviceOrientation's names (portrait, portraitUpsideDown,
// landscapeLeft, landscapeRight, faceUp, faceDown, unknown). A change sets
// a simulated orientation of the device, as WebDriverAgent's does: the app
// in front turns with it when it can. Measured on an iPhone Duo, iOS 27.2,
// 2026-12-15.

const (
	deviceControlService = "com.apple.coredevice.devicecontrol"
	featureOrientation   = "com.apple.coredevice.feature.remote.devicecontrol.orientation"
	// turnAsk bounds asking whether the phone turns this way, and a read
	// or change of its orientation.
	turnAsk = 3 * time.Second
)

// cdOrientations maps CoreDevice's device orientations to rotation values,
// as wdaOrientations does WebDriverAgent's: landscapeLeft is the phone's
// top to the left.
var cdOrientations = map[string]string{
	"portrait":           driver.RotationPortrait,
	"landscapeLeft":      driver.RotationLandscape,
	"landscapeRight":     driver.RotationReverseLandscape,
	"portraitUpsideDown": driver.RotationUpsideDown,
}

// cdSetOrientation is the device orientation a rotation value sets.
func cdSetOrientation(value string) (string, bool) {
	for o, r := range cdOrientations {
		if r == value {
			return o, true
		}
	}
	return "", false
}

// cdOrientationOf reads an OrientationInfo. Lying flat (face up or down) the
// device has no orientation of its own, and the last one it had upright
// tells which way the screen shows.
func cdOrientationOf(out map[string]any) (string, error) {
	for _, k := range []string{"currentDeviceOrientation", "currentDeviceNonFlatOrientation"} {
		o, _ := out[k].(string)
		if r, ok := cdOrientations[o]; ok {
			return r, nil
		}
	}
	return "", fmt.Errorf("the phone did not say which way it is turned (%v)", out["currentDeviceOrientation"])
}

// errNoAutoRotation is what an iPhone says of a rotation of auto, through
// CoreDevice and the helper alike.
var errNoAutoRotation = fmt.Errorf("an iPhone turns with how it is held unless its rotation lock is on, which only the person can change in Control Center; Pinky turns it to portrait, landscape, upside_down or reverse_landscape: %w", driver.ErrUnsupported)

// cdOrientation asks the phone which way it is turned, over its own
// connection to the device control service.
func (d *Device) cdOrientation(ctx context.Context, input map[string]any) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, turnAsk)
	defer cancel()
	svc := coreDevice(d.link().entry, deviceControlService)
	defer svc.Close()
	out, err := svc.invokeRepeatable(ctx, featureOrientation, "", input)
	if err != nil {
		return "", err
	}
	return cdOrientationOf(out)
}

// askTurn asks the phone whether it turns over CoreDevice: whether it
// answers a read of its orientation. A refusal is an answer; a question
// that got none (the connection failed, the wait ran out) is asked again
// later (HasSwitch).
func (d *Device) askTurn() {
	d.cdTurnAsked.Store(time.Now().UnixNano())
	_, err := d.cdOrientation(context.Background(), map[string]any{"currentOrientation": map[string]any{}})
	var ce *CoreDeviceError
	switch {
	case err == nil:
		d.cdTurnable.Store(true)
	case errors.As(err, &ce):
	default:
		return
	}
	d.cdTurnKnown.Store(true)
}

// HasSwitch implements driver.SwitchHaver: the phone turns over CoreDevice
// once it answered a read of its orientation; it has its other switches
// only through the helper. A phone that did not answer is asked again in
// the background, at most once a foldAskAgain.
func (d *Device) HasSwitch(name string) bool {
	if name != driver.SwitchRotation {
		return false
	}
	if d.cdTurnable.Load() || d.cdTurnKnown.Load() {
		return d.cdTurnable.Load()
	}
	asked := d.cdTurnAsked.Load()
	if asked != 0 && time.Since(time.Unix(0, asked)) < foldAskAgain {
		return false
	}
	if d.cdTurnAsked.CompareAndSwap(asked, time.Now().UnixNano()) {
		go d.askTurn()
	}
	return false
}

// noSwitchHere is what the phone says of a switch it lacks.
func noSwitchHere(name string) error {
	return fmt.Errorf("an iPhone or iPad on CoreDevice has the %s switch only through Pinky on the iPhone: %w", name, driver.ErrUnsupported)
}

// Switch implements driver.Switcher.
func (d *Device) Switch(ctx context.Context, name string) (string, error) {
	if !d.HasSwitch(name) {
		return "", noSwitchHere(name)
	}
	return d.cdOrientation(ctx, map[string]any{"currentOrientation": map[string]any{}})
}

// SetSwitch implements driver.Switcher. The device turns whatever the app
// in front allows; what counts is its orientation afterwards, as with
// WebDriverAgent on iOS 18.
func (d *Device) SetSwitch(ctx context.Context, name, value string) error {
	if !d.HasSwitch(name) {
		return noSwitchHere(name)
	}
	o, ok := cdSetOrientation(value)
	if !ok {
		if value == driver.RotationAuto {
			return errNoAutoRotation
		}
		return fmt.Errorf("no rotation %q: %w", value, driver.ErrUnsupported)
	}
	got, err := d.cdOrientation(ctx, map[string]any{"changeOrientation": map[string]any{"_0": o}})
	if err != nil {
		return err
	}
	if got != value {
		return fmt.Errorf("the phone stayed %s", rotationWords(got))
	}
	return nil
}
