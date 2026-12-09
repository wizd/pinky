package android

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/driver/android/adb"
)

// cutOffFake is a reconnecting driver whose adb server cannot reach the
// network (fakeADB.noRoute) while Pinky can. own says whether Pinky
// started that server: stopping it then gives a server that can. Another
// program's server is in use unless idle is set: StopIdleServer then
// stops it, and KillServer, the person's restart, always does.
type cutOffFake struct {
	f                *fakeADB
	p                *Provider
	stops, starts    atomic.Int32
	idleStops, kills atomic.Int32
	dials            atomic.Int32
	idle             atomic.Bool

	mu    sync.Mutex
	infos []string // what the driver logged at Infof
}

// logged reports whether a message the driver logged at Infof has s in it.
func (c *cutOffFake) logged(s string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(c.infos, func(m string) bool { return strings.Contains(m, s) })
}

func newCutOffFake(t *testing.T, own bool) *cutOffFake {
	t.Helper()
	c := &cutOffFake{}
	f := startFakeADB(t)
	cfg := f.config()
	cfg.ReconnectWiFi = true
	cfg.KnownHosts = func() ([]string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return slices.Clone(f.known), nil
	}
	cfg.StopServer = func(ctx context.Context) error {
		c.stops.Add(1)
		if !own {
			return adb.ErrNotOwnServer
		}
		f.set(func(f *fakeADB) { f.noRoute = false })
		return nil
	}
	cfg.StopIdleServer = func(ctx context.Context) error {
		c.idleStops.Add(1)
		if !c.idle.Load() {
			return fmt.Errorf("%w (1 connection(s) from other processes)", adb.ErrServerInUse)
		}
		f.set(func(f *fakeADB) { f.noRoute = false })
		return nil
	}
	cfg.KillServer = func(ctx context.Context) error {
		c.kills.Add(1)
		f.set(func(f *fakeADB) { f.noRoute = false })
		return nil
	}
	cfg.StartServer = func(ctx context.Context) error {
		c.starts.Add(1)
		return nil
	}
	cfg.Infof = func(format string, args ...any) {
		c.mu.Lock()
		c.infos = append(c.infos, fmt.Sprintf(format, args...))
		c.mu.Unlock()
		t.Logf(format, args...)
	}
	old, oldChecks, oldWait := reconnectSearch, cutOffChecks, restartTryWait
	reconnectSearch, cutOffChecks, restartTryWait = 300*time.Millisecond, true, 10*time.Millisecond
	t.Cleanup(func() { reconnectSearch, cutOffChecks, restartTryWait = old, oldChecks, oldWait })
	c.f, c.p = f, NewProvider(cfg)
	// The tests run reconnect themselves: List (ConnectWiFi, PairWithCode)
	// must not start passes that outlive the test and read the globals.
	c.p.wifi.running = true
	// No kept address answers: these tests are about the search's.
	c.p.wifi.probe = func(context.Context, string) error { return errors.New("connect: connection refused") }
	c.p.dial = func(ctx context.Context, addr string) error {
		c.dials.Add(1)
		return nil // Pinky reaches every address
	}
	f.set(func(f *fakeADB) {
		f.noRoute = true
		f.known = []string{guidPixel}
		f.own = []string{guidPixel + "\t_adb-tls-connect._tcp\t192.168.1.42:41000"}
	})
	return c
}

// TestReconnectServerCutOff: the adb server Pinky started gets no route to
// a paired phone that Pinky reaches, as one that lost macOS's Local
// Network access when an update replaced the Pinky that started it. The
// driver stops it, starts another and connects the phone through that
// one, and the restart neither counts as another program's nor holds the
// phone back.
func TestReconnectServerCutOff(t *testing.T) {
	c := newCutOffFake(t, true)
	ctx := context.Background()
	away, connected := c.p.wifi.reconnect(ctx, entries(t, c.p))
	if !connected || away {
		t.Errorf("reconnect = away %v, connected %v", away, connected)
	}
	if c.stops.Load() != 1 || c.starts.Load() != 1 {
		t.Errorf("stops %d, starts %d, want one each", c.stops.Load(), c.starts.Load())
	}
	if _, connects := c.f.counts(); !slices.Equal(connects, []string{"192.168.1.42:41000", "192.168.1.42:41000"}) {
		t.Errorf("connects %q", connects)
	}
	if h := c.p.CheckHost(); h.Missing != "" {
		t.Errorf("CheckHost = %+v", h)
	}
	if c.p.wifi.holdBack(guidPixel, "192.168.1.42:41000") {
		t.Error("the phone is held back for the server's failure")
	}
}

