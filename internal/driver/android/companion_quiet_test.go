package android

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/driver/android/companion"
	"github.com/DIYgod/pinky/internal/driver/android/companion/companiontest"
)

// quietPhone plays a phone with Pinky on the phone for the driver: its
// accessibility setting, its package manager, and the app's socket, which
// answers while the service is listed and drops every connection when it
// stops being listed, as the service does when it is turned off; the app
// then forgets on-phone mode too.
type quietPhone struct {
	t  *testing.T
	ln net.Listener

	mu        sync.Mutex
	setting   string // enabled_accessibility_services; "" with unset
	unset     bool
	app       companion.App
	installed bool
	code      int
	signer    string // the installed build's signer, as dumpsys shows it
	// printed is what dumpsys shows in signatures:[...] instead of signer,
	// as an Android preview did (issue #279); "" for signer.
	printed string
	// cert is the certificate of the installed build's APK, which Android
	// compares an update's with; nil for an APK without a v2 or v3
	// signature, and Android goes by signer then. apk is the APK, as pm
	// path, stat and dd read it; nil for one made from cert when read.
	cert, apk  []byte
	updates    int    // installs so far, which lastUpdateTime shows
	pathErr    string // what pm path fails with instead of listing the APK
	paths      int    // pm path commands for the installed build
	reads      int    // reads of the installed APK's size (stat), one per read of its certificate
	installErr string // what the next pm install says instead of Success
	installs   int
	uninstalls int
	writes     int // settings put and delete
	conns      map[net.Conn]bool
	others     int                      // connections of other clients, counted in ping
	features   []string                 // what ping lists
	onPhone    bool                     // ping's on_phone
	claimSubs  []net.Conn               // connections subscribed to claim events
	wmu        map[net.Conn]*sync.Mutex // serializes writes to a connection
	downUntil  time.Time                // the app's process is starting again (restart)
	refused    int                      // connections closed at once, with the app not running

	// afterUninstall is what the first pm install with the app gone says
	// instead of Success.
	afterUninstall string
	checks         string   // what the phone's install checks print (installAsks); "" for none
	ops            []string // what the package manager did, in order: "checks", "install: <answer>", "uninstall"

	// reply answers a request instead of the defaults when it returns a
	// result or an error.
	reply func(req map[string]any) (any, *companion.Error)
}

func init() { companionRest, companionBack = 100*time.Millisecond, 1500*time.Millisecond }

func newQuietPhone(t *testing.T) *quietPhone {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &quietPhone{t: t, ln: ln, unset: true, app: companion.Release, installed: true, code: 400,
		signer: "5ca1ab1e", conns: map[net.Conn]bool{}, wmu: map[net.Conn]*sync.Mutex{}}
	go p.serve()
	t.Cleanup(func() {
		ln.Close()
		p.dropAll()
	})
	return p
}

func (p *quietPhone) listedLocked() bool {
	for _, s := range strings.Split(p.setting, ":") {
		if s == p.app.Component() && p.installed {
			return true
		}
	}
	return false
}

func (p *quietPhone) listed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.listedLocked()
}

func (p *quietPhone) dropAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for c := range p.conns {
		c.Close()
	}
	p.conns = map[net.Conn]bool{}
}

// restart plays the app's process going away and starting again, as an
// update in place does: every connection drops, and the new process
// answers once down has passed. Its service stays listed, and it keeps
// its settings, on-phone mode among them.
func (p *quietPhone) restart(down time.Duration) {
	p.mu.Lock()
	p.downUntil = time.Now().Add(down)
	p.mu.Unlock()
	p.dropAll()
}

func (p *quietPhone) serve() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		on := p.listedLocked() && !time.Now().Before(p.downUntil)
		if on {
			p.conns[c] = true
			p.wmu[c] = &sync.Mutex{}
		} else {
			p.refused++
		}
		p.mu.Unlock()
		if !on {
			c.Close()
			continue
		}
		go p.handle(c)
	}
}

func (p *quietPhone) handle(c net.Conn) {
	defer func() {
		p.mu.Lock()
		delete(p.conns, c)
		p.claimSubs = slices.DeleteFunc(p.claimSubs, func(s net.Conn) bool { return s == c })
		p.mu.Unlock()
		c.Close()
	}()
	rd := bufio.NewReader(c)
	for {
		line, err := rd.ReadBytes('\n')
		if err != nil {
			return
		}
		var req map[string]any
		if err := json.Unmarshal(line, &req); err != nil {
			return
		}
		var result any
		var cerr *companion.Error
		if reply := get(p, func() func(map[string]any) (any, *companion.Error) { return p.reply }); reply != nil {
			result, cerr = reply(req)
		}
		switch req["cmd"] {
		case "ping":
			p.mu.Lock()
			n := len(p.conns) + p.others
			features, onPhone := p.features, p.onPhone
			p.mu.Unlock()
			result = map[string]any{"protocol": companion.ProtocolVersion, "version": "2026.1108.9", "connections": n,
				"idle_disable_ms": 60000, "time": time.Now().UnixMilli(), "displays": []int{0}, "features": features,
				"on_phone": onPhone}
		case "events":
			result = map[string]any{"kinds": req["kinds"]}
			if kinds, _ := req["kinds"].([]any); slices.Contains(kinds, any("claim")) {
				p.mu.Lock()
				p.claimSubs = append(p.claimSubs, c)
				p.mu.Unlock()
			}
		case "tree":
			if result == nil && cerr == nil {
				result = map[string]any{"display": map[string]any{"id": 0, "width": 1080, "height": 2400}, "windows": []any{}, "time": time.Now().UnixMilli()}
			}
		default:
			if result == nil && cerr == nil {
				result = map[string]any{}
			}
		}
		msg := map[string]any{"id": req["id"], "ok": true, "result": result}
		if cerr != nil {
			msg = map[string]any{"id": req["id"], "ok": false, "error": cerr}
		}
		b, _ := json.Marshal(msg)
		if err := p.write(c, b); err != nil {
			return
		}
	}
}

