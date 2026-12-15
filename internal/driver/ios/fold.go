package ios

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	goios "github.com/danielpaulus/go-ios/ios"

	"github.com/DIYgod/pinky/internal/driver"
)

// Folding a foldable iPhone from the computer (driver.Folder): the iPhone
// Duo on iOS 27, through CoreDevice, as Xcode 27.2's DeviceHub does with
// the hinge slider of its device window (docs/notes/ios.md, "Foldables").
//
// DeviceHub sends the hinge's angle as a vendor-defined HID report: an
// IndigoVendorDefinedEvent on the Indigo HID service, usage page 0xFF61
// and usage 0x5B (the report's version 0), its data the IOKit binary
// serialization (osserialize.go) of {provider: the Virtualization
// framework's virtual machines, source: "hinge-slider-control", type:
// "range", value: the angle in degrees, 0 to 180}. The phone takes it as
// a simulated reading of its hinge sensor (CoreMotion logs isSimulated):
// SpringBoard moves to the outer screen when it says closed and to the
// inner one when it says open, and apps lay out for the half-open posture
// in between, as when the person folds the phone. The hinge then reads
// the simulated angle (streamhingeangle). Measured on an iPhone Duo, iOS
// 27.2, 2026-12-15:
//
//   - One report on a connection of its own changes nothing; a run of
//     them on one connection, a few degrees apart as the slider sends
//     them while it is dragged, does. Pinky sends hingeSteps of them,
//     hingeGap apart.
//   - The simulated angle stays when the connection closes, and when
//     the hinge sensor reports the same posture again; the person folding
//     or unfolding the phone wins over it.
//   - The integers are XPC uint64 (an int64 is refused), and the keys are
//     usagePage, usage, version and data (the phone's dtuhidd says which
//     one is missing in its log).
//
// streamhingeangle on the device info service reads the hinge: elements
// with "angle", "mechanicalAngle", "minAngle" and "maxAngle", each a
// Foundation Measurement ({"value": degrees, "unit": {"symbol": "°",
// ...}}). querymotioncapabilities says whether the phone has a hinge at
// all ({"hingeAngle": true, "spatialOrientation": true,
// "deviceMotionState": true} on the Duo).

const (
	featureHIDVendorDefined  = "com.apple.coredevice.feature.remote.hid.vendordefined"
	featureMonitorMotion     = "com.apple.coredevice.feature.monitormotion"
	actionMotionCapabilities = "com.apple.coredevice.action.querymotioncapabilities"
	actionStreamHingeAngle   = "com.apple.coredevice.action.streamhingeangle"
	hingeUsagePage           = 0xFF61
	hingeUsage               = 0x5B
	hingeProvider            = "com.apple.Virtualization.VirtualMachines"
	hingeSource              = "hinge-slider-control"
	hingeSteps               = 8
	hingeGap                 = 80 * time.Millisecond
	hingeSettle              = 3 * time.Second
	hingeTries               = 2
	// hingeAsk bounds asking whether the phone has a hinge, and hingeRead
	// one read of the hinge.
	hingeAsk  = 3 * time.Second
	hingeRead = 3 * time.Second
)

// hingeClosedBelow and hingeOpenAbove part the hinge's angles into the
// postures (foldOf).
const (
	hingeClosedBelow = 30.0
	hingeOpenAbove   = 150.0
)

// foldAngles are the angles Pinky sends for each posture: flat closed,
// a right angle, flat open.
var foldAngles = map[string]float64{driver.FoldClosed: 0, driver.FoldHalf: 90, driver.FoldOpen: 180}

// foldOf names the posture of a hinge angle.
func foldOf(angle float64) string {
	switch {
	case angle < hingeClosedBelow:
		return driver.FoldClosed
	case angle > hingeOpenAbove:
		return driver.FoldOpen
	}
	return driver.FoldHalf
}

// hingeRamp returns the angles a fold from one angle to another sends,
// the last the target: hingeSteps of them, as evenly apart as a slider
// dragged at an even pace.
func hingeRamp(from, to float64) []float64 {
	out := make([]float64, hingeSteps)
	for i := range out {
		out[i] = from + (to-from)*float64(i+1)/hingeSteps
	}
	out[len(out)-1] = to
	return out
}

// unknownFrom is where a fold to angle to starts when the hinge could not
// be read: the far side, so that the run moves whatever the target.
func unknownFrom(to float64) float64 {
	if to > 90 {
		return 0
	}
	return 180
}

// hingeReport is the IndigoVendorDefinedEvent that says the hinge is at
// angle degrees.
func hingeReport(angle float64) (map[string]any, error) {
	data, err := osSerializeDict([]osPair{
		{"value", math.Max(0, math.Min(180, angle))},
		{"provider", hingeProvider},
		{"source", hingeSource},
		{"type", "range"},
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"messageType":       "IndigoVendorDefinedEvent",
		"featureIdentifier": featureHIDVendorDefined,
		"payload": map[string]any{
			"usagePage": uint64(hingeUsagePage),
			"usage":     uint64(hingeUsage),
			"version":   uint64(0),
			"data":      data,
		},
	}, nil
}

// angleMeasurement is a Foundation Measurement of degrees, as CoreDevice's
// motion actions take one.
func angleMeasurement(deg float64) map[string]any {
	return map[string]any{
		"value": deg,
		"unit": map[string]any{
			"symbol":    "°",
			"converter": map[string]any{"coefficient": 1.0, "constant": 0.0},
		},
	}
}

// swiftDuration encodes a Swift Duration the way Codable does: its
// attoseconds as two Int64s, the high and the low half.
func swiftDuration(d time.Duration) []any {
	return []any{int64(0), uint64(d.Nanoseconds()) * 1_000_000_000}
}

// measurementValue reads a Measurement's value.
func measurementValue(v any) (float64, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return 0, false
	}
	switch m["value"].(type) {
	case float64, float32, int64, uint64, int, int32, uint32:
		return toFloat(m["value"]), true
	}
	return 0, false
}

