package gateway

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/demo"
	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/screen"
)

// installDev is a demo phone with a companion app to update: its install
// runs until the test lets it finish, and it notes what reached it, in
// order.
type installDev struct {
	*demo.Device
	started chan struct{} // closed as the install starts
	finish  chan struct{} // the install ends once it is closed
	mu      sync.Mutex
	got     []string
}

func (d *installDev) note(s string) {
	d.mu.Lock()
	d.got = append(d.got, s)
	d.mu.Unlock()
}

func (d *installDev) CompanionState(context.Context) (driver.CompanionState, error) {
	return driver.CompanionOutdated, nil
}

func (d *installDev) InstallCompanion(ctx context.Context) error {
	d.note("install")
	close(d.started)
	select {
	case <-d.finish:
	case <-ctx.Done():
		return ctx.Err()
	}
	d.note("installed")
	return nil
}

func (d *installDev) Tap(ctx context.Context, p screen.Point, opt driver.TapOptions) error {
	d.note("tap")
	return d.Device.Tap(ctx, p, opt)
}

var _ driver.CompanionInstaller = (*installDev)(nil)

// The person's Update on the phone's card runs while an agent holds the
// phone, unlike an automatic update, and holds the phone's action lock as
// that does: the agent's tap waits for the install rather than reach the
// app as it is replaced (GitHub issue #279).
func TestInstallCompanionHoldsActions(t *testing.T) {
	ctx := context.Background()
	base := demo.NewDevice("pixel", "Pixel 9", driver.Android)
	dev := &installDev{Device: base, started: make(chan struct{}), finish: make(chan struct{})}
	g := newDevGateway(t, base, dev)
	s, first := connect(t, g, "Order lunch")
	r := ref(t, first, "Dinely")

	installed := make(chan error, 1)
	go func() { installed <- g.InstallCompanion(ctx, "pixel") }()
	<-dev.started
	tapped := make(chan *Result, 1)
	go func() { tapped <- tap(s, r) }()
	select {
	case res := <-tapped:
		t.Fatalf("the tap ran during the install: %q %q %q", res.Status, res.Error, res.Message)
	case <-time.After(200 * time.Millisecond):
	}
	close(dev.finish)
	if err := <-installed; err != nil {
		t.Fatal(err)
	}
	mustStatus(t, <-tapped, StatusSettled)
	dev.mu.Lock()
	got := slices.Clone(dev.got)
	dev.mu.Unlock()
	if want := []string{"install", "installed", "tap"}; !slices.Equal(got, want) {
		t.Fatalf("what reached the phone: %q, want %q", got, want)
	}
}

// replaceDev is installDev whose app is signed with another key: Install
// leaves it, and the reinstall the person confirms replaces it, or, with
// removeOnly, removes it and fails to install the new one.
type replaceDev struct {
	*installDev
	removeOnly bool
}

func (d *replaceDev) InstallCompanion(context.Context) error {
	d.note("install")
	return driver.ErrNeedsReplace
}

func (d *replaceDev) ReplaceCompanion(ctx context.Context) (driver.CompanionReplace, error) {
	d.note("replace")
	close(d.started)
	select {
	case <-d.finish:
	case <-ctx.Done():
		return driver.CompanionReplace{From: "build 384", To: "build 384"}, ctx.Err()
	}
	if d.removeOnly {
		d.note("removed")
		return driver.CompanionReplace{From: "build 384", Removed: true}, errors.New("android: install: Failure [INSTALL_FAILED_INSUFFICIENT_STORAGE]")
	}
	d.note("replaced")
	return driver.CompanionReplace{From: "build 384", To: "build 480", Replaced: true, OldPublicKey: true}, nil
}

var _ driver.CompanionReplacer = (*replaceDev)(nil)

// The person's Reinstall holds the phone's action lock as Update does, says
// what it did, also when the app is gone and the new one did not install,
// and tells the client that the phone changed.
func TestReplaceCompanionHoldsActions(t *testing.T) {
	for _, removeOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("removeOnly=%v", removeOnly), func(t *testing.T) {
			ctx := context.Background()
			base := demo.NewDevice("pixel", "Pixel 9", driver.Android)
			dev := &replaceDev{installDev: &installDev{Device: base, started: make(chan struct{}), finish: make(chan struct{})}, removeOnly: removeOnly}
			g := newDevGateway(t, base, dev)
			sctx, cancel := context.WithCancel(ctx)
			defer cancel()
			events := g.Subscribe(sctx)
			s, first := connect(t, g, "Order lunch")
			r := ref(t, first, "Dinely")
			if err := g.InstallCompanion(ctx, "pixel"); !errors.Is(err, driver.ErrNeedsReplace) {
				t.Fatalf("InstallCompanion = %v, want ErrNeedsReplace", err)
			}
			for len(events) > 0 {
				<-events
			}

			type result struct {
				res driver.CompanionReplace
				err error
			}
			replaced := make(chan result, 1)
			go func() {
				res, err := g.ReplaceCompanion(ctx, "pixel")
				replaced <- result{res, err}
			}()
			<-dev.started
			tapped := make(chan *Result, 1)
			go func() { tapped <- tap(s, r) }()
			select {
			case res := <-tapped:
				t.Fatalf("the tap ran during the reinstall: %q %q %q", res.Status, res.Error, res.Message)
			case <-time.After(200 * time.Millisecond):
			}
			close(dev.finish)
			got := <-replaced
			switch {
			case removeOnly && (got.err == nil || !got.res.Removed || got.res.Replaced):
				t.Errorf("ReplaceCompanion = %+v, %v; want removed with the failed install", got.res, got.err)
			case !removeOnly && (got.err != nil || !got.res.Replaced || !got.res.OldPublicKey || got.res.To != "build 480"):
				t.Errorf("ReplaceCompanion = %+v, %v", got.res, got.err)
			}
			mustStatus(t, <-tapped, StatusSettled)
			heard := false
			for deadline := time.After(2 * time.Second); !heard; {
				select {
				case e := <-events:
					heard = e.Kind == EventDevices && e.DeviceID == "pixel"
				case <-deadline:
					t.Fatal("no event for the reinstall")
				}
			}
			dev.mu.Lock()
			did := slices.Clone(dev.got)
			dev.mu.Unlock()
			last := "replaced"
			if removeOnly {
				last = "removed"
			}
			if want := []string{"install", "replace", last, "tap"}; !slices.Equal(did, want) {
				t.Fatalf("what reached the phone: %q, want %q", did, want)
			}
		})
	}

	// A phone without a reinstall says so.
	base := demo.NewDevice("pixel", "Pixel 9", driver.Android)
	g := newDevGateway(t, base, &installDev{Device: base, started: make(chan struct{}), finish: make(chan struct{})})
	if _, err := g.ReplaceCompanion(context.Background(), "pixel"); !errors.Is(err, driver.ErrUnsupported) {
		t.Errorf("ReplaceCompanion without a replacer = %v, want ErrUnsupported", err)
	}
}
