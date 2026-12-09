package gateway

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/demo"
	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/driver/fake"
	"github.com/DIYgod/pinky/internal/policy"
)

// listsDev is a driver that keeps the app list it read, as the iOS driver
// does (driver.AppsNower): AppsNow gives kept at once, and Apps the list
// read again, all. Only these two are called.
type listsDev struct {
	driver.Device
	kept, all      []driver.App
	nowErr, allErr error
	nows           int // calls of AppsNow
	alls           int // calls of Apps
}

func (d *listsDev) AppsNow(context.Context) ([]driver.App, error) {
	d.nows++
	return d.kept, d.nowErr
}

func (d *listsDev) Apps(context.Context) ([]driver.App, error) {
	d.alls++
	if d.allErr != nil {
		return nil, d.allErr
	}
	return d.all, nil
}

// readsApps is a driver that keeps no app list: Apps alone.
type readsApps struct {
	driver.Device
	all  []driver.App
	alls int
}

func (d *readsApps) Apps(context.Context) ([]driver.App, error) {
	d.alls++
	return d.all, nil
}

// GitHub issue #276: the app an agent names is found in the list the driver
// has at once, and the list is read again (Apps) only for a name it has no
// sure match for, which may be an app installed since it was read.
func TestFindAppNow(t *testing.T) {
	ctx := context.Background()
	notes := driver.App{ID: "com.example.notes", Name: "Notes"}
	maps := driver.App{ID: "com.example.maps", Name: "Maps"}
	for _, c := range []struct {
		name string
		want string // the id found; "" for none
		alls int    // reads of the list again (Apps)
	}{
		{"notes", notes.ID, 0},
		{notes.ID, notes.ID, 0},
		{"Maps", maps.ID, 1}, // installed since the list was read
		{"Weather", "", 1},
	} {
		d := &listsDev{kept: []driver.App{notes}, all: []driver.App{notes, maps}}
		m, err := findAppNow(ctx, d, c.name)
		if err != nil {
			t.Fatalf("%q: %v", c.name, err)
		}
		if m.ok != (c.want != "") || m.app.ID != c.want || d.nows != 1 || d.alls != c.alls {
			t.Errorf("%q: found %q (%v) after %d calls of AppsNow and %d of Apps; want %q after 1 and %d",
				c.name, m.app.ID, m.ok, d.nows, d.alls, c.want, c.alls)
		}
	}

	// A name the kept list has only similar apps for: the list read again
	// may have the app itself.
	plus := driver.App{ID: "com.example.mapsplus", Name: "Maps Plus"}
	d := &listsDev{kept: []driver.App{plus}, all: []driver.App{plus, maps}}
	if m, err := findAppNow(ctx, d, "maps"); err != nil || !m.ok || m.app.ID != maps.ID || d.alls != 1 {
		t.Errorf("a name only part of an app's in the kept list: %+v, %v after %d reads; want Maps after 1", m, err, d.alls)
	}

	// A driver that keeps no list is read once, as before.
	r := &readsApps{all: []driver.App{notes}}
	if m, err := findAppNow(ctx, r, "Weather"); err != nil || m.ok || r.alls != 1 {
		t.Errorf("no kept list: %+v, %v after %d reads; want none after 1", m, err, r.alls)
	}

	// The kept list's error is the answer: the list is not read again.
	broken := errors.New("app list: connection reset")
	d = &listsDev{nowErr: broken}
	if _, err := findAppNow(ctx, d, "Notes"); !errors.Is(err, broken) || d.alls != 0 {
		t.Errorf("AppsNow failed: %v after %d reads; want its error after none", err, d.alls)
	}
	if _, _, err := appsNow(ctx, nil); !errors.Is(err, driver.ErrOffline) {
		t.Errorf("no driver: %v; want ErrOffline", err)
	}
}

// foundIDs says what each match found: the app's id, or "-".
func foundIDs(ms []appMatch) string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = "-"
		if m.ok {
			out[i] = m.app.ID
		}
	}
	return strings.Join(out, " ")
}

