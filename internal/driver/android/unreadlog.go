package android

import (
	"sync"

	"github.com/DIYgod/pinky/internal/driver/android/adb"
)

// A connection over the network that adb lists as online, whose phone does
// not answer when List asks which it is, and that the driver cannot place
// is left out of the list (unread): a phone connected by hand with adb
// connect that this Pinky never set up, whose answer takes longer than
// List waits, never shows up. Its error went to the debug log only, so
// Send Feedback's diagnostics said nothing about such a phone (GitHub
// DIYgod/pinky#296). sayUnread logs it at Info.

// unreadLog is the connections sayUnread logged, by adb serial.
type unreadLog struct {
	mu   sync.Mutex
	said map[string]bool
}

// sayUnread logs at Info each connection over the network that List left
// out because its phone did not answer (errs[i], the error of entries[i],
// nil when it answered or is still starting; only online entries are
// asked) and connPhone does not place it. It logs a connection once, and
// again only after its phone answered or the connection went away.
func (p *Provider) sayUnread(entries []adb.DeviceEntry, errs []error) {
	l := &p.unreadSaid
	l.mu.Lock()
	defer l.mu.Unlock()
	left := map[string]bool{}
	for i, e := range entries {
		if errs[i] == nil || !e.Wireless() || p.connPhone(e) != "" {
			continue
		}
		left[e.Serial] = true
		if !l.said[e.Serial] {
			p.cfg.infof("android: left out %s, a connection over the network: its phone did not answer when asked which it is (%v), and Pinky does not know whose it is", e.Serial, errs[i])
		}
	}
	l.said = left
}
