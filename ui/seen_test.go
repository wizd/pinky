package ui

import (
	"testing"
	"time"

	mg "github.com/egoist/mygo/ui"

	"github.com/DIYgod/pinky/cmd/pinky/locales"
	"github.com/DIYgod/pinky/internal/demo"
	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/gateway"
	"github.com/DIYgod/pinky/internal/policy"
)

// TestSeenPhonePage: on the real gateway, a phone Pinky had that is not
// back after a restart is on the list, offline. Its page says when Pinky
// last had it and that Pinky connects to it again by itself, not only that
// it is not connected, and the sidebar says it is offline, in each of the
// client's languages.
func TestSeenPhonePage(t *testing.T) {
	dir := t.TempDir()
	const id, name = "px-9", "Pixel 9"
	first, err := gateway.New(gateway.Options{Providers: []driver.Provider{demo.NewProvider(driver.Android, demo.NewDevice(id, name, driver.Android))},
		Policy: policy.Default(), DataDir: dir, DiscoverEvery: 20 * time.Millisecond, NoScreenshots: true})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if devs := first.Devices(); len(devs) == 1 && devs[0].Status == gateway.DeviceIdle {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the Pixel did not connect: %+v", first.Devices())
		}
	}
	first.Flush()
	first.Close()

	ga := newStepsAppIn(t, dir, &stepsProvider{platform: driver.Android})
	ga.waitFor(t, "the Pixel's card", func() bool { return ga.device(id).Status == gateway.DeviceOffline })
	seen := ga.device(id).LastSeen
	if seen.IsZero() {
		t.Fatalf("the Pixel's card says nothing of when Pinky last had it: %+v", ga.device(id))
	}
	for _, lang := range testLanguages() {
		tt := mg.NewTester(ga.view, 1280, 820)
		inLanguage(t, lang, tt)
		ga.selectPhone(id)
		tt.Frame()
		tt.Frame()
		if !hasText(tt, locales.PhoneOffline(name)) || !hasText(tt, locales.PhoneLastConnected(seen)) || hasText(tt, locales.PhoneNotConnected()) {
			t.Errorf("%s: the Pixel's page: %q", lang, tt.Texts())
		}
		if _, ok := tt.Find(locales.SidebarPhoneRow(name, locales.GwStatusOffline())); !ok {
			t.Errorf("%s: the sidebar does not say the Pixel is offline: %q", lang, tt.Texts())
		}
	}
}