// write sends a line to a connection, between the events pushed to it.
func (p *quietPhone) write(c net.Conn, b []byte) error {
	p.mu.Lock()
	m := p.wmu[c]
	p.mu.Unlock()
	if m == nil {
		return net.ErrClosed
	}
	m.Lock()
	defer m.Unlock()
	_, err := c.Write(append(b, '\n'))
	return err
}

// pushClaim sends a claim event to every connection subscribed to them.
func (p *quietPhone) pushClaim(ev map[string]any) {
	ev["event"], ev["time"], ev["display"] = "claim", time.Now().UnixMilli(), -1
	b, _ := json.Marshal(ev)
	p.mu.Lock()
	subs := slices.Clone(p.claimSubs)
	p.mu.Unlock()
	for _, c := range subs {
		_ = p.write(c, b)
	}
}

func (p *quietPhone) Shell(_ context.Context, cmd string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	const key = "enabled_accessibility_services"
	switch {
	case cmd == "dumpsys package "+p.app.Package:
		if !p.installed {
			return "", nil
		}
		signer := p.signer
		if p.printed != "" {
			signer = p.printed
		}
		return fmt.Sprintf("Packages:\n  Package [%s] (5e1a2f0):\n    versionCode=%d minSdk=29 targetSdk=36\n    versionName=2026.1108.%d\n"+
			"    lastUpdateTime=2026-12-06 10:%02d:00\n"+
			"    signatures=PackageSignatures{97e501d version:2, signatures:[%s], past signatures:[]}\n", p.app.Package, p.code, p.code, p.updates, signer), nil
	case strings.HasPrefix(cmd, "dumpsys package "):
		return "", nil
	case cmd == "pm path "+p.app.Package:
		p.paths++
		switch {
		case p.pathErr != "":
			return "", errors.New(p.pathErr)
		case !p.installed:
			return "", errors.New("adb shell pm: exit status 1: ")
		}
		return "package:" + quietAPKPath + "\n", nil
	case cmd == "stat -c %s '"+quietAPKPath+"'":
		p.reads++
		return fmt.Sprintf("%d\n", len(p.installedAPK())), nil
	case strings.HasPrefix(cmd, "dd if='"+quietAPKPath+"' "):
		var bs, skip, count int
		if _, err := fmt.Sscanf(strings.TrimPrefix(cmd, "dd if='"+quietAPKPath+"' "), "bs=%d skip=%d count=%d", &bs, &skip, &count); err != nil {
			return "", err
		}
		apk := p.installedAPK()
		return string(apk[min(skip*bs, len(apk)):min((skip+count)*bs, len(apk))]), nil
	case cmd == "settings get secure "+key:
		if p.unset {
			return "null\n", nil
		}
		return p.setting + "\n", nil
	case strings.HasPrefix(cmd, "settings put secure "+key+" "):
		p.setting, p.unset = strings.Trim(strings.TrimPrefix(cmd, "settings put secure "+key+" "), "'"), false
		p.writes++
	case cmd == "settings delete secure "+key:
		p.setting, p.unset = "", true
		p.writes++
	case cmd == "pm uninstall "+p.app.Package:
		p.installed, p.cert, p.apk = false, nil, nil
		p.uninstalls++
		p.ops = append(p.ops, "uninstall")
		return "Success\n", nil
	case strings.HasPrefix(cmd, "if pm path com.google.android.gms"):
		p.ops = append(p.ops, "checks")
		if p.checks != "" {
			return p.checks, nil
		}
		return "gms=0\nadb=null\nverifier=null\n", nil
	default:
		return "", fmt.Errorf("quietPhone: unexpected shell %q", cmd)
	}
	if !p.listedLocked() {
		// The service unbinds, and the app forgets on-phone mode with its
		// other settings.
		p.onPhone = false
		go p.dropAll()
	}
	return "", nil
}

func (p *quietPhone) Forward(context.Context, string) (string, error) {
	return p.ln.Addr().String(), nil
}

func (p *quietPhone) RemoveForward(context.Context, string) error { return nil }

