package gateway

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/policy"
)

// makeFoldable makes an extraDev a foldable phone, open.
func makeFoldable(x *extraDev) {
	x.mu.Lock()
	x.foldable, x.fold = true, driver.FoldOpen
	x.mu.Unlock()
}

func (x *extraDev) Foldable() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.foldable
}

func (x *extraDev) Fold(context.Context) (string, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.fold, nil
}

func (x *extraDev) SetFold(_ context.Context, v string) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.fold = v
	x.folds = append(x.folds, v)
	return x.foldErr
}

func foldValue(x *extraDev) string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.fold
}

var _ driver.Folder = (*extraDev)(nil)

// A foldable lists its fold with its other switches; a phone that does
// not fold lists no fold.
func TestPhoneDeviceReadsFold(t *testing.T) {
	x := newExtraDev("duo", "iPhone Duo")
	g := newExtraGateway(t, x)
	s, _ := connect(t, g, "Check the switches")
	res := s.Device(context.Background(), DeviceRequest{})
	if _, ok := switchOf(res, driver.SwitchFold); ok {
		t.Fatalf("a phone that does not fold lists a fold: %+v", res.Switches)
	}
	makeFoldable(x)
	res = s.Device(context.Background(), DeviceRequest{})
	mustStatus(t, res, StatusSettled)
	if sw, ok := switchOf(res, driver.SwitchFold); !ok || sw.Value != driver.FoldOpen {
		t.Fatalf("fold %+v in %+v", sw, res.Switches)
	}
}

// Folding asks on a real phone like the other switches, and the end of
// the task puts the fold back.
func TestPhoneDeviceFoldsAndPutsBack(t *testing.T) {
	ctx := context.Background()
	x := newExtraDev("duo", "iPhone Duo")
	makeFoldable(x)
	g := newExtraGateway(t, x)
	if err := g.Policy().SetPreset(policy.PresetPayments); err != nil {
		t.Fatal(err)
	}
	s, _ := connect(t, g, "Test the outer screen")
	done := make(chan *Result, 1)
	go func() { done <- s.Device(ctx, DeviceRequest{Fold: driver.FoldClosed}) }()
	n := waitNeedKind(t, g, NeedApproval)
	if n.Rule != settingsRule || n.Title != "Set the fold to closed?" {
		t.Fatalf("approval %+v", n)
	}
	if err := g.Decide(n.ID, AllowTask, ""); err != nil {
		t.Fatal(err)
	}
	res := <-done
	mustStatus(t, res, StatusSettled)
	if sw, _ := switchOf(res, driver.SwitchFold); sw.Value != driver.FoldClosed || sw.Was != driver.FoldOpen || !sw.Changed {
		t.Fatalf("fold %+v", sw)
	}
	res = s.Device(ctx, DeviceRequest{Fold: driver.FoldHalf})
	mustStatus(t, res, StatusSettled)
	release(t, g, s)
	if v := foldValue(x); v != driver.FoldOpen {
		t.Fatalf("fold %q after the task, want open", v)
	}
	want := []string{"Set the fold to closed", "Set the fold to half open", "Put the fold back to open"}
	if got := deviceSteps(g, s); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("steps\n%q\nwant\n%q", got, want)
	}
}

// The person folding the phone during the task wins: the end of the task
// leaves the fold as they set it.
func TestPhoneDeviceLeavesPersonsFold(t *testing.T) {
	x := newExtraDev("duo", "iPhone Duo")
	makeFoldable(x)
	g := newExtraGateway(t, x)
	s, _ := connect(t, g, "Test the outer screen")
	allowSettings(t, g, s, DeviceRequest{Fold: driver.FoldClosed})
	x.mu.Lock()
	x.fold = driver.FoldHalf // the person opened it halfway
	x.mu.Unlock()
	release(t, g, s)
	if v := foldValue(x); v != driver.FoldHalf {
		t.Fatalf("fold %q, want the person's half", v)
	}
	if got := deviceSteps(g, s); len(got) != 2 || got[1] != "Left the fold as the person set it" {
		t.Fatalf("steps %q", got)
	}
}

