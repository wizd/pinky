package companion

import (
	"context"
	"errors"
	"testing"

	"github.com/DIYgod/pinky/internal/driver"
)

func TestOverlayDisplay(t *testing.T) {
	p, c := readyClient(t)
	ctx := context.Background()
	open := 0
	p.overlay = func(req map[string]any) (any, *Error) {
		switch req["op"] {
		case "open":
			open = 9
		case "close":
			open = 0
		}
		r := map[string]any{"available": true}
		if open != 0 {
			r["display"], r["trusted"], r["private"] = open, true, false
		}
		return r, nil
	}
	d, err := c.OpenOverlayDisplay(ctx, 720, 1616, 320)
	if err != nil {
		t.Fatal(err)
	}
	if *d != (OverlayDisplay{Available: true, ID: 9, Trusted: true}) {
		t.Errorf("opened %+v", *d)
	}
	req := p.lastRequest("overlay_display")
	if req["op"] != "open" || req["width"] != float64(720) || req["height"] != float64(1616) || req["density_dpi"] != float64(320) {
		t.Errorf("request %v", req)
	}
	if st, err := c.OverlayDisplayState(ctx); err != nil || st.ID != 9 {
		t.Errorf("state %+v, %v", st, err)
	}
	if err := c.CloseOverlayDisplay(ctx); err != nil {
		t.Fatal(err)
	}
	if st, err := c.OverlayDisplayState(ctx); err != nil || st.ID != 0 || !st.Available {
		t.Errorf("state after close %+v, %v", st, err)
	}
}

func TestOverlayDisplayRefused(t *testing.T) {
	p, c := readyClient(t)
	p.overlay = func(req map[string]any) (any, *Error) {
		return nil, &Error{Code: "unsupported", Message: "Pinky may not change overlay_display_devices"}
	}
	_, err := c.OpenOverlayDisplay(context.Background(), 720, 1616, 320)
	if !errors.Is(err, driver.ErrUnsupported) {
		t.Errorf("without the permission: %v, want driver.ErrUnsupported", err)
	}
}

func TestLaunchOnDisplay(t *testing.T) {
	p, c := readyClient(t)
	ctx := context.Background()
	if err := c.Launch(ctx, "com.google.android.deskclock", 9); err != nil {
		t.Fatal(err)
	}
	if req := p.lastRequest("launch"); req["package"] != "com.google.android.deskclock" || req["display"] != float64(9) {
		t.Errorf("request %v", req)
	}
	// The main display is the default and not sent, as older apps expect.
	if err := c.Launch(ctx, "com.android.settings", 0); err != nil {
		t.Fatal(err)
	}
	if req := p.lastRequest("launch"); req["display"] != nil {
		t.Errorf("display %v on the phone's own screen", req["display"])
	}
}