func (p *quietPhone) Install(_ context.Context, apk string) error {
	app, v, err := companion.APKVersion(apk)
	if err != nil {
		return err
	}
	cert, _ := companion.APKCertificate(apk)
	data, err := os.ReadFile(apk)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	refuse := func(msg string) error {
		p.ops = append(p.ops, "install: "+msg)
		return errors.New("android: install: " + msg)
	}
	key := p.signer
	if p.cert != nil {
		key = companion.SignerName(p.cert)
	}
	switch {
	case p.installErr != "":
		msg := p.installErr
		p.installErr = ""
		return refuse(msg)
	case !p.installed && p.afterUninstall != "":
		msg := p.afterUninstall
		p.afterUninstall = ""
		return refuse(msg)
	case p.installed && v.Code < p.code:
		// Android checks for a downgrade first, before its verifier and
		// the key.
		return refuse(downgradeRefusal(v.Code, p.code))
	case p.installed && key != v.Signer:
		return refuse(incompatibleRefusal)
	}
	p.app, p.installed, p.code, p.signer, p.cert, p.apk = app, true, v.Code, v.Signer, cert, data
	p.installs++
	p.updates++
	p.ops = append(p.ops, "install: Success")
	return nil
}

// quietAPKPath is where pm path finds the installed APK.
const quietAPKPath = "/data/app/~~cGlua3k=/app.pinky.companion-cXVpZXQ=/base.apk"

// signWith makes the installed build one whose APK is signed with cert,
// which dumpsys shows as Android names it.
func (p *quietPhone) signWith(cert []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cert, p.apk, p.signer = cert, nil, companion.SignerName(cert)
}

// installedAPK is the installed APK, made from cert when the phone has
// none yet. Under mu.
func (p *quietPhone) installedAPK() []byte {
	if p.apk == nil {
		b, err := os.ReadFile(companiontest.APK(p.t, p.app.Package, "installed", p.code, p.cert))
		if err != nil {
			p.t.Error(err)
		}
		p.apk = b
	}
	return p.apk
}

// oldPublicCert is the certificate of the old public key.
func oldPublicCert(t *testing.T) []byte {
	t.Helper()
	cert, err := os.ReadFile("companion/testdata/old-public-signer.der")
	if err != nil {
		t.Fatal(err)
	}
	if companion.SignerName(cert) != companion.OldPublicSigner {
		t.Fatal("the test certificate is not the old public one")
	}
	return cert
}

// incompatibleRefusal is what pm install says over a build signed with
// another key.
const incompatibleRefusal = "Failure [INSTALL_FAILED_UPDATE_INCOMPATIBLE: signatures do not match]"

// downgradeRefusal is what pm install says over a newer build, as AOSP
// words it.
func downgradeRefusal(code, installed int) string {
	return fmt.Sprintf("Failure [INSTALL_FAILED_VERSION_DOWNGRADE: Downgrade detected: Update version code %d is older than current %d]", code, installed)
}

// opsSoFar is what the phone's package manager did so far.
func (p *quietPhone) opsSoFar() []string {
	return get(p, func() []string { return slices.Clone(p.ops) })
}

// get reads one of the phone's fields under its lock.
func get[T any](p *quietPhone, f func() T) T {
	p.mu.Lock()
	defer p.mu.Unlock()
	return f()
}

// quietDevice is a device on the fake phone, carrying apk as its bundled
// companion, and what it logged so far.
func quietDevice(t *testing.T, p *quietPhone, apk string) (*Device, func() []string) {
	t.Helper()
	d, logs, _ := quietDeviceInfo(t, p, apk)
	return d, logs
}

// quietDeviceInfo is quietDevice, and also returns the messages the driver
// keeps in pinky.log at any level (Config.Infof), which the first list has
// too.
func quietDeviceInfo(t *testing.T, p *quietPhone, apk string) (*Device, func() []string, func() []string) {
	t.Helper()
	if apk != "" {
		t.Setenv("PINKY_COMPANION_APK", apk)
	} else {
		t.Setenv("PINKY_COMPANION_APK", "/nonexistent/pinky-android.apk")
	}
	var logs, infos []string
	var mu sync.Mutex
	add := func(info bool, f string, a ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(f, a...))
		if info {
			infos = append(infos, fmt.Sprintf(f, a...))
		}
		mu.Unlock()
		t.Logf(f, a...)
	}
	cfg := Config{
		Logf:  func(f string, a ...any) { add(false, f, a...) },
		Infof: func(f string, a ...any) { add(true, f, a...) },
	}
	cfg.defaults()
	d := newDevice(cfg, driver.Info{ID: "phone"}, deviceProps{})
	d.compRun = p
	t.Cleanup(d.closeCompanion)
	list := func(l *[]string) func() []string {
		return func() []string {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(*l)
		}
	}
	return d, list(&logs), list(&infos)
}