// findAppsNow finds several names, a task's app list, in one list the
// driver has at once, and reads the list again (Apps) at most once, for
// the names that one has no sure match for. When that read fails, the first
// list's matches stand and the error says the others cannot be told.
func TestFindAppsNow(t *testing.T) {
	ctx := context.Background()
	notes := driver.App{ID: "com.example.notes", Name: "Notes"}
	maps := driver.App{ID: "com.example.maps", Name: "Maps"}
	d := &listsDev{kept: []driver.App{notes}, all: []driver.App{notes, maps}}
	ms, err := findAppsNow(ctx, d, []string{"Notes", "Maps", "Weather"})
	if err != nil || foundIDs(ms) != "com.example.notes com.example.maps -" || d.nows != 1 || d.alls != 1 {
		t.Errorf("found %q, %v after %d calls of AppsNow and %d of Apps; want Notes, Maps and none after 1 and 1",
			foundIDs(ms), err, d.nows, d.alls)
	}

	// Every name sure in the kept list: it is not read again.
	d = &listsDev{kept: []driver.App{notes, maps}}
	ms, err = findAppsNow(ctx, d, []string{"notes", maps.ID})
	if err != nil || foundIDs(ms) != "com.example.notes com.example.maps" || d.alls != 0 {
		t.Errorf("all in the kept list: %q, %v after %d reads; want both after none", foundIDs(ms), err, d.alls)
	}

	// The list read again fails: Notes stands, Maps cannot be told.
	broken := errors.New("app list: connection reset")
	d = &listsDev{kept: []driver.App{notes}, allErr: broken}
	ms, err = findAppsNow(ctx, d, []string{"Notes", "Maps"})
	if !errors.Is(err, broken) || foundIDs(ms) != "com.example.notes -" || d.alls != 1 {
		t.Errorf("Apps failed: %q, %v after %d reads; want Notes and its error after 1", foundIDs(ms), err, d.alls)
	}
	if _, err := findAppNow(ctx, d, "Maps"); !errors.Is(err, broken) {
		t.Errorf("findAppNow when Apps failed: %v; want its error", err)
	}

	// The kept list fails: no matches at all.
	d = &listsDev{nowErr: broken}
	if ms, err = findAppsNow(ctx, d, []string{"Notes"}); ms != nil || !errors.Is(err, broken) || d.alls != 0 {
		t.Errorf("AppsNow failed: %v, %v after %d reads; want no matches and its error after none", ms, err, d.alls)
	}
}

// keptDev is a demo phone whose driver keeps the app list it read, as an
// iPhone's (driver.AppsNower): AppsNow gives kept, while Apps gives the
// phone's list as it is now. Launch notes the apps it opens.
type keptDev struct {
	*extraDev
	kept []driver.App

	omu    sync.Mutex
	opened []string
}

func (d *keptDev) AppsNow(context.Context) ([]driver.App, error) {
	return slices.Clone(d.kept), nil
}

func (d *keptDev) Launch(ctx context.Context, app string) error {
	d.omu.Lock()
	d.opened = append(d.opened, app)
	d.omu.Unlock()
	return d.extraDev.Launch(ctx, app)
}

func (d *keptDev) launches() []string {
	d.omu.Lock()
	defer d.omu.Unlock()
	return slices.Clone(d.opened)
}

