// Command overlaycheck tries the background screen without Wireless
// debugging on the phone it runs on (docs/notes/android-overlay-display.md):
// it asks Pinky's app for an overlay display, starts an app there, reads
// the display through accessibility, captures it, swipes on it, checks
// that back is refused there, and closes the display. Only the app's own uid may open
// the display, so it runs under run-as, with a debug build of the app whose
// service is on and which holds WRITE_SECURE_SETTINGS:
//
//	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o overlaycheck ./internal/driver/android/companion/cmd/overlaycheck
//	adb push overlaycheck /data/local/tmp/
//	adb shell pm grant app.pinky.companion.dev android.permission.WRITE_SECURE_SETTINGS
//	adb shell run-as app.pinky.companion.dev cp /data/local/tmp/overlaycheck .
//	adb shell run-as app.pinky.companion.dev ./overlaycheck -dev
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/DIYgod/pinky/internal/driver/android/companion"
	"github.com/DIYgod/pinky/internal/screen"
)

var (
	app  = flag.String("app", "com.android.settings", "app to start on the display")
	dev  = flag.Bool("dev", false, "use the development build of Pinky's app")
	keep = flag.Duration("keep", 0, "keep the display open this long before closing it")
)

func main() {
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "overlaycheck:", err)
		os.Exit(1)
	}
}

func step(name string, t0 time.Time, format string, a ...any) {
	fmt.Printf("%-24s %-8v %s\n", name, time.Since(t0).Round(time.Millisecond), fmt.Sprintf(format, a...))
}

func run(ctx context.Context) error {
	pinky := companion.Release
	if *dev {
		pinky = companion.Dev
	}
	c := companion.NewLocal(pinky)
	defer c.Close()

	t0 := time.Now()
	info, err := c.Ping(ctx)
	if err != nil {
		return err
	}
	step("ping", t0, "Android %s (API %d), features %v", info.Release, info.SDK, info.Features)
	if !slices.Contains(info.Features, companion.FeatureOverlayDisplay) {
		return fmt.Errorf("the app has no %s: a build that runs tasks on the phone, Android 16 and WRITE_SECURE_SETTINGS are needed", companion.FeatureOverlayDisplay)
	}

	t0 = time.Now()
	mainTree, err := c.Dump(ctx, companion.DumpOptions{MaxNodes: 1})
	if err != nil {
		return err
	}
	w, h, dpi := mainTree.Display.Width, mainTree.Display.Height, mainTree.Display.DensityDPI
	step("main display", t0, "%dx%d at %d dpi", w, h, dpi)

	t0 = time.Now()
	d, err := c.OpenOverlayDisplay(ctx, w, h, dpi)
	if err != nil {
		return err
	}
	step("open", t0, "display %d, trusted %v, private %v", d.ID, d.Trusted, d.Private)
	defer func() {
		t0 := time.Now()
		if err := c.CloseOverlayDisplay(context.Background()); err != nil {
			fmt.Fprintln(os.Stderr, "overlaycheck: close:", err)
			return
		}
		st, err := c.OverlayDisplayState(context.Background())
		if err != nil {
			fmt.Fprintln(os.Stderr, "overlaycheck: state:", err)
			return
		}
		step("close", t0, "display open now: %d", st.ID)
	}()

	t0 = time.Now()
	if err := c.Launch(ctx, *app, d.ID); err != nil {
		return err
	}
	step("launch", t0, "%s on display %d", *app, d.ID)

	// Accessibility may not track a new display at once.
	var t *companion.Tree
	t0 = time.Now()
	for {
		t, err = c.Dump(ctx, companion.DumpOptions{Display: d.ID})
		// More than the splash screen's one node.
		if err == nil && t.Nodes > 1 && foreground(t) != "" {
			break
		}
		if time.Since(t0) > 15*time.Second {
			return fmt.Errorf("read display %d: %v (%d nodes)", d.ID, err, nodes(t))
		}
		time.Sleep(300 * time.Millisecond)
	}
	step("observe", t0, "%d nodes, app %s, display %dx%d", t.Nodes, foreground(t), t.Display.Width, t.Display.Height)

	t0 = time.Now()
	var shot struct {
		Width  int `json:"width"`
		Height int `json:"height"`
		Bytes  int `json:"bytes"`
	}
	if err := c.Call(ctx, "screenshot", map[string]any{"display": d.ID, "quality": 50}, &shot); err != nil {
		return fmt.Errorf("screenshot of display %d: %w", d.ID, err)
	}
	step("screenshot", t0, "%dx%d, %d bytes of JPEG", shot.Width, shot.Height, shot.Bytes)

	t0 = time.Now()
	mainNow, err := c.Dump(ctx, companion.DumpOptions{})
	if err != nil {
		return err
	}
	step("main display still", t0, "app %s", foreground(mainNow))

	// A swipe up in the middle scrolls; it presses nothing.
	cx, cy := t.Display.Width/2, t.Display.Height/2
	t0 = time.Now()
	if err := c.Gesture(ctx, d.ID, companion.Stroke{Points: []screen.Point{{X: cx, Y: cy + cy/3}, {X: cx, Y: cy - cy/3}}, Duration: 300 * time.Millisecond}); err != nil {
		return err
	}
	step("swipe", t0, "on display %d", d.ID)

	t0 = time.Now()
	err = c.Global(ctx, d.ID, "back")
	if !companion.IsCode(err, "unsupported") {
		return fmt.Errorf("back on the overlay display: %v, want unsupported (it would go to the main display)", err)
	}
	step("back refused", t0, "%v", err)

	if *keep > 0 {
		time.Sleep(*keep)
	}
	return nil
}

// foreground is the package of the display's first application window.
func foreground(t *companion.Tree) string {
	if t == nil {
		return ""
	}
	for _, w := range t.Windows {
		if w.Type == companion.WindowApplication && w.Package != "" {
			return w.Package
		}
	}
	return ""
}

func nodes(t *companion.Tree) int {
	if t == nil {
		return 0
	}
	return t.Nodes
}