// waitFor polls cond for up to 5 s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestCompanionOnlyWhileAgentsWork(t *testing.T) {
	p := newQuietPhone(t)
	d, _ := quietDevice(t, p, "")
	ctx := context.Background()

	// The gateway opened the phone with no task: nothing comes on, and
	// reads do without the companion.
	d.AgentWorking(false)
	if c := d.companionClient(ctx); c != nil {
		t.Fatal("the companion came on with no agent working")
	}
	time.Sleep(50 * time.Millisecond)
	if w := get(p, func() int { return p.writes }); p.listed() || w != 0 {
		t.Fatalf("the setting changed with no agent working: %d writes", w)
	}

	// A task starts: the service comes on by itself, before any read.
	d.AgentWorking(true)
	waitFor(t, "the service is on for the task", func() bool { return d.companionInUse() && p.listed() })
	if c := d.companionClient(ctx); c == nil {
		t.Fatal("no companion while an agent works")
	}

	// The task ends: off a few seconds after the last call, and the
	// setting is as it was (unset).
	d.AgentWorking(false)
	waitFor(t, "the service is off after the task", func() bool { return !d.companionInUse() && !p.listed() })
	if !get(p, func() bool { return p.unset }) {
		t.Errorf("the setting is %q after the task, was unset", get(p, func() string { return p.setting }))
	}
	if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionReady {
		t.Errorf("CompanionState after the task = %q, %v; want ready", st, err)
	}
}

func TestCompanionForUnlockWithoutATask(t *testing.T) {
	p := newQuietPhone(t)
	d, _ := quietDevice(t, p, "")
	d.AgentWorking(false)
	if c := d.companionClientFor(context.Background(), forUnlock); c == nil {
		t.Fatal("no companion for unlocking")
	}
	if !p.listed() {
		t.Fatal("the service is not on for unlocking")
	}
	waitFor(t, "the service is off after unlocking", func() bool { return !p.listed() })
}

func TestCompanionLeftOnGoesOff(t *testing.T) {
	// Pinky until 2026-11-08 kept the service on for good after Install.
	p := newQuietPhone(t)
	mika := "com.wangzan101.mika/.a11y.MikaAccessibilityService"
	p.setting, p.unset = mika+":"+companion.Release.Component(), false
	d, logs := quietDevice(t, p, "")
	d.AgentWorking(false)
	waitFor(t, "the service left on is off", func() bool { return !p.listed() })
	if got := get(p, func() string { return p.setting }); got != mika {
		t.Errorf("setting = %q, want the person's other service %q", got, mika)
	}
	waitFor(t, "it says so", func() bool {
		return slices.ContainsFunc(logs(), func(l string) bool { return strings.Contains(l, "turned off the companion's service") })
	})

	// One that another client uses stays on.
	p2 := newQuietPhone(t)
	p2.setting, p2.unset, p2.others = companion.Release.Component(), false, 1
	d2, _ := quietDevice(t, p2, "")
	d2.AgentWorking(false)
	time.Sleep(300 * time.Millisecond)
	if !p2.listed() {
		t.Error("turned off a service another client uses")
	}
}

// The app stops answering while the driver has its service on for a task,
// on a phone where Pinky on the phone keeps it on: its process starts
// again (as after an update in place), is gone, or hangs. As the driver
// lets go of the service, it gives the app companionBack to answer again:
// one that does stays on, and on-phone mode with it; one that does not
// goes off, as before. Until 2026-12-06 one ping decided, and a process
// starting again lost on-phone mode (GitHub issue #279).
func TestCompanionWaitsForTheAppToAnswerAgain(t *testing.T) {
	hang := func(t *testing.T, p *quietPhone) {
		stuck := make(chan struct{})
		t.Cleanup(func() { close(stuck) })
		p.mu.Lock()
		p.reply = func(req map[string]any) (any, *companion.Error) {
			if req["cmd"] == "ping" {
				<-stuck
			}
			return nil, nil
		}
		p.mu.Unlock()
	}
	gone := func(_ *testing.T, p *quietPhone) { p.restart(time.Hour) }
	const wait = "android: phone: the companion does not answer although its service is on; waiting up to 1.5s for it"
	for _, c := range []struct {
		name  string
		stop  func(t *testing.T, p *quietPhone) // the app stops answering
		again bool                              // it answers again once the driver asked it
		log   string                            // what the driver says once it decided
	}{
		{"starting again", gone, true, "android: phone: Pinky on the phone keeps the companion on (on-phone mode); leaving its service on"},
		{"gone", gone, false, "android: phone: the companion did not answer within 1.5s"},
		{"hung", hang, false, "android: phone: the companion did not answer within 1.5s"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newQuietPhone(t)
			p.setting, p.unset, p.onPhone = companion.Release.Component(), false, true
			d, logs := quietDevice(t, p, "")
			d.AgentWorking(true)
			waitFor(t, "the service is the driver's", func() bool { return d.companionInUse() })
			c.stop(t, p)
			d.AgentWorking(false)
			if c.again {
				waitFor(t, "the driver asked the app while it was not running", func() bool {
					return get(p, func() int { return p.refused }) > 0
				})
				p.mu.Lock()
				p.downUntil = time.Time{}
				p.mu.Unlock()
			}
			// companionInUse waits while the driver decides.
			deadline := time.Now().Add(companionBack + 10*time.Second)
			for d.companionInUse() {
				if time.Now().After(deadline) {
					t.Fatal("the driver did not let go of the service")
				}
				time.Sleep(20 * time.Millisecond)
			}
			p.mu.Lock()
			listed, onPhone, writes := p.listedLocked(), p.onPhone, p.writes
			p.mu.Unlock()
			if listed != c.again {
				t.Errorf("listed %v after the driver let go of it, %d writes to the setting; want %v", listed, writes, c.again)
			}
			if c.again && (!onPhone || writes != 0) {
				t.Errorf("on-phone mode %v, %d writes to the setting of a service that stays on", onPhone, writes)
			}
			if got := logs(); !slices.Contains(got, wait) || !slices.Contains(got, c.log) {
				t.Errorf("logs = %q, want %q and %q", got, wait, c.log)
			}
		})
	}
}