// TestReconnectServerCutOffAgain: a server Pinky started anew that cannot
// reach the network either is never restarted again in this run, also
// after offNetRetry (every restart drops every connection on the server),
// and CheckHost says so.
func TestReconnectServerCutOffAgain(t *testing.T) {
	c := newCutOffFake(t, true)
	c.p.cfg.StopServer = func(ctx context.Context) error { c.stops.Add(1); return nil } // the new one is cut off too
	ctx := context.Background()
	if _, connected := c.p.wifi.reconnect(ctx, entries(t, c.p)); connected {
		t.Fatal("connected through a server that cannot reach the network")
	}
	c.p.wifi.reconnect(ctx, entries(t, c.p))
	c.p.server.mu.Lock()
	c.p.server.triedAt = c.p.server.triedAt.Add(-2 * offNetRetry)
	if !c.p.server.restartedAt.IsZero() { // the zero time moved is not zero
		c.p.server.restartedAt = c.p.server.restartedAt.Add(-2 * offNetRetry)
	}
	c.p.server.mu.Unlock()
	c.p.wifi.reconnect(ctx, entries(t, c.p))
	if c.stops.Load() != 1 || c.starts.Load() != 1 {
		t.Errorf("stops %d, starts %d, want one each", c.stops.Load(), c.starts.Load())
	}
	h := c.p.CheckHost()
	if h.Missing != hostADBNoNetwork || !strings.Contains(h.Detail, "after Pinky restarted it") {
		t.Errorf("CheckHost = %+v", h)
	}
}

// TestReconnectOthersServerCutOff: a server another program started that
// a phone or another program uses is left running; CheckHost says what to
// do, the phone is tried again at the next pass rather than held back, and
// once a server reaches it the report goes.
func TestReconnectOthersServerCutOff(t *testing.T) {
	c := newCutOffFake(t, false)
	ctx := context.Background()
	if _, connected := c.p.wifi.reconnect(ctx, entries(t, c.p)); connected {
		t.Fatal("connected through a server that cannot reach the network")
	}
	if c.stops.Load() != 1 || c.idleStops.Load() != 1 || c.starts.Load() != 0 || c.kills.Load() != 0 {
		t.Errorf("stops %d, idle stops %d, starts %d, kills %d", c.stops.Load(), c.idleStops.Load(), c.starts.Load(), c.kills.Load())
	}
	if !c.logged("another program started it, and Pinky leaves it running") {
		t.Error("the log does not say why Pinky leaves the server running")
	}
	h := c.p.CheckHost()
	if h.Missing != hostADBNoNetwork || !strings.Contains(h.Detail, "Pinky did not start this one") || !strings.Contains(h.Detail, "192.168.1.42:41000") {
		t.Errorf("CheckHost = %+v", h)
	}
	if c.p.wifi.holdBack(guidPixel, "192.168.1.42:41000") {
		t.Error("the phone is held back for the server's failure")
	}
	// The next pass tries the phone, and asks about the server no more.
	c.p.wifi.reconnect(ctx, entries(t, c.p))
	if _, connects := c.f.counts(); len(connects) != 2 || c.stops.Load() != 1 {
		t.Errorf("second pass: connects %q, stops %d", connects, c.stops.Load())
	}
	// The person stopped that server, and the one that came reaches it.
	c.f.set(func(f *fakeADB) { f.noRoute = false })
	if _, connected := c.p.wifi.reconnect(ctx, entries(t, c.p)); !connected {
		t.Error("not connected once the server reaches the phone")
	}
	if h := c.p.CheckHost(); h.Missing != "" {
		t.Errorf("CheckHost after the phone connected = %+v", h)
	}
}

