package gateway

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/demo"
	"github.com/DIYgod/pinky/internal/driver"
)

// checkerDev is a demo phone that runs a checkup of its own.
type checkerDev struct {
	*demo.Device
	cu driver.Checkup
}

func (c *checkerDev) Checkup(context.Context) (driver.Checkup, error) { return c.cu, nil }

type checkerProvider struct {
	*demo.Provider
	x driver.Device
}

func (p checkerProvider) Open(context.Context, string) (driver.Device, error) { return p.x, nil }

// hostProvider is a provider whose computer lacks something.
type hostProvider struct {
	listedProvider
	host driver.HostCheck
}

func (p hostProvider) CheckHost() driver.HostCheck { return p.host }

func TestCheckupHost(t *testing.T) {
	info := driver.Info{ID: "x", Platform: driver.Android, Name: "Phone", Connection: "usb", State: driver.StateUnauthorized}
	g := checkupGateway(t, hostProvider{listedProvider{info}, driver.HostCheck{Missing: "adb_restarts", Detail: "replaced 3 times"}})
	deadline := time.Now().Add(2 * time.Second)
	for len(g.Devices()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	v, err := g.Checkup(context.Background(), "x")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Checks) != 3 || v.Checks[0].ID != driver.CheckHost || v.Checks[0].Fix != "adb_restarts" ||
		v.Checks[0].Status != driver.CheckFail || v.Checks[0].Detail != "replaced 3 times" {
		t.Errorf("checks = %+v", v.Checks)
	}
}

// listedProvider lists one phone in a fixed state and opens nothing.
type listedProvider struct{ info driver.Info }

func (p listedProvider) Platform() driver.Platform { return p.info.Platform }
func (p listedProvider) List(context.Context) ([]driver.Info, error) {
	return []driver.Info{p.info}, nil
}
func (p listedProvider) Open(context.Context, string) (driver.Device, error) {
	return nil, driver.ErrOffline
}

func checkupGateway(t *testing.T, p driver.Provider) *Gateway {
	t.Helper()
	g, err := New(Options{Providers: []driver.Provider{p}, TrustNewAgents: true, Policy: testPolicy(t),
		DiscoverEvery: 20 * time.Millisecond, NoScreenshots: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })
	return g
}

func checkByID(v CheckupView, id string) (driver.Check, bool) {
	for _, c := range v.Checks {
		if c.ID == id {
			return c, true
		}
	}
	return driver.Check{}, false
}

func TestCheckupOnlinePhone(t *testing.T) {
	dev := demo.NewDevice("mi", "Mi 10 Pro", driver.Android)
	x := &checkerDev{Device: dev, cu: driver.Checkup{Family: "xiaomi", System: "HyperOS 2.0", Checks: []driver.Check{
		{ID: driver.CheckInput, Status: driver.CheckFail, Fix: driver.FixInputPermission, Detail: "INJECT_EVENTS"},
	}}}
	g := checkupGateway(t, checkerProvider{demo.NewProvider(driver.Android, dev), x})
	waitOnline(t, g, "mi")
	v, err := g.Checkup(context.Background(), "mi")
	if err != nil {
		t.Fatal(err)
	}
	if v.Family != "xiaomi" || v.System != "HyperOS 2.0" || v.Platform != driver.Android || v.At.IsZero() {
		t.Errorf("view = %+v", v)
	}
	if len(v.Checks) != 3 || v.Checks[0].ID != driver.CheckConnection || v.Checks[1].ID != driver.CheckAuthorized {
		t.Fatalf("checks = %+v", v.Checks)
	}
	if c := v.Checks[0]; c.Status != driver.CheckPass || c.Detail != "usb" {
		t.Errorf("connection = %+v", c)
	}
	if c, _ := checkByID(v, driver.CheckInput); c.Status != driver.CheckFail || c.Fix != driver.FixInputPermission {
		t.Errorf("input = %+v", c)
	}
	if _, err := g.Checkup(context.Background(), "nope"); !errors.Is(err, ErrUnknownDevice) {
		t.Errorf("unknown phone: %v", err)
	}
}

