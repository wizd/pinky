package android

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/driver/android/adb"
)

// An adb server cut off from the local network. On macOS (15 and later) a
// process may use the local network only while the app responsible for it
// may (Privacy & Security › Local Network), and the adb server Pinky
// starts counts as Pinky. It keeps the Pinky that started it as its app
// after that one quit, and once an update replaced it, the server lost the
// network: on 2026-11-08 a server that Pinky 2026.1109.8 had started got
// "No route to host" at once for every phone on the network after Pinky
// updated itself to 2026.1109.10, while Pinky, a shell and a server
// started anew reached them. Its mDNS discovery listed nothing, pairing
// failed with "Unable to start pairing client", and the phones on Wi-Fi
// never came back; the ones on a cable worked.
//
// So when the server gets no route to an address that Pinky's own process
// reaches, the driver stops the server, if Pinky started it (in this run
// or an earlier one: adb.Client.OwnServer), and starts another one, which
// counts as the Pinky that runs.
//
// A server another program started is no different once that program
// quit, but stopping it may cut off the program and the phones that use
// it. On 2026-12-06 Pinky started next to a server some program had
// started while Pinky was not running; nothing used it, and it kept the
// phones on Wi-Fi away: one was listed as not on the network, the other
// not at all. So the driver stops another program's server too, and starts
// its own, when nothing uses it (adb.Client.StopIdleServer): no phone on
// it connected and ready, no other program connected to it. One in use it
// leaves running: the phones it cannot reach are listed offline with why
// (driver.SetupServerNoNetwork: netLink.why, offNetInfos), the person may
// restart it from such a phone's page (RestartServer), and CheckHost says
// what to do (adb_no_network).

// cutOffChecks: only macOS keeps a process off the local network
// (elsewhere "No route to host" is what a phone that left gives), so only
// there does the driver look for a server cut off from it. Tests turn it
// on.
var cutOffChecks = runtime.GOOS == "darwin"

const (
	// offNetRetry is how long Pinky leaves a server cut off from the
	// network that it could not restart (another program's) before it
	// looks again. One it restarted it does not restart again in this run
	// (serverWatch.tryRestart).
	offNetRetry = 10 * time.Minute
	// restartGrace is how long after a restart a failed connection is not
	// held against the phone (reconnector.refuse).
	restartGrace = 30 * time.Second
	// After a restart, the request that found the server cut off is made
	// again up to restartTries times, restartTryWait apart: a new server's
	// first TLS handshake with a phone failed once (platform-tools 37.0.1,
	// "Handshake failed in SSL_accept/SSL_connect"), and the server
	// connected it by itself six seconds later.
	restartTries = 3
)

// restartTryWait is the wait between those tries; tests shorten it.
var restartTryWait = 3 * time.Second

// dialWait is how long Pinky's own connection to an address may take.
const dialWait = 3 * time.Second

// dialOwn connects to addr from Pinky's own process, and closes the
// connection at once.
func dialOwn(ctx context.Context, addr string) error {
	d := net.Dialer{Timeout: dialWait}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	return c.Close()
}

// serverCutOff reports whether the adb server failed to reach addr because
// it cannot use the local network: on macOS, with a server on this
// computer, its words say that there was no route to addr (connecting) or
// that it could not start its pairing client (pairing; adb says that for
// no route and for a refused connection alike), while Pinky's own
// connection to addr goes through. A server on another computer
// (ANDROID_ADB_SERVER_ADDRESS, ADB_SERVER_SOCKET) reaches another network,
// which Pinky's connection tells nothing about.
func (p *Provider) serverCutOff(ctx context.Context, addr string, err error) bool {
	if !cutOffChecks || err == nil || addr == "" || !p.cfg.Client.Local() {
		return false
	}
	msg := strings.ToLower(err.Error())
	if !strings.Contains(msg, "no route to host") && !strings.Contains(msg, "unable to start pairing client") {
		return false
	}
	return p.dial(ctx, addr) == nil
}