// TestReconnectNoRouteForPinkyToo: no route for the server and for Pinky
// is the network's, not the server's: the phone is held back as before,
// and the server is left alone.
func TestReconnectNoRouteForPinkyToo(t *testing.T) {
	c := newCutOffFake(t, true)
	c.p.dial = func(ctx context.Context, addr string) error { return errors.New("connect: no route to host") }
	c.p.wifi.reconnect(context.Background(), entries(t, c.p))
	if c.stops.Load() != 0 || c.starts.Load() != 0 {
		t.Errorf("stops %d, starts %d", c.stops.Load(), c.starts.Load())
	}
	if !c.p.wifi.holdBack(guidPixel, "192.168.1.42:41000") {
		t.Error("the phone is not held back")
	}
	if h := c.p.CheckHost(); h.Missing != "" {
		t.Errorf("CheckHost = %+v", h)
	}
}

// TestPairServerCutOff: pairing through a server that cannot reach the
// network fails with "Unable to start pairing client" while Pinky reaches
// the address: Pinky's own server is restarted and pairs, and another
// program's gives driver.ErrPairNoNetwork, not "nothing at that address".
func TestPairServerCutOff(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, own := range []bool{true, false} {
		c := newCutOffFake(t, own)
		c.f.set(func(f *fakeADB) {
			f.code = "482913"
			f.guid = guidPixel
			f.autoSerial = guidPixel + connectSuffix
		})
		_, err := c.p.PairWithCode(ctx, "192.168.1.42:37123", "482913")
		switch {
		case own && err != nil:
			t.Errorf("own server: %v", err)
		case !own && (!errors.Is(err, driver.ErrPairNoNetwork) || errors.Is(err, driver.ErrPairNotListening)):
			t.Errorf("another's server: %v", err)
		}
		c.f.mu.Lock()
		pairs := c.f.pairs
		c.f.mu.Unlock()
		if want := map[bool]int{true: 2, false: 1}[own]; pairs != want {
			t.Errorf("own %v: %d pairings, want %d", own, pairs, want)
		}
	}
}

// TestPairRefusedNotCutOff: "Unable to start pairing client" with nothing
// listening at the address for Pinky either is the phone's, as before.
func TestPairRefusedNotCutOff(t *testing.T) {
	c := newCutOffFake(t, true)
	c.p.dial = func(ctx context.Context, addr string) error { return errors.New("connect: connection refused") }
	c.f.set(func(f *fakeADB) { f.code = "482913" })
	_, err := c.p.PairWithCode(context.Background(), "192.168.1.42:37123", "482913")
	if !errors.Is(err, driver.ErrPairNotListening) || c.stops.Load() != 0 {
		t.Errorf("PairWithCode = %v, stops %d", err, c.stops.Load())
	}
}

// TestReconnectFailsAfterRestart: a phone that the new server could not
// connect right after the restart is not held back for it: the next pass
// tries again.
func TestReconnectFailsAfterRestart(t *testing.T) {
	c := newCutOffFake(t, true)
	c.p.cfg.StopServer = func(ctx context.Context) error {
		c.stops.Add(1)
		c.f.set(func(f *fakeADB) { f.noRoute, f.connectOK = false, map[string]bool{} })
		return nil
	}
	ctx := context.Background()
	if _, connected := c.p.wifi.reconnect(ctx, entries(t, c.p)); connected {
		t.Fatal("connected")
	}
	if c.p.wifi.holdBack(guidPixel, "192.168.1.42:41000") {
		t.Error("the phone is held back for the new server's first failure")
	}
	c.f.set(func(f *fakeADB) { f.connectOK = nil })
	if _, connected := c.p.wifi.reconnect(ctx, entries(t, c.p)); !connected {
		t.Error("not connected at the next pass")
	}
	if c.stops.Load() != 1 {
		t.Errorf("stops %d", c.stops.Load())
	}
}

