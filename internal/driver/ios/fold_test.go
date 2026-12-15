package ios

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
)

func TestFoldOf(t *testing.T) {
	for angle, want := range map[float64]string{
		0: driver.FoldClosed, 29: driver.FoldClosed, 30: driver.FoldHalf, 90: driver.FoldHalf, 92.4: driver.FoldHalf,
		150: driver.FoldHalf, 151: driver.FoldOpen, 178.7: driver.FoldOpen, 180: driver.FoldOpen,
	} {
		if got := foldOf(angle); got != want {
			t.Errorf("foldOf(%v) = %s, want %s", angle, got, want)
		}
	}
	for v, a := range foldAngles {
		if foldOf(a) != v {
			t.Errorf("%s sends %v, which reads %s", v, a, foldOf(a))
		}
	}
}

func TestHingeRamp(t *testing.T) {
	r := hingeRamp(180, 0)
	if len(r) != hingeSteps || r[0] != 157.5 || r[len(r)-1] != 0 {
		t.Fatalf("ramp %v", r)
	}
	for i := 1; i < len(r); i++ {
		if r[i] >= r[i-1] {
			t.Fatalf("ramp %v does not go down", r)
		}
	}
	if r := hingeRamp(90, 90); r[len(r)-1] != 90 {
		t.Fatalf("ramp %v", r)
	}
}

// The report's integers go as unsigned: the phone refuses an int64
// ("Expected to decode UInt16 but found a OS_xpc_int64").
func TestHingeReport(t *testing.T) {
	m, err := hingeReport(200)
	if err != nil {
		t.Fatal(err)
	}
	if m["messageType"] != "IndigoVendorDefinedEvent" || m["featureIdentifier"] != featureHIDVendorDefined {
		t.Fatalf("report %v", m)
	}
	p := m["payload"].(map[string]any)
	for k, want := range map[string]uint64{"usagePage": 0xFF61, "usage": 0x5B, "version": 0} {
		if v, ok := p[k].(uint64); !ok || v != want {
			t.Errorf("%s = %#v, want uint64 %d", k, p[k], want)
		}
	}
	want, _ := osSerializeDict([]osPair{{"value", 180.0}, {"provider", hingeProvider}, {"source", hingeSource}, {"type", "range"}})
	if string(p["data"].([]byte)) != string(want) {
		t.Error("an angle past 180 is not sent as 180")
	}
}

// A Swift Duration is its attoseconds, high half then low half.
func TestSwiftDuration(t *testing.T) {
	d := swiftDuration(100 * time.Millisecond)
	if d[0] != int64(0) || d[1] != uint64(100_000_000_000_000_000) {
		t.Fatalf("duration %#v", d)
	}
}

func TestMeasurementValue(t *testing.T) {
	if v, ok := measurementValue(angleMeasurement(92.44)); !ok || v != 92.44 {
		t.Fatalf("value %v %v", v, ok)
	}
	if v, ok := measurementValue(map[string]any{"value": int64(180)}); !ok || v != 180 {
		t.Fatalf("value %v %v", v, ok)
	}
	if _, ok := measurementValue(map[string]any{}); ok {
		t.Fatal("a measurement without a value has one")
	}
}

// duoPush is a displayinfoupdates element from an iPhone Duo, iOS 27.2,
// closed: its outer screen (LCD, the primary) in use, the inner one off;
// two of the six other displays it lists, external ones of no size.
func duoPush(outer bool) map[string]any {
	disp := func(id int64, unique, name string, primary, active bool, w, h int64, rot string) map[string]any {
		bl := "off"
		if active {
			bl = "activeOn"
		}
		return map[string]any{
			"displayId": id, "uniqueId": unique, "name": name, "primary": primary, "active": active,
			"backlightState": bl, "external": false, "type": map[string]any{"integrated": map[string]any{}},
			"bounds": []any{[]any{int64(0), int64(0)}, []any{w, h}}, "pointScale": float64(3),
			"currentOrientation": rot, "nativeOrientation": "rot0",
		}
	}
	ext := func(id int64, name, kind string) map[string]any {
		return map[string]any{
			"displayId": id, "name": name, "primary": false, "active": false, "backlightState": "off", "external": true,
			"type": map[string]any{kind: map[string]any{}}, "bounds": []any{[]any{int64(0), int64(0)}, []any{int64(0), int64(0)}},
			"pointScale": float64(1), "currentOrientation": "rot0", "nativeOrientation": "rot0",
		}
	}
	return map[string]any{
		"backlightState": "activeOn",
		"current":        true,
		"displays": []any{
			disp(1, "987-654-321", "LCD", true, outer, 1398, 2034, "rot0"),
			disp(2, "123-456-789", "LCD-1", false, !outer, 2007, 2853, "rot90"),
			ext(3, "TVOut", "external"),
			ext(4, "Wireless", "wireless"),
		},
	}
}