// serverOffNetwork deals with an adb server that could not reach addr
// while Pinky could (serverCutOff): it stops one Pinky started, or another
// program's that nothing uses (stopIdle), and starts its own
// (Config.StopServer, Config.StartServer), once per run, and leaves any
// other running for the person to restart and CheckHost to report; while
// a start or restart is under way, it waits for that one. It reports
// whether a new server runs.
func (p *Provider) serverOffNetwork(ctx context.Context, addr string) bool {
	switch p.server.tryRestart(time.Now()) {
	case restartUnderway:
		return p.server.waitRestart(ctx)
	case restartNo:
		if p.server.justRestarted(time.Now()) {
			return true // another request restarted it just now: ask the new one
		}
		p.server.cutOff(addr)
		return false
	}
	if p.cfg.StartServer == nil {
		p.server.restarted(time.Now(), false, false, nil)
		p.server.cutOff(addr)
		return false
	}
	err := p.cfg.StopServer(ctx)
	switch {
	case errors.Is(err, adb.ErrNotOwnServer):
		return p.stopIdle(ctx, addr)
	case err != nil:
		p.server.restarted(time.Now(), true, false, nil)
		p.server.cutOff(addr)
		p.cfg.infof("android: the adb server Pinky started cannot reach %s on the local network, which Pinky reaches, and stopping it failed: %v", addr, err)
		return false
	}
	p.cfg.infof("android: the adb server Pinky started could not reach %s on the local network, which Pinky reaches (it lost Local Network access); Pinky stopped it (SIGTERM) and starts another", addr)
	return p.startAgain(ctx)
}

// stopIdle deals with a server another program started that cannot reach
// addr: Pinky stops it when nothing uses it (Config.StopIdleServer) and
// starts its own, which counts as its restart in this run. One in use, or
// one it cannot tell about, it leaves running for the person to restart
// (RestartServer), and looks at it again after offNetRetry.
func (p *Provider) stopIdle(ctx context.Context, addr string) bool {
	if err := p.cfg.StopIdleServer(ctx); err != nil {
		p.server.restarted(time.Now(), false, false, nil)
		p.server.cutOff(addr)
		p.cfg.infof("android: the adb server cannot reach %s on the local network, which Pinky reaches; another program started it, and Pinky leaves it running (%v): the person can restart it from the phone's page", addr, err)
		return false
	}
	p.cfg.infof("android: the adb server could not reach %s on the local network, which Pinky reaches; another program started it, and no phone and no other program used it, so Pinky stopped it (adb kill-server) and starts its own", addr)
	return p.startAgain(ctx)
}

// startAgain starts a server after Pinky stopped the one cut off from the
// network, and reports whether one runs.
func (p *Provider) startAgain(ctx context.Context) bool {
	serr := p.cfg.StartServer(ctx)
	p.server.restarted(time.Now(), true, true, serr)
	if serr != nil {
		p.cfg.infof("android: starting an adb server after stopping the one cut off from the network: %v", serr)
		return false
	}
	p.serverBack()
	return true
}

// serverBack has the phones the old server could not reach tried again at
// once, through the new one: the next List's passes connect them rather
// than wait for their next tries.
func (p *Provider) serverBack() {
	if p.wifi != nil {
		p.wifi.retryNow()
	}
	p.link.retryNoNet()
}

// RestartServer implements driver.ServerRestarter, for the person, on the
// page of a phone the adb server cannot reach (driver.SetupServerNoNetwork):
// it stops the server, whoever started it and whoever uses it
// (Config.KillServer), so every phone and program on it disconnects, as
// with `adb kill-server`; then it starts Pinky's own (Config.StartServer),
// which reaches the network as Pinky does, and has the phones the old one
// could not reach tried again at once. Unlike the driver's own restart, the
// person's is not limited to one per run. Only for a server on this
// computer, which Pinky can start.
func (p *Provider) RestartServer(ctx context.Context) error {
	if p.cfg.StartServer == nil || !p.cfg.Client.Local() {
		return fmt.Errorf("restarting the adb server: %w", driver.ErrUnsupported)
	}
	if !p.server.beginRestart(ctx) {
		return fmt.Errorf("restarting the adb server: %w", ctx.Err())
	}
	p.cfg.infof("android: restarting the adb server, as the person asked: Pinky stops it (adb kill-server), whoever started it, and starts its own")
	if err := p.cfg.KillServer(ctx); err != nil {
		p.server.abortRestart()
		return fmt.Errorf("restarting the adb server: %w", err)
	}
	serr := p.cfg.StartServer(ctx)
	p.server.restarted(time.Now(), true, true, serr)
	if serr != nil {
		p.cfg.infof("android: starting an adb server after the person's restart: %v", serr)
		return fmt.Errorf("restarting the adb server: %w", serr)
	}
	p.serverBack()
	return nil
}