// TestConnectAddrServerCutOff: connecting at an address (Add phone's
// connect step, and the reconnects of phones on adb tcpip's port or
// Tailscale, netLink) through a server cut off from the network restarts
// Pinky's own and connects, and with another program's fails with
// driver.ErrPairNoNetwork.
func TestConnectAddrServerCutOff(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, own := range []bool{true, false} {
		c := newCutOffFake(t, own)
		_, err := c.p.ConnectWiFi(ctx, "192.168.1.42:41000")
		if own != (err == nil) || (!own && !errors.Is(err, driver.ErrPairNoNetwork)) {
			t.Errorf("own %v: ConnectWiFi = %v", own, err)
		}
		c2 := newCutOffFake(t, own)
		c2.p.link.probe = func(context.Context, string) error { return nil } // something listens there
		err = c2.p.link.connect(ctx, "192.168.1.42:5555")
		if own != (err == nil) || (!own && !errors.Is(err, driver.ErrPairNoNetwork)) {
			t.Errorf("own %v: netLink.connect = %v", own, err)
		}
	}
}

// TestNoHoldBackDuringRestart: a phone whose connection fails while Pinky
// restarts the server (it went away, or answers again only just), as when
// netLink or a pairing set the restart off, is not taken for one that
// crashed the server: it is tried again at the next pass.
func TestNoHoldBackDuringRestart(t *testing.T) {
	c := newCutOffFake(t, true)
	c.f.set(func(f *fakeADB) { f.noRoute, f.quitOnConnect = false, true })
	if c.p.server.tryRestart(time.Now()) != restartNow {
		t.Fatal("no restart")
	}
	c.p.wifi.reconnect(context.Background(), entries(t, c.p))
	if c.p.wifi.holdBack(guidPixel, "192.168.1.42:41000") {
		t.Error("the phone is held back while Pinky restarts the server")
	}
	c.p.server.restarted(time.Now(), true, true, nil)
	if !c.p.server.justRestarted(time.Now()) || c.p.server.justRestarted(time.Now().Add(restartGrace)) {
		t.Error("restartGrace")
	}
}

// TestCutOffOnlyLocalMac: a server on another computer, or a computer
// other than a Mac, is never taken for one cut off from the network, and a
// server on another computer is never Pinky's to stop.
func TestCutOffOnlyLocalMac(t *testing.T) {
	c := newCutOffFake(t, true)
	ctx := context.Background()
	noRoute := errors.New("adb: connect 192.168.1.42:41000: failed to connect to '192.168.1.42:41000': No route to host")
	if !c.p.serverCutOff(ctx, "192.168.1.42:41000", noRoute) {
		t.Fatal("not cut off")
	}
	local := c.p.cfg.Client
	c.p.cfg.Client = &adb.Client{Addr: "10.0.0.2:5037"}
	if c.p.serverCutOff(ctx, "192.168.1.42:41000", noRoute) {
		t.Error("a server on another computer is taken for one cut off")
	}
	if _, ok := c.p.cfg.Client.OwnServer(); ok {
		t.Error("a server on another computer is Pinky's")
	}
	c.p.cfg.Client = local
	cutOffChecks = false
	if c.p.serverCutOff(ctx, "192.168.1.42:41000", noRoute) {
		t.Error("cut off with cutOffChecks off")
	}
	if c.dials.Load() != 1 {
		t.Errorf("Pinky dialed %d times, want once", c.dials.Load())
	}
}

