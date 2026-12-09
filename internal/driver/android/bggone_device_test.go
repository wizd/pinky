//go:build device

package android

import (
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/screen"
)

// TestDeviceBackgroundEndsByItself: when a background display's scrcpy
// server dies while the phone stays connected, the display says through
// Ended that it ended by itself (GitHub issue #265), so that the gateway
// opens another. It no longer reads, and the phone's own screen still does.
func TestDeviceBackgroundEndsByItself(t *testing.T) {
	d, ctx, _ := openEmulator(t)
	if !d.BackgroundSupported() {
		t.Skip("this phone cannot read a background display")
	}
	if _, err := d.client.Shell(ctx, d.info.ID, "am force-stop com.android.settings"); err != nil {
		t.Fatal(err)
	}
	b, err := d.OpenDisplay(ctx, DisplayOptions{App: "com.android.settings"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	var s *screen.Screen
	for i := 0; i < 10; i++ {
		if s, err = b.Observe(ctx, driver.ObserveOptions{}); err == nil && s.App.ID == "com.android.settings" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err != nil || s == nil || s.App.ID != "com.android.settings" {
		t.Fatalf("read of the display: %v, %v", s, err)
	}
	if e := b.Ended(); e != nil {
		t.Fatalf("Ended = %v while the display works", e)
	}

	// Only a background display's server has new_display on its command
	// line.
	if _, err := d.client.Shell(ctx, d.info.ID, "pkill -f new_display"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(15 * time.Second); b.Ended() == nil; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("Ended is nil 15 s after the display's server died")
		}
	}
	t.Logf("Ended: %v", b.Ended())
	if s, err := b.Observe(ctx, driver.ObserveOptions{}); err == nil {
		t.Errorf("the display still reads after it ended: %q", s.App.ID)
	}
	if _, err := d.Observe(ctx, driver.ObserveOptions{}); err != nil {
		t.Errorf("the phone's own screen: %v", err)
	}
}