// A push reads as a getdisplayinfo reply does, and tells the outer screen
// from the inner one.
func TestDisplayPush(t *testing.T) {
	for _, outer := range []bool{true, false} {
		di, err := parseDisplayInfo(duoPush(outer), "")
		if err != nil {
			t.Fatal(err)
		}
		wantID := 2
		if outer {
			wantID = 1
		}
		if di.Screen.DisplayID != wantID || len(di.Displays) != 4 || !several(di.Displays) {
			t.Fatalf("outer %v: screen %+v, %d displays", outer, di.Screen, len(di.Displays))
		}
		cover, ok := coverInFront(di.Displays)
		if !ok || cover != outer {
			t.Fatalf("outer %v: coverInFront %v %v", outer, cover, ok)
		}
	}
	single := duoPush(true)
	single["displays"] = single["displays"].([]any)[:1]
	di, _ := parseDisplayInfo(single, "")
	if _, ok := coverInFront(di.Displays); ok {
		t.Fatal("one display tells outer from inner")
	}
}

func TestStreamElements(t *testing.T) {
	els, err := streamElements(map[string]any{sideChannelStatus: map[string]any{
		"pushing": map[string]any{"elements": []any{duoPush(true), "junk"}},
	}})
	if err != nil || len(els) != 1 {
		t.Fatalf("elements %d, %v", len(els), err)
	}
	if _, err := streamElements(map[string]any{sideChannelStatus: map[string]any{"finishStreaming": map[string]any{}}}); !errors.Is(err, errStreamEnded) {
		t.Fatalf("finish: %v", err)
	}
	_, err = streamElements(map[string]any{sideChannelStatus: map[string]any{"receivedError": map[string]any{"errorDescription": "no hinge"}}})
	if err == nil || err.Error() != "no hinge" {
		t.Fatalf("error: %v", err)
	}
	if _, err := streamElements(map[string]any{"CoreDevice.output": map[string]any{}}); err == nil || !strings.Contains(err.Error(), "unexpected message") {
		t.Fatalf("other: %v", err)
	}
}

func TestFoldWithoutHinge(t *testing.T) {
	d := &Device{}
	if d.Foldable() {
		t.Fatal("a phone that never said it has a hinge folds")
	}
	if err := d.SetFold(t.Context(), driver.FoldClosed); !errors.Is(err, driver.ErrUnsupported) {
		t.Fatalf("SetFold: %v", err)
	}
	if _, err := (&WDADevice{}).Fold(t.Context()); !errors.Is(err, driver.ErrUnsupported) {
		t.Fatalf("a Simulator folds: %v", err)
	}
}

func TestMayFold(t *testing.T) {
	for _, tc := range []struct {
		model, os string
		want      bool
	}{
		{"iPhone19,4", "27.2", true},
		{"iPhone17,1", "27.0.1", true},
		{"iPhone12,1", "18.6", false},
		{"iPad15,7", "27.2", false},
		{"iPhone19,4", "", false},
	} {
		if got := mayFold(tc.model, tc.os); got != tc.want {
			t.Errorf("mayFold(%q, %q) = %v", tc.model, tc.os, got)
		}
	}
}

// A fold from an angle not known still moves the hinge, half open too.
func TestUnknownFrom(t *testing.T) {
	for v, to := range foldAngles {
		r := hingeRamp(unknownFrom(to), to)
		if r[0] == to {
			t.Errorf("%s from an unknown angle sends %v: no move", v, r)
		}
	}
}

// The helper's device takes the answer the phone gave the CoreDevice
// device, and otherwise returns at once: it asks in the background.
func TestWDAFoldableWaitsForNoAnswer(t *testing.T) {
	d := &WDADevice{info: driver.Info{ID: "fold-test-wda", Model: "iPhone19,4", OSVersion: "27.2"}}
	d.entry.Properties.SerialNumber = "fold-test-wda"
	d.closeFoldLink() // the background question dials no tunnel
	start := time.Now()
	if d.Foldable() {
		t.Fatal("folds before any answer")
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("Foldable waited %v", took)
	}
	hinges.Store("fold-test-wda", true)
	t.Cleanup(func() { hinges.Delete("fold-test-wda") })
	if !d.Foldable() {
		t.Fatal("the phone's answer is not taken")
	}
}

func TestFoldEntryAfterClose(t *testing.T) {
	d := &WDADevice{}
	d.entry.Properties.SerialNumber = "fold-test-closed"
	d.closeFoldLink()
	if _, err := d.foldEntry(); err == nil {
		t.Fatal("a closed device dials a tunnel for the hinge")
	}
}

// Just after the phone was opened, Foldable waits for the first answer
// rather than saying no while the question is under way.
func TestFoldableWaitsForFirstAnswer(t *testing.T) {
	d := &Device{info: driver.Info{ID: "fold-test-first", Model: "iPhone19,4", OSVersion: "27.2"}}
	d.foldFirst = make(chan struct{})
	d.foldAsked.Store(time.Now().UnixNano())
	go func() {
		time.Sleep(50 * time.Millisecond)
		d.foldKnown.Store(true)
		d.foldable.Store(true)
		close(d.foldFirst)
	}()
	if !d.Foldable() {
		t.Fatal("Foldable did not wait for the first answer")
	}
}