// GitHub issue #276: phone_launch and phone_app find the app an agent names
// in the list the driver has at once, an iPhone's old one too, and look in
// the list read again (Apps) for an app installed since. The kept list here
// names Dinely by a name it no longer has and lacks Chatter, so which app
// opens tells which list named it.
func TestAppNamesFromKeptList(t *testing.T) {
	ctx := context.Background()
	x := newExtraDev("pixel", "Pixel 9")
	x.pkgs = map[string]driver.Package{"camera": {ID: "com.vendor.camera", Name: "Camera", Version: "2"}}
	dev := &keptDev{extraDev: x, kept: []driver.App{
		{ID: demo.Dinely, Name: "Dinner"},
		{ID: "com.android.settings", Name: "Settings", System: true},
		// A system app the phone's list leaves out: an install over it is
		// refused by the kept list alone.
		{ID: "com.vendor.camera", Name: "Camera", System: true},
	}}
	g := newExtraGateway(t, x, func(o *Options) {
		o.Providers = []driver.Provider{videoProvider{demo.NewProvider(driver.Android, x.Device), dev}}
	})
	s, _ := connect(t, g, "Open apps")

	// Only the kept list names Dinely "Dinner".
	mustStatus(t, s.Act(ctx, Call{}, Action{Tool: "launch", App: "Dinner"}), StatusSettled)
	// Only the phone's list now has Chatter, installed since.
	mustStatus(t, s.Act(ctx, Call{}, Action{Tool: "launch", App: "Chatter"}), StatusSettled)
	if got := dev.launches(); !slices.Equal(got, []string{demo.Dinely, demo.Chatter}) {
		t.Fatalf("launched %v; want Dinely by the kept list, then Chatter by the list read again", got)
	}
	res := s.Act(ctx, Call{}, Action{Tool: "launch", App: "Weather"})
	if res.Error != ErrNotFound || !strings.Contains(res.Message, "No installed app matches") {
		t.Fatalf("an app on neither list: %+v", res)
	}

	// phone_app finds its app the same way.
	mustStatus(t, s.App(ctx, AppRequest{Action: "stop", App: "Dinner"}), StatusSettled)
	putFile(t, g, "camera.apk", "camera")
	res = s.App(ctx, AppRequest{Action: "install", Paths: []string{"camera.apk"}})
	if res.Status != StatusBlocked || res.Rule != policy.RuleSystemApps {
		t.Fatalf("install over a system app of the kept list: %+v", res)
	}
	if len(x.installed) != 0 {
		t.Fatalf("installed %v", x.installed)
	}
}

// leaseApps returns the app list of the session's task.
func leaseApps(g *Gateway, s *Session) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var apps []string
	for _, l := range s.leases {
		apps = slices.Clone(l.apps)
	}
	return apps
}

// phone_connect finds the task's apps as phone_launch finds its app: in the
// list the driver has at once, and in the list read again (Apps) only for a
// name that one has no sure match for (GitHub issue #276). The kept list
// names Dinely by a name it no longer has and lacks Chatter, installed
// since, so which apps the task's list takes tells which list named them.
func TestTaskAppsFromKeptList(t *testing.T) {
	x := newExtraDev("pixel", "Pixel 9")
	dev := &keptDev{extraDev: x, kept: []driver.App{{ID: demo.Dinely, Name: "Dinner"}}}
	g := newExtraGateway(t, x, func(o *Options) {
		o.Providers = []driver.Provider{videoProvider{demo.NewProvider(driver.Android, x.Device), dev}}
	})
	s := g.OpenSession(agent)
	t.Cleanup(s.Close)
	res := s.Connect(context.Background(), ConnectRequest{Task: "Book dinner", Apps: []string{"Dinner", "Chatter", "Weather"}})
	mustStatus(t, res, StatusSettled)
	if !strings.Contains(res.Message, "No installed app matches “Weather” in the task's app list") ||
		strings.Contains(res.Message, "“Dinner”") || strings.Contains(res.Message, "“Chatter”") {
		t.Fatalf("connect: %s", res.Message)
	}
	if apps := leaseApps(g, s); !slices.Contains(apps, demo.Dinely) || !slices.Contains(apps, demo.Chatter) {
		t.Fatalf("task apps %v; want Dinely by the kept list and Chatter by the list read again", apps)
	}
}

// stallDev is a keptDev whose phone does not send its app list: Apps waits
// until its context ends, or the test does.
type stallDev struct {
	*keptDev
	over    chan struct{}
	stalled atomic.Int32 // calls of Apps that ended with their context
}

func (d *stallDev) Apps(ctx context.Context) ([]driver.App, error) {
	select {
	case <-ctx.Done():
		d.stalled.Add(1)
		return nil, ctx.Err()
	case <-d.over:
		return nil, errors.New("the test is over")
	}
}

