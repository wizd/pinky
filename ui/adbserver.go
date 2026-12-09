package ui

import (
	"context"
	"time"

	mg "github.com/egoist/mygo/ui"

	"github.com/DIYgod/pinky/cmd/pinky/locales"
	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/gateway"
)

// An Android phone on the network that Pinky reaches but the computer's adb
// server does not (driver.SetupServerNoNetwork): on a Mac, the program that
// started the server may lack Local Network access. Pinky restarts such a
// server by itself only while no phone and no other program uses it
// (internal/driver/android/offnet.go). Otherwise the phone's page says why
// it is offline and offers Restart adb server… instead of Reconnect, and so
// does the checkup's item for the computer; the restart asks first, since
// every phone on the server and every other program that uses it
// disconnects. Add phone › Android, where there is no phone yet, offers the
// same (serverRestartAt) under the error of a pairing, or of a connection
// at an address or through Tailscale, that failed for that reason
// (driver.ErrPairNoNetwork), and under its main step's problem with the
// computer when the driver's host check finds the server cut off
// (adb_no_network).

// serverRestarter restarts the server on the computer that a phone's
// provider goes through (gateway.RestartServer).
type serverRestarter interface {
	RestartServer(ctx context.Context, deviceID string) error
}

// platformServerRestarter restarts the server on the computer that a
// platform's provider goes through, where there is no phone yet
// (gateway.RestartServerFor).
type platformServerRestarter interface {
	RestartServerFor(ctx context.Context, platform driver.Platform) error
}

// serverState is the restart of the adb server: asked about for which
// phone, or for which place on Add phone (atAsking, askAt), and whether it
// runs.
type serverState struct {
	asking     bool
	askFor     string
	atAsking   bool
	askAt      string
	restarting bool
}

// serverCutOff reports whether the adb server cannot reach a phone on the
// network that Pinky reaches.
func serverCutOff(d gateway.DeviceView) bool {
	return d.Info.Setup == driver.SetupServerNoNetwork && d.Info.State != driver.StateOnline
}

// serverRestartButton is Restart adb server…, which asks first
// (serverRestartDialog), where the gateway can restart the server; it
// reports whether it showed. small is the checkup's, under an item's words.
func (a *app) serverRestartButton(c *mg.Context, d gateway.DeviceView, small bool) bool {
	if _, ok := a.api.(serverRestarter); !ok {
		return false
	}
	st := &a.srv
	row := mg.Row(c).Gap(8).AlignItems(mg.Center)
	if small {
		row.Margin(4, 0, 0, 0)
	}
	row.Children(func() {
		label := locales.PhoneServerRestart()
		b := button(c.Key("server-restart-"+d.Info.ID), label, btnOpt{kind: btnPrimary, small: small}).Label(label).Disabled(st.restarting)
		if b.Clicked() {
			st.asking, st.askFor = true, d.Info.ID
		}
		if st.restarting {
			spinner(c)
		}
	})
	return true
}

// serverRestartDialog asks before restarting the adb server for a phone.
func (a *app) serverRestartDialog(c *mg.Context, d gateway.DeviceView) {
	st := &a.srv
	if !st.asking || st.askFor != d.Info.ID {
		return
	}
	if mg.AlertDialog(c.Key("server-restart-ask"), &st.asking, locales.PhoneServerRestartTitle(), locales.PhoneServerRestartMessage(),
		locales.SettingsCancel(), locales.PhoneServerRestartConfirm()) == 1 {
		a.restartServer(d)
	}
	if !st.asking {
		st.askFor = ""
	}
}