func TestCompanionStateRefused(t *testing.T) {
	p := newQuietPhone(t)
	d, _ := quietDevice(t, p, "")
	ctx := context.Background()
	if st, _ := d.CompanionState(ctx); st != driver.CompanionReady {
		t.Fatalf("state = %q, want ready", st)
	}
	// The phone refuses settings changes from the computer (Xiaomi without
	// USB debugging (Security settings)): the next task finds it off.
	d.compRun = refusingRunner{p}
	d.comp.client = nil
	d.AgentWorking(true)
	if c := d.companionClient(ctx); c != nil {
		t.Fatal("used a companion whose service could not come on")
	}
	if st, _ := d.CompanionState(ctx); st != driver.CompanionOff {
		t.Errorf("state after a refusal = %q, want off", st)
	}
	// Turn on (SetUpCompanion) says why.
	_, err := d.SetUpCompanion(ctx, false)
	if err == nil || !strings.Contains(err.Error(), "WRITE_SECURE_SETTINGS") {
		t.Errorf("SetUpCompanion = %v, want the phone's refusal", err)
	}
}

// refusingRunner refuses settings changes, as some phones do over adb.
type refusingRunner struct{ *quietPhone }

func (r refusingRunner) Shell(ctx context.Context, cmd string) (string, error) {
	if strings.HasPrefix(cmd, "settings put") || strings.HasPrefix(cmd, "settings delete") {
		return "", errors.New("adb shell settings: exit status 255: java.lang.SecurityException: Permission denial: writing to settings requires:android.permission.WRITE_SECURE_SETTINGS")
	}
	return r.quietPhone.Shell(ctx, cmd)
}

// TestReplaceCompanionTheOldPublicKey: neither the automatic update nor
// Install removes a build signed with the old public key, as that deletes
// the app's data; they leave it as it is, with driver.ErrNeedsReplace.
// Once the person confirms, ReplaceCompanion installs over it first, and
// removes it only when the phone refuses the new build for its key alone;
// it keeps the person's other accessibility services.
func TestReplaceCompanionTheOldPublicKey(t *testing.T) {
	release := []byte("Pinky's release certificate")
	newSigner := companion.SignerName(release)
	apk := companiontest.APK(t, companion.Release.Package, "2026.1108.9", 480, release)

	// Release 2026.1108.3 on the Mi 10 Pro: signed with the public key, its
	// service on for good beside the person's own.
	p := newQuietPhone(t)
	mika := "com.wangzan101.mika/.a11y.MikaAccessibilityService"
	p.setting, p.unset = mika+":"+companion.Release.Component(), false
	p.code = 384
	p.signWith(oldPublicCert(t))
	d, _ := quietDevice(t, p, apk)
	ctx := context.Background()

	if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionPublicKey {
		t.Fatalf("state = %q, %v; want public_key", st, err)
	}
	res, err := d.UpdateCompanion(ctx)
	if !errors.Is(err, driver.ErrNeedsReplace) || res.Updated || res.Replaced || res.From != "2026.1108.384 (384)" || res.To != res.From {
		t.Fatalf("UpdateCompanion = %+v, %v; want ErrNeedsReplace with nothing done", res, err)
	}
	if err := d.InstallCompanion(ctx); !errors.Is(err, driver.ErrNeedsReplace) {
		t.Fatalf("InstallCompanion = %v; want ErrNeedsReplace", err)
	}
	if ops := p.opsSoFar(); len(ops) != 0 {
		t.Fatalf("the phone did %q before the person confirmed", ops)
	}
	if setting := get(p, func() string { return p.setting }); setting != mika+":"+companion.Release.Component() {
		t.Fatalf("setting = %q before the person confirmed", setting)
	}

	// The person confirms the reinstall, with nobody working on the phone.
	d.AgentWorking(false)
	r, err := d.ReplaceCompanion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Replaced || !r.OldPublicKey || r.Removed || r.From != "2026.1108.384 (384)" || r.To != "2026.1108.9 (480)" {
		t.Errorf("result = %+v", r)
	}
	want := []string{"checks", "install: " + incompatibleRefusal, "uninstall", "install: Success"}
	if ops := p.opsSoFar(); !slices.Equal(ops, want) {
		t.Errorf("the phone did %q, want %q", ops, want)
	}
	if signer := get(p, func() string { return p.signer }); signer != newSigner {
		t.Errorf("signer %s after the reinstall, want %s", signer, newSigner)
	}
	// It came on to check, and goes off again with no agent working; the
	// person's other service is kept.
	waitFor(t, "the service is off after the check", func() bool { return !p.listed() && !d.companionInUse() })
	if setting := get(p, func() string { return p.setting }); setting != mika {
		t.Errorf("setting = %q, want %q", setting, mika)
	}
	if st, _ := d.CompanionState(ctx); st != driver.CompanionReady {
		t.Errorf("state after the reinstall = %q, want ready", st)
	}
	// The next task finds the new build.
	d.AgentWorking(true)
	waitFor(t, "the new build is on for a task", func() bool { return d.companionInUse() })

	// Nothing to do the second time.
	d.AgentWorking(false)
	waitFor(t, "off after the task", func() bool { return !d.companionInUse() })
	if res, err := d.UpdateCompanion(ctx); err != nil || res.Updated {
		t.Errorf("second update = %+v, %v", res, err)
	}
	if r, err := d.ReplaceCompanion(ctx); err != nil || r.Replaced || r.To != r.From {
		t.Errorf("second reinstall = %+v, %v", r, err)
	}
	if ops := p.opsSoFar(); len(ops) != len(want) {
		t.Errorf("the phone did %q, want only %q", ops, want)
	}
}