// phone_connect waits for the phone's app list, for the task's apps the
// kept list has no sure match for, only within the call's budget less
// switchReserve, as its other waits for the phone (GitHub issue #291): it
// waited as long as the phone took. The names it was needed for stay as the
// agent gave them, and are not said to match no app.
func TestTaskAppsWithinBudget(t *testing.T) {
	shortReserve(t)
	budget := time.Second
	x := newExtraDev("pixel", "Pixel 9")
	dev := &stallDev{keptDev: &keptDev{extraDev: x, kept: []driver.App{{ID: demo.Dinely, Name: "Dinner"}}}, over: make(chan struct{})}
	g := newExtraGateway(t, x, func(o *Options) {
		o.CallBudget = budget
		o.Providers = []driver.Provider{videoProvider{demo.NewProvider(driver.Android, x.Device), dev}}
	})
	s := g.OpenSession(agent)
	t.Cleanup(s.Close)
	t.Cleanup(func() { close(dev.over) })
	done := make(chan *Result, 1)
	start := time.Now()
	go func() {
		done <- s.Connect(context.Background(), ConnectRequest{Task: "Book dinner", Apps: []string{"Dinner", "Chatter"}})
	}()
	var res *Result
	select {
	case res = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("phone_connect still waits for the phone's app list")
	}
	if took := time.Since(start); took > budget {
		t.Errorf("phone_connect took %v, more than its budget of %v", took, budget)
	}
	mustStatus(t, res, StatusSettled)
	if strings.Contains(res.Message, "No installed app") {
		t.Errorf("connect: %s", res.Message)
	}
	if dev.stalled.Load() == 0 {
		t.Error("the phone's list was not asked for Chatter")
	}
	if apps := leaseApps(g, s); !slices.Contains(apps, demo.Dinely) || !slices.Contains(apps, "Chatter") {
		t.Errorf("task apps %v; want Dinely by the kept list and Chatter as given", apps)
	}
}

// slowListPhone keeps the app list it read (driver.AppsNower), while the
// phone's own list is slow to come: Apps sends its context to calls, then
// gives all once released, or fails when its context ends first.
type slowListPhone struct {
	driver.Device
	kept, all []driver.App
	calls     chan context.Context
	release   chan struct{}
}

func (p *slowListPhone) AppsNow(context.Context) ([]driver.App, error) {
	return slices.Clone(p.kept), nil
}

