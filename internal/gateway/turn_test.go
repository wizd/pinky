package gateway

import (
	"context"
	"strings"
	"testing"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/policy"
)

// coreTurning is a phone over CoreDevice that turns its screen itself, as
// an iPhone on iOS 27 does through CoreDevice's device control service; it
// has its other switches only through the helper.
type coreTurning struct{ coreOnly }

func (c coreTurning) HasSwitch(name string) bool { return name == driver.SwitchRotation }

func (c coreTurning) Switch(ctx context.Context, name string) (string, error) {
	return c.Device.(driver.Switcher).Switch(ctx, name)
}

func (c coreTurning) SetSwitch(ctx context.Context, name, value string) error {
	return c.Device.(driver.Switcher).SetSwitch(ctx, name, value)
}

// turningPhone is helperPhone whose CoreDevice turns the screen.
func turningPhone(t *testing.T) *Gateway {
	t.Helper()
	shortSwitchBack(t)
	p, dev := newTwoWayPhone()
	dev.SetVirtual(true) // no Phone settings approval
	p.bareCore, p.coreTurns = true, true
	g := twoWayGateway(t, p)
	if err := g.Policy().SetPreset(policy.PresetPayments); err != nil {
		t.Fatal(err)
	}
	return g
}

// A phone that turns over CoreDevice turns there: no move to the helper,
// and the turn is put back when the task ends. Another switch still moves
// the task.
func TestDeviceTurnsOverCoreDevice(t *testing.T) {
	ctx := context.Background()
	g := turningPhone(t)
	s, _ := connect(t, g, "Test the landscape layout")
	res := s.Device(ctx, DeviceRequest{})
	mustStatus(t, res, StatusSettled)
	views := map[string]SwitchView{}
	for _, v := range res.Switches {
		views[v.Name] = v
	}
	if views[driver.SwitchRotation].Value != driver.RotationPortrait || views[driver.SwitchAppearance].Unsupported == "" {
		t.Fatalf("read: %+v", res.Switches)
	}
	res = s.Device(ctx, DeviceRequest{Rotation: driver.RotationLandscape})
	mustStatus(t, res, StatusSettled)
	if strings.Contains(res.Message, "moved this task") || backendOf(g) != wayCoreDevice {
		t.Fatalf("turn moved the task: %q, %q", res.Message, backendOf(g))
	}
	if len(res.Switches) != 1 || res.Switches[0].Value != driver.RotationLandscape || !res.Switches[0].Changed {
		t.Fatalf("switches %+v", res.Switches)
	}
	release(t, g, s)
	s2, _ := connect(t, g, "Look")
	res = s2.Device(ctx, DeviceRequest{})
	for _, v := range res.Switches {
		if v.Name == driver.SwitchRotation && v.Value != driver.RotationPortrait {
			t.Fatalf("not put back: %+v", v)
		}
	}
	res = s2.Device(ctx, DeviceRequest{Appearance: driver.AppearanceDark})
	mustStatus(t, res, StatusSettled)
	if !strings.Contains(res.Message, "for switching the appearance") || backendOf(g) != wayHelper {
		t.Fatalf("appearance: %q, %q", res.Message, backendOf(g))
	}
}

// The person's Rotate turns a phone that turns over CoreDevice there.
func TestPersonRotatesOverCoreDevice(t *testing.T) {
	ctx := context.Background()
	g := turningPhone(t)
	waitUntil(t, "Rotate offered", func() bool { return rotateFeature(g) })
	if err := g.SetDeviceSwitch(ctx, "iphone", driver.SwitchRotation, driver.RotationLandscape); err != nil {
		t.Fatal(err)
	}
	if v, err := g.DeviceSwitch(ctx, "iphone", driver.SwitchRotation); err != nil || v != driver.RotationLandscape {
		t.Fatalf("read: %q, %v", v, err)
	}
	if b := backendOf(g); b != wayCoreDevice {
		t.Fatalf("the person's Rotate moved the phone to %q", b)
	}
}