func TestCompanionStateOtherKey(t *testing.T) {
	// Signed with some other key than the public one, as old as the bundled
	// build or older: only a reinstall replaces it, with nothing to say
	// about a public key. A newer one is newer_elsewhere
	// (TestNewerElsewhereIsLeftAsItIs).
	apk := companiontest.APK(t, companion.Release.Package, "2026.1108.12", 500, []byte("release"))
	p := newQuietPhone(t)
	p.code = 500
	p.signWith([]byte("the key of someone who built Pinky from the source"))
	d, _ := quietDevice(t, p, apk)
	if st, err := d.CompanionState(context.Background()); err != nil || st != driver.CompanionSignedElsewhere {
		t.Errorf("state = %q, %v; want signed_elsewhere", st, err)
	}
	if c := d.checkCompanion(context.Background()); c.Status != driver.CheckWarn || c.Fix != driver.FixUpdateCompanion || !strings.Contains(c.Detail, "deletes the app's data") {
		t.Errorf("checkup = %+v", c)
	}
	// The same key and a newer build: nothing to do.
	p2 := newQuietPhone(t)
	p2.code, p2.signer = 510, companion.SignerName([]byte("release"))
	d2, _ := quietDevice(t, p2, apk)
	if st, err := d2.CompanionState(context.Background()); err != nil || st != driver.CompanionReady {
		t.Errorf("state = %q, %v; want ready", st, err)
	}
}

// TestUpdateCompanionLeavesAnUnknownKey: where dumpsys printed no signer
// and the APK on the phone has no certificate to read (no v2 or v3
// signature), the install's refusal tells that the build is signed with
// another key. The update leaves it as it is, the state says so from then
// on, and neither the next update nor Install tries again; the person's
// reinstall replaces it.
func TestUpdateCompanionLeavesAnUnknownKey(t *testing.T) {
	apk := companiontest.APK(t, companion.Release.Package, "2026.1108.9", 480, []byte("release"))
	p := newQuietPhone(t)
	p.code, p.signer = 300, ""
	d, logs := quietDevice(t, p, apk)
	d.AgentWorking(false)
	ctx := context.Background()
	if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionOutdated {
		t.Fatalf("state = %q, %v; want outdated", st, err)
	}
	res, err := d.UpdateCompanion(ctx)
	if !errors.Is(err, driver.ErrNeedsReplace) || !strings.Contains(err.Error(), "INSTALL_FAILED_UPDATE_INCOMPATIBLE") ||
		res.Updated || res.Replaced || res.To != res.From {
		t.Fatalf("UpdateCompanion = %+v, %v; want ErrNeedsReplace with nothing done", res, err)
	}
	if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionSignedElsewhere {
		t.Errorf("state after the refusal = %q, %v; want signed_elsewhere", st, err)
	}
	if _, err := d.UpdateCompanion(ctx); !errors.Is(err, driver.ErrNeedsReplace) {
		t.Errorf("second UpdateCompanion = %v; want ErrNeedsReplace", err)
	}
	if err := d.InstallCompanion(ctx); !errors.Is(err, driver.ErrNeedsReplace) {
		t.Errorf("InstallCompanion = %v; want ErrNeedsReplace", err)
	}
	want := []string{"checks", "install: " + incompatibleRefusal}
	if ops := p.opsSoFar(); !slices.Equal(ops, want) {
		t.Errorf("the phone did %q, want %q", ops, want)
	}
	if !slices.ContainsFunc(logs(), func(l string) bool {
		return strings.Contains(l, "could not read the certificate") && strings.Contains(l, companion.ErrNotSigned.Error())
	}) {
		t.Errorf("logs = %q, want why the certificate could not be read", logs())
	}

	r, err := d.ReplaceCompanion(ctx)
	if err != nil || !r.Replaced || r.OldPublicKey || r.Removed || r.To != "2026.1108.9 (480)" {
		t.Fatalf("ReplaceCompanion = %+v, %v", r, err)
	}
	waitFor(t, "the service is off after the check", func() bool { return !d.companionInUse() })
	if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionReady {
		t.Errorf("state after the reinstall = %q, %v; want ready", st, err)
	}
}