// TestPairWaitsForRestart: a pairing that finds the server cut off while a
// restart is under way (the reconnector set it off) waits for it and pairs
// through the new server, rather than telling the person to stop it.
func TestPairWaitsForRestart(t *testing.T) {
	c := newCutOffFake(t, true)
	c.f.set(func(f *fakeADB) {
		f.code = "482913"
		f.guid = guidPixel
		f.autoSerial = guidPixel + connectSuffix
	})
	entered, release := make(chan struct{}), make(chan struct{})
	c.p.cfg.StopServer = func(ctx context.Context) error {
		c.stops.Add(1)
		close(entered)
		<-release
		c.f.set(func(f *fakeADB) { f.noRoute = false })
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { c.p.wifi.reconnect(ctx, entries(t, c.p)); close(done) }()
	<-entered
	go func() { time.Sleep(200 * time.Millisecond); close(release) }()
	if _, err := c.p.PairWithCode(ctx, "192.168.1.42:37123", "482913"); err != nil {
		t.Errorf("PairWithCode during a restart: %v", err)
	}
	<-done
	if c.stops.Load() != 1 {
		t.Errorf("stops %d", c.stops.Load())
	}
}

// TestConnectWiFiAfterRestart: Add phone's connect step forgives the new
// server's first failed handshake, and reports one that still cannot reach
// the network after the restart.
func TestConnectWiFiAfterRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := newCutOffFake(t, true)
	c.p.cfg.StopServer = func(ctx context.Context) error {
		c.f.set(func(f *fakeADB) { f.noRoute, f.failConnects = false, 1 })
		return nil
	}
	if _, err := c.p.ConnectWiFi(ctx, "192.168.1.42:41000"); err != nil {
		t.Errorf("ConnectWiFi after the first handshake failed: %v", err)
	}
	if _, connects := c.f.counts(); len(connects) != 3 {
		t.Errorf("connects %q, want the cut-off one, the failed one and the one that worked", connects)
	}

	c = newCutOffFake(t, true)
	c.p.cfg.StopServer = func(ctx context.Context) error { return nil } // still cut off
	if _, err := c.p.ConnectWiFi(ctx, "192.168.1.42:41000"); !errors.Is(err, driver.ErrPairNoNetwork) {
		t.Errorf("ConnectWiFi through a new server still cut off: %v", err)
	}
	if h := c.p.CheckHost(); h.Missing != hostADBNoNetwork || !strings.Contains(h.Detail, "after Pinky restarted it") {
		t.Errorf("CheckHost = %+v", h)
	}
}

// TestReconnectOthersIdleServerCutOff: a server another program started
// that no phone and no other program uses, as one a program that quit
// left behind (Pinky found one on 2026-12-06, after it had not run for two
// days), is stopped like Pinky's own (StopIdleServer); Pinky starts its own
// and connects the phone through it, and says so in its log. Once per run:
// a server cut off again after that is left to the person, so that Pinky
// does not take turns with a program that starts its own each time.
func TestReconnectOthersIdleServerCutOff(t *testing.T) {
	c := newCutOffFake(t, false)
	c.idle.Store(true)
	ctx := context.Background()
	away, connected := c.p.wifi.reconnect(ctx, entries(t, c.p))
	if !connected || away {
		t.Errorf("reconnect = away %v, connected %v", away, connected)
	}
	if c.stops.Load() != 1 || c.idleStops.Load() != 1 || c.starts.Load() != 1 || c.kills.Load() != 0 {
		t.Errorf("stops %d, idle stops %d, starts %d, kills %d", c.stops.Load(), c.idleStops.Load(), c.starts.Load(), c.kills.Load())
	}
	if !c.logged("another program started it, and no phone and no other program used it, so Pinky stopped it") {
		t.Error("the log does not say Pinky stopped another program's server")
	}
	if h := c.p.CheckHost(); h.Missing != "" {
		t.Errorf("CheckHost = %+v", h)
	}
	if c.p.wifi.holdBack(guidPixel, "192.168.1.42:41000") {
		t.Error("the phone is held back for the server's failure")
	}

	c.f.set(func(f *fakeADB) { f.noRoute, f.devices = true, nil })
	c.p.server.mu.Lock()
	c.p.server.triedAt = c.p.server.triedAt.Add(-2 * offNetRetry)
	if !c.p.server.restartedAt.IsZero() { // the zero time moved is not zero
		c.p.server.restartedAt = c.p.server.restartedAt.Add(-2 * offNetRetry)
	}
	c.p.server.mu.Unlock()
	if _, connected := c.p.wifi.reconnect(ctx, entries(t, c.p)); connected {
		t.Fatal("connected through a server that cannot reach the network")
	}
	if c.stops.Load() != 1 || c.idleStops.Load() != 1 || c.starts.Load() != 1 {
		t.Errorf("cut off again: stops %d, idle stops %d, starts %d", c.stops.Load(), c.idleStops.Load(), c.starts.Load())
	}
	// The server that runs now is the one Pinky started.
	if h := c.p.CheckHost(); h.Missing != hostADBNoNetwork || !strings.Contains(h.Detail, "after Pinky restarted it") {
		t.Errorf("CheckHost once cut off again = %+v", h)
	}
}