func TestCheckupWithoutChecker(t *testing.T) {
	// The demo's iPhones run no checkup of their own.
	dev := demo.NewDevice("iphone", "iPhone 17", driver.IOS)
	g := checkupGateway(t, demo.NewProvider(driver.IOS, dev))
	waitOnline(t, g, "iphone")
	v, err := g.Checkup(context.Background(), "iphone")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Checks) != 2 || v.Family != "" {
		t.Errorf("a driver without checks of its own: %+v", v)
	}
}

func TestConnectionChecksSetup(t *testing.T) {
	for _, c := range []struct {
		info driver.Info
		fix  string
	}{
		{driver.Info{State: driver.StateUnauthorized, Setup: driver.SetupTrust}, driver.SetupTrust},
		{driver.Info{State: driver.StateUnauthorized}, driver.FixAuthorize},
		{driver.Info{State: driver.StateNeedsSetup, Setup: driver.SetupDeveloperMode}, driver.SetupDeveloperMode},
		{driver.Info{State: driver.StateNeedsSetup, Setup: driver.SetupUSBDriver}, driver.FixUSBDriver},
		{driver.Info{State: driver.StateNeedsSetup}, ""},
	} {
		auth := ConnectionChecks(c.info)[1]
		if auth.Status != driver.CheckFail || auth.Fix != c.fix {
			t.Errorf("%+v: %+v, want the fix %q", c.info, auth, c.fix)
		}
	}
}

func TestCheckupPhoneNotOnline(t *testing.T) {
	for _, c := range []struct {
		state        driver.State
		conn, auth   driver.CheckStatus
		connFix, fix string
	}{
		{driver.StateUnauthorized, driver.CheckPass, driver.CheckFail, "", driver.FixAuthorize},
		{driver.StateNeedsSetup, driver.CheckPass, driver.CheckFail, "", ""},
		{driver.StateOffline, driver.CheckFail, driver.CheckSkip, driver.FixReconnect, ""},
	} {
		info := driver.Info{ID: "x", Platform: driver.Android, Name: "Phone", Connection: "usb", State: c.state, Detail: "what the driver says"}
		g := checkupGateway(t, listedProvider{info})
		deadline := time.Now().Add(2 * time.Second)
		for len(g.Devices()) == 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		v, err := g.Checkup(context.Background(), "x")
		if err != nil {
			t.Fatalf("%s: %v", c.state, err)
		}
		if len(v.Checks) != 2 {
			t.Fatalf("%s: checks = %+v", c.state, v.Checks)
		}
		conn, auth := v.Checks[0], v.Checks[1]
		if conn.Status != c.conn || conn.Fix != c.connFix || auth.Status != c.auth || auth.Fix != c.fix {
			t.Errorf("%s: connection %+v, authorized %+v", c.state, conn, auth)
		}
		if c.state != driver.StateOffline && auth.Detail != "what the driver says" {
			t.Errorf("%s: the driver's words are lost: %+v", c.state, auth)
		}
	}
}