// hinge folds and reads a foldable phone's hinge over the tunnel entry
// returns.
type hinge struct {
	entry func() (goios.DeviceEntry, error)
	log   func(msg string, args ...any)

	mu sync.Mutex // one fold at a time
}

// tunnel returns the entry to reach the phone by.
func (h *hinge) tunnel() (goios.DeviceEntry, error) {
	if h.entry == nil {
		return goios.DeviceEntry{}, errors.New("no tunnel to the phone's hinge")
	}
	return h.entry()
}

// ask asks the phone whether it has a hinge, within hingeAsk. known is
// false when it did not answer either way (the connection failed, or the
// wait ran out), and the question may be asked again later.
func (h *hinge) ask(ctx context.Context, svc *cdService) (has, known bool) {
	ctx, cancel := context.WithTimeout(ctx, hingeAsk)
	defer cancel()
	out, err := svc.invokeRepeatable(ctx, featureMonitorMotion, actionMotionCapabilities, nil)
	var ce *CoreDeviceError
	switch {
	case err == nil:
		has, _ = out["hingeAngle"].(bool)
		return has, true
	case errors.As(err, &ce):
		return false, true // the phone refused the question: no hinge
	}
	return false, false
}

// angle reads the hinge: the first element of streamhingeangle, the
// angle the phone goes by, simulated or not.
func (h *hinge) angle(ctx context.Context) (float64, error) {
	e, err := h.tunnel()
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, hingeRead)
	defer cancel()
	var angle float64
	found := false
	err = streamCoreDevice(ctx, e, deviceInfoService, featureMonitorMotion, actionStreamHingeAngle, map[string]any{
		"updateInterval":  swiftDuration(100 * time.Millisecond),
		"changeThreshold": angleMeasurement(1),
	}, func(el map[string]any) bool {
		if valid, ok := el["isAngleValid"].(bool); ok && !valid {
			return true
		}
		angle, found = measurementValue(el["angle"])
		return !found
	})
	if err != nil {
		return 0, fmt.Errorf("read the hinge: %w", err)
	}
	if !found {
		return 0, errors.New("read the hinge: the phone gave no angle")
	}
	return angle, nil
}

// fold reads the posture.
func (h *hinge) fold(ctx context.Context) (string, error) {
	a, err := h.angle(ctx)
	if err != nil {
		return "", err
	}
	return foldOf(a), nil
}

// setFold moves the hinge to value's angle from where it is, then waits
// until the hinge reads that posture and shown, when not nil, reports the
// screen of that posture in front.
func (h *hinge) setFold(ctx context.Context, value string, shown func(context.Context, string) bool) error {
	to, ok := foldAngles[value]
	if !ok {
		return fmt.Errorf("a phone folds closed, half or open, not %q: %w", value, driver.ErrUnsupported)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var a float64
	var err error
	for try := 0; try < hingeTries; try++ {
		from, rerr := h.angle(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if rerr != nil {
			from = unknownFrom(to)
		}
		if err := h.send(ctx, hingeRamp(from, to)); err != nil {
			return err
		}
		deadline := time.Now().Add(hingeSettle)
		for {
			rctx, cancel := context.WithDeadline(ctx, deadline)
			a, err = h.angle(rctx)
			ok := err == nil && foldOf(a) == value && (shown == nil || shown(rctx, value))
			cancel()
			if ok {
				return nil
			}
			if !time.Now().Before(deadline) || ctx.Err() != nil {
				break
			}
			select {
			case <-time.After(200 * time.Millisecond):
			case <-ctx.Done():
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Now and then the phone takes none of a run of reports (once in
		// about twenty folds on an iPhone Duo); the same run again does.
		if h.log != nil {
			h.log("iphone: the hinge did not move; sending it again", "want", value, "angle", a, "err", errString(err))
		}
	}
	if err != nil {
		return fmt.Errorf("the phone did not say it is %s: %w", foldWords(value), err)
	}
	return fmt.Errorf("the phone stayed %s", foldWords(foldOf(a)))
}

// send sends the reports for these angles on one connection to the
// Indigo HID service, hingeGap apart.
func (h *hinge) send(ctx context.Context, angles []float64) error {
	e, err := h.tunnel()
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	l, err := dialXPC(e, indigoHIDService)
	if err != nil {
		return fmt.Errorf("fold the phone: %w", err)
	}
	defer l.Close()
	for i, a := range angles {
		if i > 0 {
			select {
			case <-time.After(hingeGap):
			case <-ctx.Done():
				return ctx.Err()
			}
		} else if ctx.Err() != nil {
			return ctx.Err()
		}
		r, err := hingeReport(a)
		if err != nil {
			return err
		}
		if err := l.send(r, false); err != nil {
			return fmt.Errorf("fold the phone: %w", err)
		}
	}
	if h.log != nil {
		h.log("iphone: sent the hinge", "angles", fmt.Sprint(angles))
	}
	// The connection stays a moment for the last report to arrive
	// before it closes.
	select {
	case <-time.After(hingeGap):
	case <-ctx.Done():
	}
	return nil
}

// foldWords says a posture in a sentence.
func foldWords(v string) string {
	switch v {
	case driver.FoldClosed:
		return "closed"
	case driver.FoldHalf:
		return "half open"
	case driver.FoldOpen:
		return "open"
	}
	return v
}
