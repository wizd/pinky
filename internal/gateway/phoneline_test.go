package gateway

import (
	"testing"

	"github.com/DIYgod/pinky/internal/driver"
)

// An agent's list of phones says which are virtual, so it can tell a
// Simulator or emulator from the person's real phones.
func TestPhoneLineNamesVirtualPhones(t *testing.T) {
	for _, c := range []struct {
		info driver.Info
		want string
	}{
		{driver.Info{Platform: driver.IOS}, `iPhone (device "d1", online)`},
		{driver.Info{Platform: driver.Android}, `iPhone (device "d1", online)`},
		{driver.Info{Platform: driver.IOS, Virtual: true}, `iPhone (Simulator, device "d1", online)`},
		{driver.Info{Platform: driver.Android, Virtual: true}, `iPhone (emulator, device "d1", online)`},
	} {
		if got := PhoneLine("iPhone", c.info, "d1", "online"); got != c.want {
			t.Errorf("PhoneLine(%+v) = %q, want %q", c.info, got, c.want)
		}
	}
	if got := labelLocked(&device{id: "Pixel 9", info: driver.Info{Platform: driver.Android, Virtual: true}}); got != "Pixel 9 (emulator)" {
		t.Errorf("labelLocked = %q, want %q", got, "Pixel 9 (emulator)")
	}
}
