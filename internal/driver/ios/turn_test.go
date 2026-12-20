package ios

import (
	"errors"
	"testing"

	"github.com/DIYgod/pinky/internal/driver"
)

// An OrientationInfo from an iPhone Duo, iOS 27.2: lying flat, the last
// upright orientation tells which way the screen shows.
func TestCDOrientationOf(t *testing.T) {
	for _, tc := range []struct {
		now, nonFlat, want string
	}{
		{"portrait", "portrait", driver.RotationPortrait},
		{"landscapeLeft", "landscapeLeft", driver.RotationLandscape},
		{"landscapeRight", "landscapeRight", driver.RotationReverseLandscape},
		{"portraitUpsideDown", "portraitUpsideDown", driver.RotationUpsideDown},
		{"faceUp", "landscapeLeft", driver.RotationLandscape},
		{"unknown", "landscapeLeft", driver.RotationLandscape},
	} {
		got, err := cdOrientationOf(map[string]any{
			"currentDeviceOrientation": tc.now, "currentDeviceNonFlatOrientation": tc.nonFlat, "currentDeviceOrientationLocked": false,
		})
		if err != nil || got != tc.want {
			t.Errorf("%s/%s: %q, %v", tc.now, tc.nonFlat, got, err)
		}
	}
	if _, err := cdOrientationOf(map[string]any{"currentDeviceOrientation": "faceDown"}); err == nil {
		t.Error("an orientation of no side reads")
	}
}

func TestCDSetOrientation(t *testing.T) {
	for _, r := range []string{driver.RotationPortrait, driver.RotationLandscape, driver.RotationReverseLandscape, driver.RotationUpsideDown} {
		o, ok := cdSetOrientation(r)
		if !ok || cdOrientations[o] != r {
			t.Errorf("%s sets %q", r, o)
		}
	}
	if _, ok := cdSetOrientation(driver.RotationAuto); ok {
		t.Error("auto sets an orientation")
	}
}

// A device that never answered has no switch, and says so without asking.
func TestTurnWithoutAnswer(t *testing.T) {
	d := &Device{}
	d.cdTurnKnown.Store(true)
	if d.HasSwitch(driver.SwitchRotation) || d.HasSwitch(driver.SwitchAppearance) {
		t.Fatal("a phone that refused turns")
	}
	if err := d.SetSwitch(t.Context(), driver.SwitchRotation, driver.RotationLandscape); !errors.Is(err, driver.ErrUnsupported) {
		t.Fatalf("SetSwitch: %v", err)
	}
	d.cdTurnable.Store(true)
	if !d.HasSwitch(driver.SwitchRotation) || d.HasSwitch(driver.SwitchLocation) {
		t.Fatal("a phone that turns has the wrong switches")
	}
	if err := d.SetSwitch(t.Context(), driver.SwitchRotation, driver.RotationAuto); !errors.Is(err, errNoAutoRotation) {
		t.Fatalf("auto: %v", err)
	}
}
