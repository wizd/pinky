//go:build device

package android

import (
	"slices"
	"testing"
	"time"
)

// TestEmulatorMoveAppsToMain: for a handoff (GitHub issue #289), the apps
// on a background display move to the main display in the order they had
// there, the one in front ending up in front, and the display is left with
// none. Two apps are opened on the display, Settings and then the clock,
// so the clock is in front.
//
//	go test -c -tags device -o /tmp/pinky-and/android.test ./internal/driver/android
//	scripts/devlock.sh emulator-5560 env PINKY_DEVICE=emulator-5560 PINKY_TEST_PIN=1234 /tmp/pinky-and/android.test -test.run TestEmulatorMoveAppsToMain -test.v
func TestEmulatorMoveAppsToMain(t *testing.T) {
	d, ctx, _ := openEmulator(t)
	if !d.BackgroundSupported() {
		t.Skip("this phone cannot read a background display")
	}
	pkgs := []string{"com.android.settings", "com.google.android.deskclock"}
	for _, pkg := range pkgs {
		if _, err := d.client.Shell(ctx, d.info.ID, "am force-stop "+pkg); err != nil {
			t.Fatal(err)
		}
	}
	b, err := d.OpenDisplay(ctx, DisplayOptions{App: pkgs[0]})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if err := b.Launch(ctx, pkgs[1]); err != nil {
		t.Fatal(err)
	}
	on := func(display int) []int {
		t.Helper()
		roots, err := d.rootTasks(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int
		for _, r := range roots {
			if r.display == display {
				ids = append(ids, r.id)
			}
		}
		return ids
	}
	var before []int
	for deadline := time.Now().Add(10 * time.Second); len(before) < 2; time.Sleep(300 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the display has root tasks %v, want two", before)
		}
		before = on(b.display)
	}
	t.Logf("display %d before: %v", b.display, before)

	moved, err := b.MoveAppsToMain(ctx)
	if err != nil || moved != len(before) {
		t.Fatalf("MoveAppsToMain = %d, %v; want %d", moved, err, len(before))
	}
	if left := on(b.display); len(left) != 0 {
		t.Errorf("display %d still has %v", b.display, left)
	}
	main := on(0)
	t.Logf("main display after: %v", main)
	if len(main) < len(before) || !slices.Equal(main[:len(before)], before) {
		t.Errorf("the main display's root tasks begin %v, want %v in that order", main, before)
	}
}