// TestSetUpCompanionLeavesAnotherKey: Install, from the app or `pinky
// companion install`, never removes a build signed with another key, with
// force neither.
func TestSetUpCompanionLeavesAnotherKey(t *testing.T) {
	apk := companiontest.APK(t, companion.Release.Package, "2026.1108.9", 480, []byte("release"))
	p := newQuietPhone(t)
	p.code = 384
	p.signWith(oldPublicCert(t))
	d, _ := quietDevice(t, p, apk)
	for _, force := range []bool{false, true} {
		res, err := d.SetUpCompanion(context.Background(), force)
		if !errors.Is(err, driver.ErrNeedsReplace) || res.Installed || res.Replaced || res.Removed {
			t.Errorf("SetUpCompanion(force %v) = %+v, %v; want ErrNeedsReplace with nothing done", force, res, err)
		}
	}
	if ops := p.opsSoFar(); len(ops) != 0 {
		t.Errorf("the phone did %q", ops)
	}
}

// TestReplaceCompanionRefusedBeforeRemoving: the install over the old build
// goes first, as Android refuses it for the key only after its other checks
// (Google Play Protect's, the phone's rules for installs over USB). When the
// phone refuses for another reason, nothing is removed and the app keeps its
// data.
func TestReplaceCompanionRefusedBeforeRemoving(t *testing.T) {
	for _, c := range []struct{ name, checks, refusal, log string }{
		{"over USB", "", "Failure [INSTALL_FAILED_USER_RESTRICTED: Install canceled by user]", ""},
		{"Play Protect", "gms=1\nadb=null\nverifier=null\n", "Failure [INSTALL_FAILED_VERIFICATION_FAILURE]",
			"android: phone: Google Play Protect checks installs over USB on this phone; the phone may ask the person to allow the install, before Pinky removes anything"},
	} {
		t.Run(c.name, func(t *testing.T) {
			apk := companiontest.APK(t, companion.Release.Package, "2026.1108.9", 480, []byte("release"))
			p := newQuietPhone(t)
			p.code = 384
			p.signWith(oldPublicCert(t))
			p.checks, p.installErr = c.checks, c.refusal
			d, logs := quietDevice(t, p, apk)
			ctx := context.Background()
			r, err := d.ReplaceCompanion(ctx)
			if err == nil || !strings.Contains(err.Error(), c.refusal) || errors.Is(err, driver.ErrNeedsReplace) {
				t.Fatalf("ReplaceCompanion = %+v, %v; want the phone's refusal", r, err)
			}
			if r.Replaced || r.Removed || r.From != "2026.1108.384 (384)" || r.To != r.From {
				t.Errorf("result = %+v", r)
			}
			if ops, want := p.opsSoFar(), []string{"checks", "install: " + c.refusal}; !slices.Equal(ops, want) {
				t.Errorf("the phone did %q, want %q", ops, want)
			}
			if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionPublicKey {
				t.Errorf("state after the refusal = %q, %v; want public_key", st, err)
			}
			if c.log != "" && !slices.Contains(logs(), c.log) {
				t.Errorf("logs = %q, want %q", logs(), c.log)
			}
		})
	}
}

// TestReplaceCompanionRemovedWhenTheInstallFails: when the new build does
// not install once the old one is gone, the result says that the app was
// removed, its data with it; Install puts the new build on afterwards.
func TestReplaceCompanionRemovedWhenTheInstallFails(t *testing.T) {
	apk := companiontest.APK(t, companion.Release.Package, "2026.1108.9", 480, []byte("release"))
	p := newQuietPhone(t)
	p.code = 384
	p.signWith(oldPublicCert(t))
	p.afterUninstall = "Failure [INSTALL_FAILED_INSUFFICIENT_STORAGE]"
	d, _ := quietDevice(t, p, apk)
	d.AgentWorking(false)
	ctx := context.Background()
	r, err := d.ReplaceCompanion(ctx)
	if err == nil || !strings.Contains(err.Error(), "INSTALL_FAILED_INSUFFICIENT_STORAGE") {
		t.Fatalf("ReplaceCompanion = %+v, %v; want the failed install", r, err)
	}
	if !r.Removed || r.Replaced || r.From != "2026.1108.384 (384)" || r.To != "" {
		t.Errorf("result = %+v", r)
	}
	want := []string{"checks", "install: " + incompatibleRefusal, "uninstall", "install: " + "Failure [INSTALL_FAILED_INSUFFICIENT_STORAGE]"}
	if ops := p.opsSoFar(); !slices.Equal(ops, want) {
		t.Errorf("the phone did %q, want %q", ops, want)
	}
	if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionMissing {
		t.Errorf("state = %q, %v; want missing", st, err)
	}
	if err := d.InstallCompanion(ctx); err != nil {
		t.Fatalf("InstallCompanion afterwards: %v", err)
	}
	waitFor(t, "the service is off after the check", func() bool { return !d.companionInUse() })
	if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionReady {
		t.Errorf("state after the install = %q, %v; want ready", st, err)
	}
}