// waitOnline waits until the gateway has the phone open.
func waitOnline(t *testing.T, g *Gateway, id string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, d := range g.Devices() {
			if d.Info.ID == id && d.Info.State == driver.StateOnline && d.Status != DeviceOffline {
				if dd, err := g.device(id); err == nil && g.driverOf(dd) != nil {
					return
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s never came online", id)
}

// TestWiFiCheck: an iPhone's checkup says where its Wi-Fi connection
// stands, from what the provider knows; other phones get no such item.
func TestWiFiCheck(t *testing.T) {
	ios := func(conn string, w driver.WiFiConnection) driver.Info {
		return driver.Info{Platform: driver.IOS, Connection: conn, WiFi: w}
	}
	for _, c := range []struct {
		name   string
		info   driver.Info
		ok     bool
		status driver.CheckStatus
		fix    string
	}{
		{"an Android phone", driver.Info{Platform: driver.Android, Connection: "usb"}, false, "", ""},
		{"over Wi-Fi", ios("wifi", driver.WiFiConnection{Connections: driver.WiFiConnectionsOn, Seen: true}), true, driver.CheckPass, ""},
		{"on the cable, seen on Wi-Fi too", ios("usb", driver.WiFiConnection{Connections: driver.WiFiConnectionsTurnedOn, Seen: true}), true, driver.CheckPass, ""},
		{"on, not seen", ios("usb", driver.WiFiConnection{Connections: driver.WiFiConnectionsTurnedOn}), true, driver.CheckWarn, driver.FixSameNetwork},
		{"turning on failed", ios("usb", driver.WiFiConnection{Connections: driver.WiFiConnectionsFailed, Detail: "no answer"}), true, driver.CheckFail, driver.FixReconnect},
		{"Pinky's switch off", ios("usb", driver.WiFiConnection{Connections: driver.WiFiConnectionsOff}), true, driver.CheckSkip, driver.FixWiFiSetting},
		{"not trusted yet", ios("usb", driver.WiFiConnection{Connections: driver.WiFiConnectionsUnknown}), true, driver.CheckSkip, ""},
	} {
		got, ok := WiFiCheck(c.info)
		if ok != c.ok || got.Status != c.status || got.Fix != c.fix || (ok && got.ID != driver.CheckWiFi) {
			t.Errorf("%s: %+v, %v; want %s %q", c.name, got, ok, c.status, c.fix)
		}
	}
}

// TestNotSeenOnWiFiStatus: an iPhone unplugged a moment ago that is not seen
// on Wi-Fi says so on its status line, unless a task waits for it.
func TestNotSeenOnWiFiStatus(t *testing.T) {
	g := &Gateway{}
	d := &device{info: driver.Info{Platform: driver.IOS, State: driver.StateOffline, Setup: driver.SetupNotOnWiFi, Detail: "Not seen on Wi-Fi"}}
	if st, line := g.statusLocked(d, nil); st != DeviceOffline || line != "Not seen on Wi-Fi" {
		t.Fatalf("status %q %q", st, line)
	}
}

// openFailProvider lists a phone online that it cannot open, and says why
// (driver.OpenChecker). The gateway compares providers, so it is used by
// pointer.
type openFailProvider struct {
	listedProvider
	checks []driver.Check
}

func (p *openFailProvider) OpenChecks(id string) []driver.Check {
	if id != p.info.ID {
		return nil
	}
	return p.checks
}

// A phone listed online that did not open is offline, unless its provider
// says why the open failed: then it is connected and allows this computer,
// and the provider's items say what fails.
func TestCheckupOpenFailed(t *testing.T) {
	info := driver.Info{ID: "duo", Platform: driver.IOS, Name: "iPhone", Connection: "usb", State: driver.StateOnline}
	screen := driver.Check{ID: driver.CheckScreen, Status: driver.CheckFail, Fix: driver.FixRestart, Detail: "no live picture from the phone"}
	for _, c := range []struct {
		name   string
		checks []driver.Check
		want   []driver.CheckStatus
	}{
		{"said why", []driver.Check{screen}, []driver.CheckStatus{driver.CheckPass, driver.CheckPass, driver.CheckFail}},
		{"said nothing", nil, []driver.CheckStatus{driver.CheckFail, driver.CheckSkip}},
	} {
		g := checkupGateway(t, &openFailProvider{listedProvider{info}, c.checks})
		deadline := time.Now().Add(2 * time.Second)
		for len(g.Devices()) == 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		v, err := g.Checkup(context.Background(), "duo")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(v.Checks) != len(c.want) {
			t.Fatalf("%s: checks = %+v", c.name, v.Checks)
		}
		for i, s := range c.want {
			if v.Checks[i].Status != s {
				t.Errorf("%s: check %d = %+v, want %s", c.name, i, v.Checks[i], s)
			}
		}
		if len(c.checks) > 0 && v.Checks[2] != screen {
			t.Errorf("%s: screen = %+v", c.name, v.Checks[2])
		}
	}
}

// TestOfflineSaysWhy: an agent that asks for a phone while none is online
// hears which phones Pinky knows and what their status lines say, with what
// to do about one not seen on Wi-Fi or one the adb server cannot reach,
// and so does one that names the phone.
func TestOfflineSaysWhy(t *testing.T) {
	const notSeen = "keeps devices apart"
	for _, c := range []struct {
		name      string
		info      driver.Info
		want      []string
		wantNamed string
		explained bool
	}{
		{"not seen on Wi-Fi", driver.Info{ID: "phone", Platform: driver.IOS, Name: "Ada's iPhone", Connection: "wifi",
			State: driver.StateOffline, Setup: driver.SetupNotOnWiFi, Detail: "Not seen on Wi-Fi"},
			[]string{"Ada's iPhone (Not seen on Wi-Fi)"}, "Ada's iPhone is offline (Not seen on Wi-Fi).", true},
		{"a reason of its driver's", driver.Info{ID: "phone", Platform: driver.Android, Name: "Pixel 9", Connection: "wifi",
			State: driver.StateOffline, Setup: driver.SetupNetworkAway, Detail: "Not on this network now"},
			[]string{"Pixel 9 (Offline · Not on this network now)"}, "Pixel 9 is offline (Not on this network now).", false},
		{"the adb server cut off", driver.Info{ID: "phone", Platform: driver.Android, Name: "Pixel 9", Connection: "wifi",
			State: driver.StateOffline, Setup: driver.SetupServerNoNetwork, Detail: "The adb server cannot reach the phone on the network, though Pinky can: restart it from the phone's page in Pinky"},
			[]string{"Pixel 9 (adb server can't reach the network)", "though Pinky can: restart it from the phone's page in Pinky. Ask the person"},
			"Pixel 9 is offline (adb server can't reach the network). The adb server cannot reach the phone on the network, though Pinky can: restart it from the phone's page in Pinky.", false},
		{"no reason", driver.Info{ID: "phone", Platform: driver.IOS, Name: "Ada's iPhone", Connection: "usb", State: driver.StateOffline},
			[]string{"Ada's iPhone (Offline)"}, "Ada's iPhone is offline.", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := checkupGateway(t, listedProvider{c.info})
			waitIDs(t, g, "phone")
			s := g.OpenSession(agent)
			defer s.Close()
			res := s.Connect(context.Background(), ConnectRequest{Task: "Any phone"})
			mustError(t, res, ErrDeviceOffline, append(c.want, "No phone is connected to Pinky.", "Ask the person to connect one.")...)
			if got := strings.Contains(res.Message, notSeen); got != c.explained {
				t.Errorf("explained %v, want %v: %s", got, c.explained, res.Message)
			}
			res = s.Connect(context.Background(), ConnectRequest{Task: "That phone", Device: "phone"})
			mustError(t, res, ErrDeviceOffline, c.wantNamed)
			if got := strings.Contains(res.Message, notSeen); got != c.explained {
				t.Errorf("named: explained %v, want %v: %s", got, c.explained, res.Message)
			}
		})
	}

	// None known, or only one found on Wi-Fi that may be someone else's.
	const none = "No phone is connected to Pinky. Ask the person to connect one."
	found := DeviceView{Info: driver.Info{Name: "Someone's iPhone", Setup: driver.SetupConfirmWiFi}, Status: DeviceNeedsSetup, StatusLine: "Found on Wi-Fi"}
	for _, devs := range [][]DeviceView{nil, {found}} {
		if got := NoPhoneMessage(devs); got != none {
			t.Errorf("%d phones: %q", len(devs), got)
		}
	}
}
