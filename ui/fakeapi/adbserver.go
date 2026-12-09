package fakeapi

import (
	"context"
	"fmt"
	"slices"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/gateway"
)

// serverCutOffDetail is what the Android driver says of a phone on the
// network that the computer's adb server cannot reach, a server another
// program started and uses (internal/driver/android/offnet.go).
const serverCutOffDetail = "The adb server cannot reach the phone on the network, though Pinky can: another program started it, " +
	"and Pinky leaves it running while phones or other programs may use it. " +
	"Restart it from the phone's page in Pinky (they disconnect), or quit that program"

// serverHostCheck is the computer's item that the gateway puts first in an
// Android phone's checkup while the adb server cannot reach a phone on the
// network (the Android driver's CheckHost).
var serverHostCheck = driver.Check{ID: driver.CheckHost, Status: driver.CheckFail, Fix: "adb_no_network",
	Detail: "Android's adb server cannot reach phones on the local network: it got no route to 192.168.1.42:41000, which Pinky reaches."}

// serverCutOffLocked reports whether the adb server cannot reach a phone
// on the network: one listed so, until a restart (RestartServer,
// RestartServerFor) brings it back.
func (a *API) serverCutOffLocked() bool {
	return slices.ContainsFunc(a.devices, func(d *device) bool { return d.info.Setup == driver.SetupServerNoNetwork })
}

// serverHostLocked is what HostChecks reports for Android phones: while
// the adb server cannot reach a phone on the network (serverCutOffLocked),
// the Android driver's CheckHost says so, as serverHostCheck does in a
// checkup; nothing otherwise.
func (a *API) serverHostLocked() driver.HostCheck {
	if !a.serverCutOffLocked() {
		return driver.HostCheck{}
	}
	return driver.HostCheck{Missing: serverHostCheck.Fix, Detail: serverHostCheck.Detail}
}

// CutOffServer shows an Android phone as the driver lists one on the
// network that the computer's adb server cannot reach, though Pinky can
// (driver.SetupServerNoNetwork). Until a restart, the host check says so
// for Android phones (HostChecks), and their checkups start with the
// computer's item (serverHostCheck).
func (a *API) CutOffServer(deviceID string) {
	a.mu.Lock()
	if d := a.device(deviceID); d != nil {
		d.info.Connection = "wifi"
		setStep(&d.info, driver.Info{State: driver.StateOffline, Setup: driver.SetupServerNoNetwork, Detail: serverCutOffDetail})
	}
	a.mu.Unlock()
	a.emit(gateway.Event{Kind: gateway.EventDevices, DeviceID: deviceID})
}

// CutOffServerNetwork has the computer's adb server lose the local network,
// as one that another program started without Local Network access: QR
// pairings, pairing with a code and connecting at an address, also through
// Tailscale, fail with driver.ErrPairNoNetwork, worded as the Android
// driver's, until the server restarts (RestartServer, RestartServerFor).
func (a *API) CutOffServerNetwork() {
	a.mu.Lock()
	a.srvNoNet = true
	a.mu.Unlock()
}

// serverNoNetwork returns, while the adb server cannot reach the network
// (CutOffServerNetwork), the Android driver's error for pairing with
// (pair) or connecting to addr; nil otherwise.
func (a *API) serverNoNetwork(addr string, pair bool) error {
	a.mu.Lock()
	cut := a.srvNoNet
	a.mu.Unlock()
	switch {
	case !cut:
		return nil
	case pair:
		return fmt.Errorf("android: pairing with %s failed: %w (adb: pairing failed: Unable to start pairing client.)", addr, driver.ErrPairNoNetwork)
	}
	return fmt.Errorf("android: reaching %s failed: %w (adb: failed to connect to '%s': No route to host)", addr, driver.ErrPairNoNetwork, addr)
}

// RestartServer implements the client's restart of the adb server
// (gateway.RestartServer): the phones it could not reach come back online,
// or it fails with what SetServerRestartError set.
func (a *API) RestartServer(ctx context.Context, deviceID string) error {
	a.mu.Lock()
	a.srvRestarts = append(a.srvRestarts, deviceID)
	err := a.srvErr
	var back []string
	if err == nil {
		back = a.restartServerLocked()
	}
	a.mu.Unlock()
	for _, id := range back {
		a.emit(gateway.Event{Kind: gateway.EventDevices, DeviceID: id})
	}
	return err
}

// RestartServerFor implements the client's restart of the adb server where
// there is no phone yet (gateway.RestartServerFor), on Add phone › Android:
// as RestartServer, for Android. Other platforms have no server to
// restart.
func (a *API) RestartServerFor(ctx context.Context, platform driver.Platform) error {
	a.mu.Lock()
	a.srvRestartsFor = append(a.srvRestartsFor, platform)
	err := a.srvErr
	if platform != driver.Android {
		err = fmt.Errorf("restarting the %s server: %w", platform, driver.ErrUnsupported)
	}
	var back []string
	if err == nil {
		back = a.restartServerLocked()
	}
	a.mu.Unlock()
	for _, id := range back {
		a.emit(gateway.Event{Kind: gateway.EventDevices, DeviceID: id})
	}
	return err
}

// restartServerLocked restarts the fake's adb server, which reaches the
// network again, and returns the phones it brings back online.
func (a *API) restartServerLocked() []string {
	a.srvNoNet = false
	var back []string
	for _, d := range a.devices {
		if d.info.Setup == driver.SetupServerNoNetwork {
			setStep(&d.info, driver.Info{State: driver.StateOnline})
			back = append(back, d.info.ID)
		}
	}
	return back
}

// ServerRestarts returns the phones RestartServer was called for.
func (a *API) ServerRestarts() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.srvRestarts)
}

// ServerRestartsFor returns the platforms RestartServerFor was called for.
func (a *API) ServerRestartsFor() []driver.Platform {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.srvRestartsFor)
}

// SetServerRestartError makes RestartServer and RestartServerFor fail with
// err.
func (a *API) SetServerRestartError(err error) {
	a.mu.Lock()
	a.srvErr = err
	a.mu.Unlock()
}