// restartServer asks the gateway to restart the adb server, and says how it
// went in a notice.
func (a *app) restartServer(d gateway.DeviceView) {
	r, ok := a.api.(serverRestarter)
	st := &a.srv
	if !ok || st.restarting {
		return
	}
	st.asking, st.askFor, st.restarting = false, "", true
	id, name := d.Info.ID, d.Info.Name
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, time.Minute)
		defer cancel()
		err := r.RestartServer(ctx, id)
		a.post(func() {
			st.restarting = false
			if err != nil {
				a.toasts = append(a.toasts, locales.PhoneServerRestartFailed(errText(err)))
				return
			}
			a.toasts = append(a.toasts, locales.PhoneServerRestarted(name))
		})
	}()
}

// serverRestartAt is Restart adb server… on Add phone › Android, where
// there is no phone yet: under the error of a pairing, a connection at an
// address (the connect step, Connect by IP address) or one through
// Tailscale that failed because the adb server cannot reach the network
// (pairingErrNoNetwork), and under the main step's problem with the
// computer when the gateway's host check says so (adb_no_network,
// addAndroid). It asks first, as on a phone's page; once the server
// restarted, a notice says to try again (afterServerRestart). at names the
// place, so that only the one that asked shows the question. It shows
// nothing where the gateway cannot restart the server without a phone
// (gateway.RestartServerFor is not in gateway.API).
func (a *app) serverRestartAt(c *mg.Context, at string) {
	if _, ok := a.api.(platformServerRestarter); !ok {
		return
	}
	st := &a.srv
	mg.Row(c).Gap(8).AlignItems(mg.Center).Children(func() {
		label := locales.PhoneServerRestart()
		b := button(c.Key("server-restart-at-"+at), label, btnOpt{kind: btnPrimary, small: true}).Label(label).Disabled(st.restarting)
		if b.Clicked() {
			st.atAsking, st.askAt = true, at
		}
		if st.restarting {
			spinner(c)
		}
	})
	if !st.atAsking || st.askAt != at {
		return
	}
	if mg.AlertDialog(c.Key("server-restart-at-ask"), &st.atAsking, locales.PhoneServerRestartTitle(), locales.PhoneServerRestartMessage(),
		locales.SettingsCancel(), locales.PhoneServerRestartConfirm()) == 1 {
		a.restartServerAt()
	}
	if !st.atAsking {
		st.askAt = ""
	}
}

// restartServerAt asks the gateway to restart Android's adb server for Add
// phone, and says how it went in a notice.
func (a *app) restartServerAt() {
	r, ok := a.api.(platformServerRestarter)
	st := &a.srv
	if !ok || st.restarting {
		return
	}
	st.atAsking, st.askAt, st.restarting = false, "", true
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, time.Minute)
		defer cancel()
		err := r.RestartServerFor(ctx, driver.Android)
		a.post(func() {
			st.restarting = false
			if err != nil {
				a.toasts = append(a.toasts, locales.PhoneServerRestartFailed(errText(err)))
				return
			}
			a.afterServerRestart()
			a.toasts = append(a.toasts, locales.PairingServerRestarted())
		})
	}()
}

// afterServerRestart drops what Add phone › Android said about the adb
// server that could not reach the network, now that it restarted, for the
// person to try again: a QR pairing that failed so stops, and its step
// starts a new one with a new code when it shows (addQR); the code form,
// the connect step, Connect by IP address and the phones on the tailnet
// drop that error, keeping what was typed. The main step drops the
// computer's problem at once, and its next frame asks the gateway's host
// check again, dropping an answer asked for before (androidHost): a server
// that still cannot reach the network shows the problem again.
func (a *app) afterServerRestart() {
	st := &a.add.pair
	if st.state == "failed" && st.noNet {
		a.stopPairing()
	}
	if st.formNoNet {
		st.formErr, st.formNoNet = "", false
	}
	tn := &a.tn
	for addr, cut := range tn.noNet {
		if cut {
			tn.connErr[addr], tn.noNet[addr] = "", false
		}
	}
	d := &a.droid
	if d.host.Missing == "adb_no_network" {
		d.host = driver.HostCheck{}
	}
	d.hostAt = time.Time{}
	d.hostSeq++
}