func TestPhoneDeviceResetFold(t *testing.T) {
	ctx := context.Background()
	x := newExtraDev("duo", "iPhone Duo")
	makeFoldable(x)
	g := newExtraGateway(t, x)
	s, _ := connect(t, g, "Test the outer screen")
	allowSettings(t, g, s, DeviceRequest{Fold: driver.FoldClosed})
	res := s.Device(ctx, DeviceRequest{Reset: []string{"all"}})
	mustStatus(t, res, StatusSettled)
	if v := foldValue(x); v != driver.FoldOpen {
		t.Fatalf("fold %q after reset, want open", v)
	}
	if res := s.Device(ctx, DeviceRequest{Fold: "flat"}); res.Error != ErrInvalidArgument {
		t.Fatalf("fold flat: %+v", res)
	}
	if res := s.Device(ctx, DeviceRequest{Fold: driver.FoldOpen, Reset: []string{"fold"}}); res.Error != ErrInvalidArgument {
		t.Fatalf("set and reset: %+v", res)
	}
}

// A phone that does not fold says so for a fold, and changes nothing.
func TestPhoneDeviceFoldUnsupported(t *testing.T) {
	x := newExtraDev("pixel", "Pixel 9")
	g := newExtraGateway(t, x)
	s, _ := connect(t, g, "Fold")
	res := s.Device(context.Background(), DeviceRequest{Fold: driver.FoldClosed})
	if res.Error != ErrUnsupported {
		t.Fatalf("fold on a phone that does not fold: %+v", res)
	}
	release(t, g, s)
	for _, st := range deviceSteps(g, s) {
		if strings.Contains(st, "back") {
			t.Fatalf("a fold that never happened was put back: %q", deviceSteps(g, s))
		}
	}
}

// A fold that failed after the hinge moved (the phone did not confirm in
// time) is put back all the same.
func TestPhoneDeviceFoldFailedButMoved(t *testing.T) {
	x := newExtraDev("duo", "iPhone Duo")
	makeFoldable(x)
	x.foldErr = errors.New("the phone did not say it is closed")
	g := newExtraGateway(t, x)
	s, _ := connect(t, g, "Test the outer screen")
	go func() {
		if n := waitNeedKind(t, g, NeedApproval); n.ID != "" {
			g.Decide(n.ID, AllowTask, "")
		}
	}()
	if res := s.Device(context.Background(), DeviceRequest{Fold: driver.FoldClosed}); res.Error == "" {
		t.Fatalf("result %+v", res)
	}
	x.mu.Lock()
	x.foldErr = nil
	x.mu.Unlock()
	release(t, g, s)
	if v := foldValue(x); v != driver.FoldOpen {
		t.Fatalf("fold %q after the task, want open", v)
	}
}

// allowSettings makes one change on a real phone, allowing it for the
// task when Pinky asks.
func allowSettings(t *testing.T, g *Gateway, s *Session, req DeviceRequest) {
	t.Helper()
	done := make(chan *Result, 1)
	go func() { done <- s.Device(context.Background(), req) }()
	select {
	case res := <-done:
		mustStatus(t, res, StatusSettled)
		return
	default:
	}
	var once sync.Once
	for {
		select {
		case res := <-done:
			mustStatus(t, res, StatusSettled)
			return
		case <-time.After(2 * time.Millisecond):
		}
		for _, n := range g.Needs() {
			if n.Kind == NeedApproval {
				once.Do(func() {
					if err := g.Decide(n.ID, AllowTask, ""); err != nil {
						t.Error(err)
					}
				})
			}
		}
	}
}

// coreFolder is an iPhone over CoreDevice: it folds, and has no other
// switch.
type coreFolder struct {
	driver.Device
	fold string
}

func (c *coreFolder) Foldable() bool                       { return true }
func (c *coreFolder) Fold(context.Context) (string, error) { return c.fold, nil }
func (c *coreFolder) SetFold(_ context.Context, v string) error {
	c.fold = v
	return nil
}