// serverNoNetworkDetail says why a phone the server cannot reach is
// offline (driver.SetupServerNoNetwork), as Info.Detail: the server is one
// Pinky started (own), or another program's that Pinky leaves running.
func serverNoNetworkDetail(own bool) string {
	if own {
		return "The adb server cannot reach the phone on the network, though Pinky can, also after Pinky restarted it: on a Mac, check that Pinky is on in System Settings › Privacy & Security › Local Network, then restart the adb server from the phone's page in Pinky"
	}
	return "The adb server cannot reach the phone on the network, though Pinky can: another program started it, and Pinky leaves it running while phones or other programs may use it. Restart it from the phone's page in Pinky (they disconnect), or quit that program"
}

// offNetInfos lists, while the server that answers is cut off from the
// network (serverWatch.cutOffNow), the paired phones on Wireless debugging
// whose last connection failed for that reason and that are not connected
// another way, as offline with why (driver.SetupServerNoNetwork): such a
// phone would else show nothing of what keeps it away. Only the person's
// phones (the ones Pinky used, identity.go; without VerifyWiFi, the ones
// it connected at an address before): another device paired with the
// server is not Pinky's to list until it connects. infos are List's.
func (p *Provider) offNetInfos(infos []driver.Info) []driver.Info {
	if p.wifi == nil {
		return infos
	}
	cut, own := p.server.cutOffNow()
	if !cut {
		return infos
	}
	detail := serverNoNetworkDetail(own)
	for _, g := range p.wifi.cutOffPhones() {
		id := guidSerial(g)
		if id == "" || p.forgot(id) || !p.mayUseID(id) {
			continue
		}
		if (p.ids != nil && !p.ids.isKnown(id)) || (p.ids == nil && p.net.pairedAddr(g) == "") {
			continue
		}
		if i := slices.IndexFunc(infos, func(in driver.Info) bool { return in.ID == id }); i >= 0 {
			if in := &infos[i]; in.State != driver.StateOnline && in.Setup == "" {
				in.Setup, in.Detail = driver.SetupServerNoNetwork, detail
			}
			continue
		}
		// Its name, model and system the gateway has from its records.
		infos = append(infos, driver.Info{ID: id, Platform: driver.Android, Connection: "wifi", Backend: "scrcpy",
			State: driver.StateOffline, Setup: driver.SetupServerNoNetwork, Detail: detail})
	}
	return infos
}

var _ driver.ServerRestarter = (*Provider)(nil)

// afterRestart makes the request that found the server cut off (try) again
// through the server that came after the restart, up to restartTries
// times: again for any failure when retry says so, and for a server that
// still cannot reach addr. One that still cannot is recorded for CheckHost
// and gives an error wrapping driver.ErrPairNoNetwork.
func (p *Provider) afterRestart(ctx context.Context, addr string, try func() error, retry func(error) bool) error {
	var err error
	cut := false
	for i := range restartTries {
		if i > 0 && sleepCtx(ctx, restartTryWait) != nil {
			break
		}
		if err = try(); err == nil {
			p.server.reached()
			return nil
		}
		if cut = p.serverCutOff(ctx, addr, err); !cut && !retry(err) {
			return err
		}
	}
	if cut {
		p.server.cutOff(addr)
		p.cfg.infof("android: the adb server cannot reach %s on the local network either after Pinky restarted it", addr)
		return noNetwork(addr, err)
	}
	return err
}

// noNetwork is the error for a request to addr that a server cut off from
// the network could not make.
func noNetwork(addr string, err error) error {
	return fmt.Errorf("android: reaching %s failed: %w (%w)", addr, driver.ErrPairNoNetwork, err)
}

// connectAddr has the adb server connect at addr, as Client.Connect. A
// server that cannot reach the network while Pinky can is restarted when
// Pinky started it, and asked again (afterRestart); otherwise the error
// wraps driver.ErrPairNoNetwork.
func (p *Provider) connectAddr(ctx context.Context, addr string) error {
	connect := func() error { return p.cfg.Client.Connect(ctx, addr) }
	err := connect()
	if err == nil {
		p.server.reached()
		return nil
	}
	if !p.serverCutOff(ctx, addr, err) {
		return err
	}
	if !p.serverOffNetwork(ctx, addr) {
		return noNetwork(addr, err)
	}
	return p.afterRestart(ctx, addr, connect, func(error) bool { return true })
}
