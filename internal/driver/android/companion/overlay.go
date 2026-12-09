package companion

import (
	"context"
	"time"
)

// FeatureOverlayDisplay means the app opens and closes an overlay display
// (OpenOverlayDisplay) and launch takes a display: the app may write
// Android's overlay_display_devices setting, because the person granted it
// WRITE_SECURE_SETTINGS once from a computer, on Android 16 or later
// (before, Android's accessibility does not track overlay displays). Only
// builds that run tasks on the phone have it, and only the app's own uid
// may use it (docs/notes/android-overlay-display.md).
const FeatureOverlayDisplay = "overlay_display"

// OverlayDisplay is the display Android simulates for the app.
type OverlayDisplay struct {
	// Available says the app may open one: Android 16 and the permission.
	Available bool `json:"available"`
	// ID is the display's id; 0 when none is open.
	ID int `json:"display"`
	// Trusted and Private are the display's flags as Android reports
	// them. A display from own_content_only is trusted and not private,
	// which lets the app start activities there and its accessibility
	// service read and touch it.
	Trusted bool `json:"trusted"`
	Private bool `json:"private"`
}

// overlayOpenWait bounds opening the display: the app waits up to 5 s for
// Android to add it.
const overlayOpenWait = 15 * time.Second

// OpenOverlayDisplay asks the app for an overlay display of w×h pixels at
// dpi that hosts its own tasks, or the one it opened before. Android shows
// it in a floating window of its own. The error has code unsupported
// (driver.ErrUnsupported) without the permission or before Android 16, and
// busy when the person uses "Simulate secondary displays" themselves.
func (c *Client) OpenOverlayDisplay(ctx context.Context, w, h, dpi int) (*OverlayDisplay, error) {
	var d OverlayDisplay
	params := map[string]any{"op": "open", "width": w, "height": h, "density_dpi": dpi}
	if err := c.callFor(ctx, overlayOpenWait, "overlay_display", params, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

// OverlayDisplayState reports whether the app may open an overlay display
// and the one it has open, if any.
func (c *Client) OverlayDisplayState(ctx context.Context) (*OverlayDisplay, error) {
	var d OverlayDisplay
	if err := c.call(ctx, "overlay_display", map[string]any{"op": "state"}, &d, true); err != nil {
		return nil, err
	}
	return &d, nil
}

// CloseOverlayDisplay removes the overlay display the app opened, if any:
// Android moves the apps on it under the ones on the main display. It
// leaves the setting alone when the person changed it since.
func (c *Client) CloseOverlayDisplay(ctx context.Context) error {
	return c.call(ctx, "overlay_display", map[string]any{"op": "close"}, nil, true)
}

// Launch starts an app's launcher activity on a display: 0 is the main
// one; others need FeatureOverlayDisplay and a display Android lets
// ordinary apps start activities on (trusted and public, such as the
// overlay display). Builds that run tasks on the phone only. Never
// retried: the app may have started.
func (c *Client) Launch(ctx context.Context, pkg string, display int) error {
	params := map[string]any{"package": pkg}
	if display != 0 {
		params["display"] = display
	}
	return c.call(ctx, "launch", params, nil, false)
}