// TestReconnectOthersServerIdleLater: another program's server in use is
// looked at again after offNetRetry, not before, and stopped then once
// nothing uses it any more; the phones it could not reach on adb tcpip's
// port are tried again at once through Pinky's.
func TestReconnectOthersServerIdleLater(t *testing.T) {
	c := newCutOffFake(t, false)
	ctx := context.Background()
	cutOffLink(t, c)
	c.p.wifi.reconnect(ctx, entries(t, c.p))
	c.p.link.reconnect(ctx, c.p.net.list(), entries(t, c.p))
	if !c.p.link.holdBack("192.168.1.50:5555") {
		t.Fatal("the phone on adb tcpip's port is not waiting for its next try")
	}
	c.idle.Store(true) // the program quit
	if _, connected := c.p.wifi.reconnect(ctx, entries(t, c.p)); connected || c.idleStops.Load() != 1 {
		t.Fatalf("within offNetRetry: connected %v, idle stops %d", connected, c.idleStops.Load())
	}
	c.p.server.mu.Lock()
	c.p.server.triedAt = c.p.server.triedAt.Add(-offNetRetry)
	c.p.server.mu.Unlock()
	if _, connected := c.p.wifi.reconnect(ctx, entries(t, c.p)); !connected {
		t.Error("not connected once the server nothing used was restarted")
	}
	if c.idleStops.Load() != 2 || c.starts.Load() != 1 {
		t.Errorf("idle stops %d, starts %d", c.idleStops.Load(), c.starts.Load())
	}
	if c.p.link.holdBack("192.168.1.50:5555") {
		t.Error("after the restart, the phone on adb tcpip's port waits for its next try")
	}
}

// TestListCutOffPhone: a paired phone that the adb server, another
// program's in use, cannot reach while Pinky can is listed offline with
// why (driver.SetupServerNoNetwork), whether adb lists a connection of it
// or nothing at all (the Mi 10 Pro on 2026-12-06 was not listed); once a
// server reaches it, it is online. A device paired with the server that
// Pinky never connected is not listed.
func TestListCutOffPhone(t *testing.T) {
	c := newCutOffFake(t, false)
	ctx := context.Background()
	const guidNew = "adb-NEW4567-q1w2e3"
	id := guidSerial(guidPixel)
	// Pinky connected the Pixel before (without VerifyWiFi, the address it
	// kept says so), and never the other device.
	if err := c.p.net.setPairedAddr(guidPixel, "192.168.1.42:41000"); err != nil {
		t.Fatal(err)
	}
	c.f.set(func(f *fakeADB) {
		f.known = append(f.known, guidNew)
		f.own = append(f.own, guidNew+"\t_adb-tls-connect._tcp\t192.168.1.43:42000")
	})
	c.p.wifi.reconnect(ctx, entries(t, c.p))
	if got := c.p.wifi.cutOffPhones(); !slices.Equal(got, []string{guidNew, guidPixel}) {
		t.Fatalf("cutOffPhones = %q", got)
	}
	check := func(what string, infos []driver.Info) {
		t.Helper()
		var got []driver.Info
		for _, in := range infos {
			if in.ID == id {
				got = append(got, in)
			}
		}
		if len(got) != 1 || got[0].State != driver.StateOffline || got[0].Setup != driver.SetupServerNoNetwork ||
			!strings.Contains(got[0].Detail, "another program started it") || got[0].Platform != driver.Android {
			t.Errorf("%s: %+v", what, infos)
		}
		if slices.ContainsFunc(infos, func(in driver.Info) bool { return in.ID == guidSerial(guidNew) }) {
			t.Errorf("%s: a device Pinky never connected is listed: %+v", what, infos)
		}
	}
	infos, err := c.p.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	check("nothing in adb", infos)
	c.f.set(func(f *fakeADB) { f.devices = []string{"192.168.1.42:41000\toffline transport_id:3"} })
	infos, _ = c.p.List(ctx)
	check("offline in adb", infos)

	c.f.set(func(f *fakeADB) {
		f.noRoute, f.devices = false, nil
		// The phone hides its serial from the shell: its connection at an
		// address takes the serial in its guid (Provider.phoneID).
		f.props = map[string]string{"192.168.1.42:41000": pixelProps + "pinky-aid=5f3c2b1a0e9d8c7b\n"}
	})
	if _, connected := c.p.wifi.reconnect(ctx, entries(t, c.p)); !connected {
		t.Fatal("not connected once the server reaches the network")
	}
	infos, _ = c.p.List(ctx)
	if i := slices.IndexFunc(infos, func(in driver.Info) bool { return in.ID == id }); i < 0 || infos[i].State != driver.StateOnline || infos[i].Setup != "" {
		t.Errorf("back: %+v", infos)
	}
	if slices.ContainsFunc(infos, func(in driver.Info) bool { return in.Setup == driver.SetupServerNoNetwork }) {
		t.Errorf("back: still cut off: %+v", infos)
	}
}

