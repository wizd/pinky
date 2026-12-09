package gateway

import (
	"context"
	"fmt"

	"github.com/DIYgod/pinky/internal/driver"
)

// RestartServer restarts the server on the computer that a phone's provider
// goes through, when the provider can (driver.ServerRestarter: Android's
// adb server, which on a Mac may lack the Local Network access that Pinky
// has), as the person asked on the phone's page or in its checkup. The
// provider stops the server, whoever started it, and starts its own: every
// phone on it disconnects for a moment, also those on a cable, and tasks on
// them wait as for any short disconnection; other programs that use the
// server lose their connection. Pinky never does this by itself for a
// server that phones or other programs use (internal/driver/android/offnet.go).
func (g *Gateway) RestartServer(ctx context.Context, deviceID string) error {
	g.mu.Lock()
	d := g.devices[deviceID]
	var (
		p    driver.Provider
		name string
	)
	if d != nil {
		p, name = d.provider, d.name() // discovery sets them again under g.mu
	}
	g.mu.Unlock()
	if d == nil {
		return ErrUnknownDevice
	}
	r, ok := p.(driver.ServerRestarter)
	if !ok {
		return fmt.Errorf("%s: %w", name, driver.ErrUnsupported)
	}
	g.log.Info("restarting the phone's server, as the person asked", "platform", p.Platform(), "device", deviceID)
	if err := r.RestartServer(ctx); err != nil {
		g.log.Warn("restart the phone's server", "device", deviceID, "err", err)
		return err
	}
	g.discoverSoon()
	return nil
}

// RestartServerFor restarts the server on the computer that a platform's
// provider goes through, where there is no phone yet: on Add phone ›
// Android, when pairing or connecting through Tailscale failed because the
// adb server cannot reach the network (driver.ErrPairNoNetwork). It takes
// the first provider of the platform that can (driver.ServerRestarter): for
// Android, the one whose adb server pairs and connects phones over the
// network. It does what RestartServer does, and the same phones and
// programs disconnect. It returns driver.ErrUnsupported when no provider
// of the platform can. Like RestartServer, it is not in API: the client
// finds it with a type assertion.
func (g *Gateway) RestartServerFor(ctx context.Context, platform driver.Platform) error {
	var r driver.ServerRestarter
	for _, p := range g.opt.Providers {
		if sr, ok := p.(driver.ServerRestarter); ok && p.Platform() == platform {
			r = sr
			break
		}
	}
	if r == nil {
		return fmt.Errorf("restarting the %s server: %w", platform, driver.ErrUnsupported)
	}
	g.log.Info("restarting the platform's server, as the person asked", "platform", platform)
	if err := r.RestartServer(ctx); err != nil {
		g.log.Warn("restart the platform's server", "platform", platform, "err", err)
		return err
	}
	g.discoverSoon()
	return nil
}