func TestSwitcherOfFoldable(t *testing.T) {
	ctx := context.Background()
	c := &coreFolder{fold: driver.FoldOpen}
	sw := switcherOf(c)
	if sw == nil {
		t.Fatal("a foldable without other switches has none")
	}
	if got := switchNames(sw); got[len(got)-1] != driver.SwitchFold {
		t.Fatalf("names %q", got)
	}
	if err := sw.SetSwitch(ctx, driver.SwitchFold, driver.FoldClosed); err != nil || c.fold != driver.FoldClosed {
		t.Fatalf("set fold: %v, %q", err, c.fold)
	}
	_, err := sw.Switch(ctx, driver.SwitchRotation)
	if !errors.Is(err, driver.ErrUnsupported) || !strings.Contains(err.Error(), "Pinky on the iPhone") {
		t.Fatalf("rotation of a CoreDevice foldable: %v", err)
	}
	if switcherOf(&coreFolder{Device: nil}) == nil {
		t.Fatal("no switcher")
	}
	if needsHelper(c, []switchSet{{name: driver.SwitchFold}}) {
		t.Fatal("folding alone needs the helper")
	}
	if !needsHelper(c, []switchSet{{name: driver.SwitchFold}, {name: driver.SwitchRotation}}) {
		t.Fatal("turning the screen does not need the helper")
	}
}

// coreTurner is an iPhone over CoreDevice that turns its screen itself
// (a driver.SwitchHaver) and may fold.
type coreTurner struct {
	coreFolder
	turns    bool
	foldable bool
	rotation string
}

func (c *coreTurner) Foldable() bool { return c.foldable }
func (c *coreTurner) HasSwitch(name string) bool {
	return c.turns && name == driver.SwitchRotation
}
func (c *coreTurner) Switch(_ context.Context, name string) (string, error) {
	return c.rotation, nil
}
func (c *coreTurner) SetSwitch(_ context.Context, name, v string) error {
	c.rotation = v
	return nil
}

func TestSwitcherOfSomeSwitches(t *testing.T) {
	ctx := context.Background()
	c := &coreTurner{rotation: driver.RotationPortrait}
	if switcherOf(c) != nil || hasSwitch(c, driver.SwitchRotation) || featuresOf(c).Rotate {
		t.Fatal("a phone that does not turn yet has a switch")
	}
	if !needsHelper(c, []switchSet{{name: driver.SwitchRotation}}) {
		t.Fatal("turning a phone that does not turn itself needs no helper")
	}
	c.turns = true
	sw := switcherOf(c)
	if sw == nil || !hasSwitch(c, driver.SwitchRotation) || !featuresOf(c).Rotate {
		t.Fatal("a phone that turns has no rotation")
	}
	if needsHelper(c, []switchSet{{name: driver.SwitchRotation}}) {
		t.Fatal("turning the screen needs the helper")
	}
	if !needsHelper(c, []switchSet{{name: driver.SwitchRotation}, {name: driver.SwitchAppearance}}) {
		t.Fatal("the appearance needs no helper")
	}
	if err := sw.SetSwitch(ctx, driver.SwitchRotation, driver.RotationLandscape); err != nil || c.rotation != driver.RotationLandscape {
		t.Fatalf("set rotation: %v, %q", err, c.rotation)
	}
	if _, err := sw.Switch(ctx, driver.SwitchAppearance); !errors.Is(err, driver.ErrUnsupported) || !strings.Contains(err.Error(), "Pinky on the iPhone") {
		t.Fatalf("appearance: %v", err)
	}
	if got := switchNames(sw); len(got) != len(driver.Switches) {
		t.Fatalf("a phone that does not fold lists %q", got)
	}
	c.foldable = true
	if got := switchNames(switcherOf(c)); got[len(got)-1] != driver.SwitchFold {
		t.Fatalf("names %q", got)
	}
}