// cutOffLink has the fake's netLink find something listening at every
// address, search for a phone that moved only briefly, and run no passes
// of its own.
func cutOffLink(t *testing.T, c *cutOffFake) {
	t.Helper()
	old := netLook
	netLook = 50 * time.Millisecond
	t.Cleanup(func() { netLook = old })
	c.p.link.probe = func(context.Context, string) error { return nil }
	c.p.link.mu.Lock()
	c.p.link.running = true
	c.p.link.mu.Unlock()
	if err := c.p.net.update("PIXEL7XYZ", func(n *netPhone) { n.Name, n.LAN = "Pixel 7", "192.168.1.50" }); err != nil {
		t.Fatal(err)
	}
}

// TestNetPhoneServerNoNetwork: a phone on adb tcpip's port (Wi-Fi without
// Wireless debugging) that the adb server, another program's in use,
// cannot reach while Pinky can is listed offline with that reason, not as
// away from the network (the Pixel on 2026-12-06 said "Not on this network
// now"); once the server that answers is another, the usual reason again.
func TestNetPhoneServerNoNetwork(t *testing.T) {
	c := newCutOffFake(t, false)
	ctx := context.Background()
	cutOffLink(t, c)
	c.f.set(func(f *fakeADB) { f.known = nil }) // no phone on Wireless debugging
	c.p.link.reconnect(ctx, c.p.net.list(), entries(t, c.p))
	infos, err := c.p.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 || infos[0].ID != "PIXEL7XYZ" || infos[0].State != driver.StateOffline ||
		infos[0].Setup != driver.SetupServerNoNetwork || !strings.Contains(infos[0].Detail, "another program started it") {
		t.Fatalf("cut off: %+v", infos)
	}
	if h := c.p.CheckHost(); h.Missing != hostADBNoNetwork {
		t.Errorf("CheckHost = %+v", h)
	}
	c.p.server.reached()
	infos, _ = c.p.List(ctx)
	if len(infos) != 1 || infos[0].Setup != driver.SetupNetworkAway {
		t.Errorf("after the server reached the network: %+v", infos)
	}
}