func (p *slowListPhone) Apps(ctx context.Context) ([]driver.App, error) {
	p.calls <- ctx
	select {
	case <-p.release:
		return slices.Clone(p.all), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// The first read with something to hide takes the app list the driver has
// at once, an iPhone's as it was read last, and has it read again (Apps) in
// the background straight away. It waited up to hideAppsTimeout for Apps,
// and when that ran out, hid nothing that only the list ties to a name on
// screen for hideAppsMaxAge: here Bank, blocked by its id.
func TestHideIndexFromKeptList(t *testing.T) {
	g, _ := newTestGateway(t)
	bank := driver.App{ID: "com.example.bank", Name: "Bank"}
	vault := driver.App{ID: "com.example.vault", Name: "Vault"} // installed since the kept list
	g.policy.AddApps(policy.CatBlocked, policy.CategoryEntries{IDs: []string{bank.ID, vault.ID}})
	phone := &slowListPhone{kept: []driver.App{bank}, all: []driver.App{bank, vault},
		calls: make(chan context.Context, 8), release: make(chan struct{})}
	hs := &hideState{}
	start := time.Now()
	name, blocked := g.appIndex(context.Background(), hs, phone)
	if took := time.Since(start); took >= hideAppsTimeout/2 {
		t.Fatalf("the first read waited %v for the phone's list", took)
	}
	if name(bank.ID) != "Bank" || !blocked("Bank") || blocked("Vault") {
		t.Fatalf("from the kept list: %q for Bank's id, Bank blocked %v, Vault blocked %v", name(bank.ID), blocked("Bank"), blocked("Vault"))
	}
	var ctx context.Context
	select {
	case ctx = <-phone.calls:
	case <-time.After(time.Second):
		t.Fatal("the kept list is not read again")
	}
	if _, ok := ctx.Deadline(); !ok {
		t.Error("the list is read again without a deadline")
	}
	// A read meanwhile takes the kept list, and starts no other read.
	if name, _ := g.appIndex(context.Background(), hs, phone); name(bank.ID) != "Bank" {
		t.Error("a read meanwhile lost the kept list")
	}
	close(phone.release)
	waitUntil(t, "the list read again", func() bool {
		hs.mu.Lock()
		defer hs.mu.Unlock()
		return !hs.refreshing
	})
	name, blocked = g.appIndex(context.Background(), hs, phone)
	if name(vault.ID) != "Vault" || !blocked("Vault") {
		t.Fatalf("from the list read again: %q for Vault's id, Vault blocked %v", name(vault.ID), blocked("Vault"))
	}
	if n := len(phone.calls); n != 0 {
		t.Errorf("%d more reads of the list; want none", n)
	}
}

// keptLogsDev is the fake phone with a driver that keeps the app list it
// read (driver.AppsNower), and an Apps that fails while appsErr is set.
type keptLogsDev struct {
	*fake.Device
	kept []driver.App

	mu      sync.Mutex
	appsErr error
}

func (d *keptLogsDev) AppsNow(context.Context) ([]driver.App, error) {
	return slices.Clone(d.kept), nil
}

func (d *keptLogsDev) Apps(ctx context.Context) ([]driver.App, error) {
	d.mu.Lock()
	err := d.appsErr
	d.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return d.Device.Apps(ctx)
}

func (d *keptLogsDev) failApps(err error) {
	d.mu.Lock()
	d.appsErr = err
	d.mu.Unlock()
}

// phone_logs finds its app as phone_launch does: in the list the driver has
// at once, and in the list read again (Apps) only for a name that one has
// no sure match for. When that read fails, the call says so rather than
// that no installed app matches.
func TestLogsAppFromKeptList(t *testing.T) {
	ctx := context.Background()
	var dev *keptLogsDev
	g, _ := newLogsGatewayOf(t, func(f *fake.Device) driver.Device {
		dev = &keptLogsDev{Device: f, kept: []driver.App{{ID: crashTest, Name: "Crash Test"}}}
		return dev
	})
	s, _ := connect(t, g, "Test Crash Test")
	// asks returns the title of the question a phone_logs call asks, and
	// denies it.
	asks := func(app string) string {
		t.Helper()
		done := make(chan *Result, 1)
		go func() { done <- s.Logs(ctx, LogsRequest{App: app}) }()
		n := waitNeedKind(t, g, NeedApproval)
		if err := g.Decide(n.ID, Deny, ""); err != nil {
			t.Fatal(err)
		}
		mustStatus(t, <-done, StatusDenied)
		return n.Title
	}

	// The phone does not send its list: Crash Test is on the kept one.
	dev.failApps(errors.New("app list: connection reset"))
	if title := asks("Crash Test"); title != "Read the logs of Crash Test?" {
		t.Fatalf("asked %q", title)
	}
	// Notes Two, installed since, cannot be told.
	res := s.Logs(ctx, LogsRequest{App: "Notes Two"})
	if res.Error != ErrInternal || !strings.Contains(res.Message, "connection reset") {
		t.Fatalf("Notes Two while the phone's list fails: %+v", res)
	}
	// The phone's list has it.
	dev.failApps(nil)
	if title := asks("Notes Two"); title != "Read the logs of Notes Two?" {
		t.Fatalf("asked %q", title)
	}
	res = s.Logs(ctx, LogsRequest{App: "Weather"})
	if res.Error != ErrNotFound || !strings.Contains(res.Message, `No installed app matches "Weather"`) {
		t.Fatalf("an app on neither list: %+v", res)
	}
}
