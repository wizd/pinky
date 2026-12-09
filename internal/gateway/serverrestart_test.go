package gateway

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/demo"
	"github.com/DIYgod/pinky/internal/driver"
)

// cutOffProvider lists its Android phone as one on the network that the
// computer's adb server cannot reach (driver.SetupServerNoNetwork) while
// cut is set, as the Android provider does; RestartServer brings it back,
// unless it fails with fail.
type cutOffProvider struct {
	*demo.Provider
	cut      atomic.Bool
	restarts atomic.Int32
	fail     error
}

const cutOffDetail = "The adb server cannot reach the phone on the network, though Pinky can: another program started it. Restart it from the phone's page in Pinky"

func (p *cutOffProvider) List(ctx context.Context) ([]driver.Info, error) {
	if p.cut.Load() {
		return []driver.Info{{ID: "pixel", Platform: driver.Android, Name: "Pixel 9", Connection: "wifi", Backend: "scrcpy",
			State: driver.StateOffline, Setup: driver.SetupServerNoNetwork, Detail: cutOffDetail}}, nil
	}
	return p.Provider.List(ctx)
}

func (p *cutOffProvider) RestartServer(context.Context) error {
	p.restarts.Add(1)
	if p.fail != nil {
		return p.fail
	}
	p.cut.Store(false)
	return nil
}

var _ driver.ServerRestarter = (*cutOffProvider)(nil)

// TestRestartServer: a phone the adb server cannot reach reads as such in
// its status line, and restarting the server, as the person asks, brings
// it back at once (discovery runs only once an hour here); a restart that
// fails says why and leaves the phone as it was, and a provider without
// a server to restart says so.
func TestRestartServer(t *testing.T) {
	p := &cutOffProvider{Provider: demo.NewProvider(driver.Android, demo.NewDevice("pixel", "Pixel 9", driver.Android))}
	p.cut.Store(true)
	g, _ := newTestGateway(t, func(o *Options) { o.Providers = []driver.Provider{p}; o.DiscoverEvery = time.Hour })
	v, ok := viewOf(g, "pixel")
	if !ok || v.Status != DeviceOffline || v.StatusLine != "adb server can't reach the network" || v.Info.Detail != cutOffDetail {
		t.Fatalf("the phone the adb server cannot reach = %+v", v)
	}
	if err := g.RestartServer(context.Background(), "nobody"); !errors.Is(err, ErrUnknownDevice) {
		t.Fatalf("restart for an unknown phone: %v", err)
	}

	p.fail = errors.New("adb kill-server: exit status 1")
	if err := g.RestartServer(context.Background(), "pixel"); err == nil || err.Error() != "adb kill-server: exit status 1" {
		t.Fatalf("a restart that fails: %v", err)
	}
	if v, _ := viewOf(g, "pixel"); v.StatusLine != "adb server can't reach the network" {
		t.Fatalf("after a restart that failed: %+v", v)
	}

	p.fail = nil
	if err := g.RestartServer(context.Background(), "pixel"); err != nil {
		t.Fatal(err)
	}
	if n := p.restarts.Load(); n != 2 {
		t.Fatalf("%d restarts, want 2", n)
	}
	waitFor(t, "the phone back", func() bool { v, _ := viewOf(g, "pixel"); return v.Status == DeviceIdle })

	// The demo provider has no server to restart.
	g2, _ := newTestGateway(t)
	if err := g2.RestartServer(context.Background(), "pixel"); !errors.Is(err, driver.ErrUnsupported) {
		t.Fatalf("restart through a provider without a server: %v", err)
	}
}

// iosRestarter is a provider of iPhones with a server of its own to
// restart, which a restart for Android leaves alone.
type iosRestarter struct {
	*demo.Provider
	restarts atomic.Int32
}

func (p *iosRestarter) RestartServer(context.Context) error {
	p.restarts.Add(1)
	return nil
}

// TestRestartServerFor: on Add phone › Android, where there is no phone
// yet, the person's restart goes to the first Android provider that can
// restart its server, past one of another platform that could and one of
// Android that cannot, and brings a phone it could not reach back at once
// (discovery runs only once an hour here). A restart that fails says why
// and leaves the phone as it was; a platform without a server to restart
// says so.
func TestRestartServerFor(t *testing.T) {
	ios := &iosRestarter{Provider: demo.NewProvider(driver.IOS, demo.NewDevice("iphone", "iPhone 16", driver.IOS))}
	plain := demo.NewProvider(driver.Android)
	p := &cutOffProvider{Provider: demo.NewProvider(driver.Android, demo.NewDevice("pixel", "Pixel 9", driver.Android))}
	p.cut.Store(true)
	g, _ := newTestGateway(t, func(o *Options) {
		o.Providers = []driver.Provider{ios, plain, p}
		o.DiscoverEvery = time.Hour
	})
	ctx := context.Background()
	if v, ok := viewOf(g, "pixel"); !ok || v.Info.Setup != driver.SetupServerNoNetwork {
		t.Fatalf("the phone the adb server cannot reach = %+v", v)
	}

	p.fail = errors.New("adb kill-server: exit status 1")
	if err := g.RestartServerFor(ctx, driver.Android); err == nil || err.Error() != "adb kill-server: exit status 1" {
		t.Fatalf("a restart that fails: %v", err)
	}
	if v, _ := viewOf(g, "pixel"); v.Info.Setup != driver.SetupServerNoNetwork {
		t.Fatalf("after a restart that failed: %+v", v)
	}

	p.fail = nil
	if err := g.RestartServerFor(ctx, driver.Android); err != nil {
		t.Fatal(err)
	}
	if n, m := p.restarts.Load(), ios.restarts.Load(); n != 2 || m != 0 {
		t.Fatalf("%d restarts of Android's server and %d of the iPhones', want 2 and 0", n, m)
	}
	waitFor(t, "the phone back", func() bool { v, _ := viewOf(g, "pixel"); return v.Status == DeviceIdle })

	// The demo provider has no server to restart.
	g2, _ := newTestGateway(t)
	if err := g2.RestartServerFor(ctx, driver.Android); !errors.Is(err, driver.ErrUnsupported) {
		t.Fatalf("restart for a platform without a server: %v", err)
	}
}