// TestReplaceCompanionUpdatesInPlace: a build Android updates in place is
// updated, keeping the app's data, and a phone without the app gets it, as
// with Install.
func TestReplaceCompanionUpdatesInPlace(t *testing.T) {
	release := []byte("release")
	apk := companiontest.APK(t, companion.Release.Package, "2026.1108.9", 480, release)
	for _, c := range []struct {
		name      string
		installed bool
		from      string
	}{
		{"older build", true, "2026.1108.400 (400)"},
		{"no app", false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newQuietPhone(t)
			p.installed, p.code, p.signer = c.installed, 400, companion.SignerName(release)
			d, _ := quietDevice(t, p, apk)
			r, err := d.ReplaceCompanion(context.Background())
			if err != nil || r.Replaced || r.Removed || r.From != c.from || r.To != "2026.1108.9 (480)" {
				t.Errorf("ReplaceCompanion = %+v, %v", r, err)
			}
			if ops, want := p.opsSoFar(), []string{"install: Success"}; !slices.Equal(ops, want) {
				t.Errorf("the phone did %q, want %q", ops, want)
			}
		})
	}
}

func TestDevelopmentBuildIsItsOwnApp(t *testing.T) {
	apk := companiontest.APK(t, companion.Dev.Package, "0.0.0-dev", 470, []byte("a developer's key"))
	if app := func() companion.App { t.Setenv("PINKY_COMPANION_APK", apk); return companionApp() }(); app != companion.Dev {
		t.Errorf("companionApp = %+v, want the development build", app)
	}
	// A phone with only the release build: the development Pinky offers to
	// install its own, and leaves the release one alone.
	p := newQuietPhone(t)
	d, _ := quietDevice(t, p, apk)
	if st, err := d.CompanionState(context.Background()); err != nil || st != driver.CompanionMissing {
		t.Errorf("state = %q, %v; want missing", st, err)
	}
}

// TestUpdateCompanionRefusedOverUSB: a phone that refuses installs over USB
// (MIUI's Install via USB, which a phone without a SIM card cannot turn
// on) fails the update with the phone's reason and the build it refused,
// and keeps its installed build; once the person installs the APK by hand,
// there is nothing left to update.
func TestUpdateCompanionRefusedOverUSB(t *testing.T) {
	release := []byte("release")
	apk := companiontest.APK(t, companion.Release.Package, "2026.1111.1", 480, release)
	p := newQuietPhone(t)
	p.code, p.signer = 400, companion.SignerName(release)
	p.installErr = "Failure [INSTALL_FAILED_USER_RESTRICTED: Install canceled by user]"
	d, _ := quietDevice(t, p, apk)
	ctx := context.Background()
	if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionOutdated {
		t.Fatalf("state = %q, %v; want outdated", st, err)
	}
	res, err := d.UpdateCompanion(ctx)
	if err == nil || !strings.Contains(err.Error(), "INSTALL_FAILED_USER_RESTRICTED") {
		t.Fatalf("UpdateCompanion = %+v, %v; want the phone's refusal", res, err)
	}
	if res.Updated || res.Replaced || res.To != "2026.1111.1 (480)" {
		t.Errorf("result = %+v", res)
	}
	p.mu.Lock()
	code, installs, uninstalls := p.code, p.installs, p.uninstalls
	p.mu.Unlock()
	if code != 400 || installs != 0 || uninstalls != 0 {
		t.Errorf("build %d after %d installs and %d uninstalls", code, installs, uninstalls)
	}
	if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionOutdated {
		t.Errorf("state after the refusal = %q, %v; want outdated", st, err)
	}

	// The person sends the APK to the phone and installs it there.
	p.mu.Lock()
	p.code = 480
	p.mu.Unlock()
	if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionReady {
		t.Errorf("state after the install by hand = %q, %v; want ready", st, err)
	}
	if res, err := d.UpdateCompanion(ctx); err != nil || res.Updated {
		t.Errorf("UpdateCompanion after the install by hand = %+v, %v; want nothing to do", res, err)
	}
}

// TestCompanionOldAndroid: a phone older than Android 10 (a Mate 9 on
// Android 7.0, API 24) cannot take the app, which needs API 29: Pinky
// offers no install, and setting up refuses before installing anything.
func TestCompanionOldAndroid(t *testing.T) {
	apk := companiontest.APK(t, companion.Release.Package, "2026.1108.9", 480, []byte("release"))
	p := newQuietPhone(t)
	p.installed = false
	d, _ := quietDevice(t, p, apk)
	d.props.SDK, d.info.OSVersion = 24, "7.0"
	ctx := context.Background()
	if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionOldAndroid {
		t.Errorf("state = %q, %v; want old_android", st, err)
	}
	if ck := d.checkCompanion(ctx); ck.Status != driver.CheckSkip || ck.Fix != driver.FixNewerAndroid {
		t.Errorf("checkup item = %+v", ck)
	}
	_, err := d.SetUpCompanion(ctx, false)
	if !errors.Is(err, driver.ErrUnsupported) || !strings.Contains(err.Error(), "Android 7.0") {
		t.Errorf("set up: %v", err)
	}
	p.mu.Lock()
	installs := p.installs
	p.mu.Unlock()
	if installs != 0 {
		t.Errorf("installed %d times on a phone too old for the app", installs)
	}

	// Android 10, and a phone whose level is unknown, are offered it.
	for _, sdk := range []int{companion.MinSDK, 0} {
		d.props.SDK = sdk
		if st, err := d.CompanionState(ctx); err != nil || st != driver.CompanionMissing {
			t.Errorf("SDK %d: state = %q, %v; want missing", sdk, st, err)
		}
	}
}