// TestRestartServer: the person restarts the adb server, another
// program's in use that cannot reach the network, from a phone's page:
// Pinky stops it whoever uses it (KillServer), starts its own, and has the
// phones the old one could not reach tried again at once through the new
// one, on Wireless debugging and on adb tcpip's port. Unlike the driver's
// own restart, the person's may come again in the same run.
func TestRestartServer(t *testing.T) {
	c := newCutOffFake(t, false)
	ctx := context.Background()
	cutOffLink(t, c)
	const lan = "192.168.1.50:5555"
	c.p.wifi.reconnect(ctx, entries(t, c.p))
	c.p.link.reconnect(ctx, c.p.net.list(), entries(t, c.p))
	if !c.p.link.holdBack(lan) {
		t.Fatal("the phone on adb tcpip's port is not waiting for its next try")
	}
	c.p.wifi.mu.Lock()
	c.p.wifi.next, c.p.wifi.wait = time.Now().Add(time.Hour), reconnectMax
	c.p.wifi.mu.Unlock()
	c.p.link.mu.Lock()
	c.p.link.next = time.Now().Add(time.Hour)
	c.p.link.mu.Unlock()

	if err := c.p.RestartServer(ctx); err != nil {
		t.Fatalf("RestartServer: %v", err)
	}
	if c.kills.Load() != 1 || c.starts.Load() != 1 || c.idleStops.Load() != 1 {
		t.Errorf("kills %d, starts %d, idle stops %d", c.kills.Load(), c.starts.Load(), c.idleStops.Load())
	}
	if h := c.p.CheckHost(); h.Missing != "" {
		t.Errorf("CheckHost after the restart = %+v", h)
	}
	c.p.wifi.mu.Lock()
	wifiNext, wifiWait := c.p.wifi.next, c.p.wifi.wait
	c.p.wifi.mu.Unlock()
	c.p.link.mu.Lock()
	linkNext := c.p.link.next
	c.p.link.mu.Unlock()
	if !wifiNext.IsZero() || wifiWait != 0 || !linkNext.IsZero() || c.p.link.holdBack(lan) {
		t.Errorf("not tried again at once: reconnector next %v wait %v, netLink next %v, held back %v",
			wifiNext, wifiWait, linkNext, c.p.link.holdBack(lan))
	}
	if _, connected := c.p.wifi.reconnect(ctx, entries(t, c.p)); !connected {
		t.Error("the paired phone did not connect through the new server")
	}
	if missing := c.p.link.reconnect(ctx, c.p.net.list(), entries(t, c.p)); missing {
		t.Error("the phone on adb tcpip's port did not connect through the new server")
	}

	c.f.set(func(f *fakeADB) { f.noRoute = true })
	if err := c.p.RestartServer(ctx); err != nil || c.kills.Load() != 2 || c.starts.Load() != 2 {
		t.Errorf("RestartServer again: %v, kills %d, starts %d", err, c.kills.Load(), c.starts.Load())
	}
}

// TestRestartServerFails: a restart the person asked for that cannot stop
// the server, or start Pinky's, says why and leaves List free to start one
// again; one asked for while a restart is under way waits for it; and with
// no server Pinky can start, as one on another computer, there is none to
// ask for (driver.ErrUnsupported).
func TestRestartServerFails(t *testing.T) {
	c := newCutOffFake(t, false)
	// Bounded, so that a restart left holding List's starts fails here
	// instead of waiting for the test's timeout.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	held := func() bool {
		c.p.server.mu.Lock()
		defer c.p.server.mu.Unlock()
		return c.p.server.starting || c.p.server.stopping
	}
	c.p.cfg.KillServer = func(ctx context.Context) error { return errors.New("adb kill-server: permission denied") }
	if err := c.p.RestartServer(ctx); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("RestartServer when stopping fails: %v", err)
	}
	if held() || c.starts.Load() != 0 {
		t.Errorf("after stopping failed: List's starts held off %v, starts %d", held(), c.starts.Load())
	}

	c.p.cfg.KillServer = func(ctx context.Context) error { c.kills.Add(1); return nil }
	c.p.cfg.StartServer = func(ctx context.Context) error { return errors.New("exec: adb: not found") }
	if err := c.p.RestartServer(ctx); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("RestartServer when starting fails: %v", err)
	}
	if held() {
		t.Error("after starting failed, List's starts are held off")
	}

	c.p.server.mu.Lock()
	c.p.server.starting = true
	c.p.server.mu.Unlock()
	short, stop := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stop()
	kills := c.kills.Load()
	if err := c.p.RestartServer(short); !errors.Is(err, context.DeadlineExceeded) || c.kills.Load() != kills {
		t.Errorf("RestartServer during a start: %v, kills %d", err, c.kills.Load()-kills)
	}
	c.p.server.mu.Lock()
	c.p.server.starting = false
	c.p.server.mu.Unlock()

	c.p.cfg.StartServer = nil
	if err := c.p.RestartServer(ctx); !errors.Is(err, driver.ErrUnsupported) {
		t.Errorf("RestartServer without StartServer: %v", err)
	}
	c.p.cfg.StartServer = func(ctx context.Context) error { return nil }
	c.p.cfg.Client = &adb.Client{Addr: "10.0.0.2:5037"}
	if err := c.p.RestartServer(ctx); !errors.Is(err, driver.ErrUnsupported) {
		t.Errorf("RestartServer with a server on another computer: %v", err)
	}
	if c.kills.Load() != kills {
		t.Errorf("stopped a server it may not: kills %d", c.kills.Load()-kills)
	}
}
