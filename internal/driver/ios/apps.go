package ios

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
	goios "github.com/danielpaulus/go-ios/ios"
	"github.com/danielpaulus/go-ios/ios/installationproxy"
	"github.com/danielpaulus/go-ios/ios/xpc"
	"howett.net/plist"
)

const (
	appService               = "com.apple.coredevice.appservice"
	featureLaunchApplication = "com.apple.coredevice.feature.launchapplication"
)

// appCatalog caches the installed apps for a short while; Launch resolves
// display names through it, Observe app bundles and LinkApp URL schemes.
// The list is read by one read at a time (catalogRead), which those who need
// it join; one begun before an install or uninstall (invalidate) is not kept.
type appCatalog struct {
	mu      sync.Mutex
	apps    []driver.App
	byPath  map[string]driver.App   // bundle path -> app, hidden apps included
	schemes map[string][]driver.App // lowercase URL scheme -> the apps that declare it
	at      time.Time               // when the list came; zero: none yet, or dropped by invalidate
	from    time.Time               // when the read of the list began
	gen     uint64                  // counts invalidate: a read begun before one is not kept
	reading *catalogRead            // the read that runs, if any
}

// catalogRead is one read of the app list from the phone.
type catalogRead struct {
	gen   uint64
	began time.Time
	done  chan struct{} // closed once err and kept are set
	err   error
	kept  bool // the list became the catalog's
}

// appList is what the installation proxy says about the installed apps.
type appList struct {
	apps    []driver.App // the apps on the home screen
	byPath  map[string]driver.App
	schemes map[string][]driver.App
}

// fresh reports whether the catalog holds a list that came within ttl.
// c.mu is held.
func (c *appCatalog) fresh(ttl time.Duration) bool {
	return c.apps != nil && !c.at.IsZero() && time.Since(c.at) < ttl
}

// read returns the read of the list that runs, or starts one with browse. A
// read begun before invalidate, or more than ttl ago (one the phone never
// answers), is not joined but left to end on its own. c.mu is held.
func (c *appCatalog) read(ttl time.Duration, browse func() (appList, error)) *catalogRead {
	if r := c.reading; r != nil && r.gen == c.gen && time.Since(r.began) < ttl {
		return r
	}
	r := &catalogRead{gen: c.gen, began: time.Now(), done: make(chan struct{})}
	c.reading = r
	go func() {
		l, err := browse()
		c.mu.Lock()
		r.err = err
		// Not a list read across an install, nor one older than the
		// catalog's (a read that outlasted the one after it).
		if err == nil && r.gen == c.gen && !r.began.Before(c.from) {
			c.apps, c.byPath, c.schemes = l.apps, l.byPath, l.schemes
			c.at, c.from = time.Now(), r.began
			r.kept = true
		}
		if c.reading == r {
			c.reading = nil
		}
		c.mu.Unlock()
		close(r.done)
	}()
	return r
}

// await returns once the catalog holds a list that came within ttl, at once
// when it does; else it waits for a read, the one that runs or a new one
// (read), and for another when that one was not kept (an install or
// uninstall dropped it). waited says it waited.
func (c *appCatalog) await(ctx context.Context, ttl time.Duration, browse func() (appList, error)) (waited bool, err error) {
	for {
		c.mu.Lock()
		if c.fresh(ttl) {
			c.mu.Unlock()
			return waited, nil
		}
		r := c.read(ttl, browse)
		c.mu.Unlock()
		waited = true
		select {
		case <-r.done:
			if r.err != nil {
				return true, r.err
			}
			if r.kept {
				return true, nil
			}
		case <-ctx.Done():
			return true, ctx.Err()
		}
	}
}

// serve reports whether the catalog has a list to answer from at once, and
// how old it is. One older than appCacheTTL is read again in the
// background, by the read that runs or a new one. A catalog never read, or
// dropped by invalidate, has none.
func (c *appCatalog) serve(browse func() (appList, error)) (ok bool, age time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.apps == nil || c.at.IsZero() {
		return false, 0
	}
	age = time.Since(c.at)
	if age >= appCacheTTL {
		c.read(appCacheTTL, browse)
	}
	return true, age
}

// ready returns once the catalog has a list to answer from: at once when it
// has one, which serve reads again in the background when it is older than
// appCacheTTL, else once a read brought one (await).
func (c *appCatalog) ready(ctx context.Context, browse func() (appList, error)) error {
	if ok, _ := c.serve(browse); ok {
		return nil
	}
	_, err := c.await(ctx, appCacheTTL, browse)
	return err
}

// list returns the apps on the home screen, as the catalog has them.
func (c *appCatalog) list() []driver.App {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]driver.App(nil), c.apps...)
}

// invalidate drops the list after an install or uninstall: the next caller
// waits for a new one, and a read begun before is not kept.
func (c *appCatalog) invalidate() {
	c.mu.Lock()
	c.at = time.Time{}
	c.gen++
	c.mu.Unlock()
}

// schemeApps returns the apps that declare a URL scheme.
func (c *appCatalog) schemeApps(scheme string) []driver.App {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]driver.App(nil), c.schemes[scheme]...)
}

const appCacheTTL = 30 * time.Second

// Apps implements driver.Device. It lists the apps a person can open from
// the home screen, through the installation proxy.
func (d *Device) Apps(ctx context.Context) ([]driver.App, error) {
	list, err := d.listApps(ctx)
	return list, d.gone(err)
}

// AppsNow implements driver.AppsNower: the apps from the list as it is
// (catalogNow), one older than appCacheTTL read again in the background.
// The gateway finds the app phone_launch and phone_app name in it, and
// Launch finds it in the same list (resolve).
func (d *Device) AppsNow(ctx context.Context) ([]driver.App, error) {
	c, err := d.catalogNow(ctx)
	if err != nil {
		return nil, d.gone(err)
	}
	return c.list(), nil
}

var _ driver.AppsNower = (*Device)(nil)

// listApps is Apps without marking a dropped connection (gone).
func (d *Device) listApps(ctx context.Context) ([]driver.App, error) {
	c, err := d.catalog(ctx)
	if err != nil {
		return nil, err
	}
	return c.list(), nil
}

// catalog returns the app catalog, refreshed when older than appCacheTTL.
func (d *Device) catalog(ctx context.Context) (*appCatalog, error) {
	return d.catalogWithin(ctx, appCacheTTL)
}

// catalogFresh returns the app catalog read again unless it was read in
// the last appRecheck: for an app installed or updated since.
func (d *Device) catalogFresh(ctx context.Context) (*appCatalog, error) {
	return d.catalogWithin(ctx, appRecheck)
}

// appRecheck is how often at most the catalog is read again for a process
// it does not list.
const appRecheck = 10 * time.Second

// catalogWithin returns the app catalog, read again when older than ttl.
func (d *Device) catalogWithin(ctx context.Context, ttl time.Duration) (*appCatalog, error) {
	c := d.appCache()
	start := time.Now()
	waited, err := c.await(ctx, ttl, d.readAppList)
	if waited {
		lookupsOf(ctx).waited(time.Since(start))
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

// catalogNow returns the app catalog for naming the app on screen, without
// waiting for the phone: a list older than appCacheTTL serves as it is and
// is read again in the background (GitHub issue #276, where each read after
// it expired waited for the phone's whole app list). Only a catalog never
// read, or one an install or uninstall dropped (appsChanged), is waited for.
func (d *Device) catalogNow(ctx context.Context) (*appCatalog, error) {
	c := d.appCache()
	if ok, age := c.serve(d.readAppList); ok {
		if age >= appCacheTTL {
			lookupsOf(ctx).servedOld(age)
		}
		return c, nil
	}
	return d.catalogWithin(ctx, appCacheTTL)
}

// appCache returns the device's app catalog, empty until read. It takes
// appMu, not svcMu: a dial of the inspector or a CoreDevice service holds
// svcMu for seconds without a context, and finding the catalog behind one
// would have the list it serves at once wait for it all the same.
func (d *Device) appCache() *appCatalog {
	d.appMu.Lock()
	defer d.appMu.Unlock()
	if d.apps == nil {
		d.apps = &appCatalog{}
	}
	return d.apps
}

// readAppList reads the app list from the phone (browseFn in tests).
func (d *Device) readAppList() (appList, error) {
	if d.browseFn != nil {
		return d.browseFn()
	}
	return browseApps(d.link())
}

func browseApps(l *link) (appList, error) {
	infos, err := l.appInfos()
	if err != nil {
		return appList{}, fmt.Errorf("list apps: %w", err)
	}
	// The home screen names apps in the phone's language, while the
	// bundle's own name may be English ("WeChat" for 微信): agents and
	// people use the home screen's.
	names, _ := homeScreenNames(l, homeScreenWait)
	return readAppInfos(infos, names), nil
}

// readAppInfos makes the app list from the installation proxy's answer and
// the names the home screen shows, by bundle id.
func readAppInfos(infos []installationproxy.AppInfo, names map[string]string) appList {
	l := appList{byPath: map[string]driver.App{}, schemes: map[string][]driver.App{}}
	declared := map[string][]string{} // scheme -> bundle ids
	all := map[string]driver.App{}
	for _, a := range infos {
		id, _ := a["CFBundleIdentifier"].(string)
		display, _ := a["CFBundleDisplayName"].(string)
		bundle, _ := a["CFBundleName"].(string)
		typ, _ := a["ApplicationType"].(string)
		app := driver.App{ID: id, System: typ != "User"}
		app.Name, app.Aliases = appNames(names[id], display, bundle)
		if path, _ := a["Path"].(string); path != "" && id != "" {
			l.byPath[strings.TrimSuffix(path, "/")] = app
		}
		if id == "" {
			continue
		}
		if visibleApp(a) {
			l.apps = append(l.apps, app)
		}
		all[id] = app
		for _, s := range urlSchemes(a) {
			if !slices.Contains(declared[s], id) {
				declared[s] = append(declared[s], id)
			}
		}
	}
	for s, ids := range declared {
		sort.Strings(ids)
		for _, id := range ids {
			l.schemes[s] = append(l.schemes[s], all[id])
		}
	}
	sort.Slice(l.apps, func(i, j int) bool { return strings.ToLower(l.apps[i].Name) < strings.ToLower(l.apps[j].Name) })
	return l
}

// urlSchemes lists the URL schemes an app declares (CFBundleURLTypes), in
// lowercase: the links iOS opens in it.
func urlSchemes(a installationproxy.AppInfo) []string {
	types, _ := a["CFBundleURLTypes"].([]any)
	var out []string
	for _, t := range types {
		m, _ := t.(map[string]any)
		list, _ := m["CFBundleURLSchemes"].([]any)
		for _, v := range list {
			s, _ := v.(string)
			if s = strings.ToLower(strings.TrimSpace(s)); s != "" && !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

// homeScreenWait bounds reading the home screen's names: the app list
// waits for it, and does without when SpringBoard does not answer.
const homeScreenWait = 3 * time.Second

// homeScreenNames reads the names the home screen shows, by bundle id,
// from SpringBoard's icon layout: apps on its pages, in the dock and in
// folders. Apps only in the App Library are not in it.
func homeScreenNames(l *link, wait time.Duration) (map[string]string, error) {
	type result struct {
		names map[string]string
		err   error
	}
	ch := make(chan result, 1)
	var mu sync.Mutex
	var client io.Closer
	timedOut := false
	go func() {
		layout, err := l.iconLayout(func(c io.Closer) {
			mu.Lock()
			defer mu.Unlock()
			if timedOut {
				c.Close()
				return
			}
			client = c
		})
		if err != nil {
			ch <- result{err: err}
			return
		}
		names := map[string]string{}
		collectIconNames(layout, names, 0)
		ch <- result{names: names}
	}()
	select {
	case r := <-ch:
		return r.names, r.err
	case <-time.After(wait):
		mu.Lock()
		timedOut = true
		if client != nil {
			client.Close() // ends the read that waits
		}
		mu.Unlock()
		return nil, fmt.Errorf("SpringBoard did not answer in %v", wait)
	}
}

// collectIconNames walks an icon layout (pages of icons, folders with
// pages of their own) for icons with a bundle id and a display name.
func collectIconNames(v any, names map[string]string, depth int) {
	if depth > 12 {
		return
	}
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			collectIconNames(e, names, depth+1)
		}
	case map[string]any:
		id, _ := x["bundleIdentifier"].(string)
		name, _ := x["displayName"].(string)
		if id != "" && strings.TrimSpace(name) != "" {
			names[id] = strings.TrimSpace(name)
		}
		for _, e := range x {
			switch e.(type) {
			case []any, map[string]any:
				collectIconNames(e, names, depth+1)
			}
		}
	}
}

// appNames names an app as the phone shows it: by its localized name, in
// the phone's language (the home screen's "微信"), when there is one, else
// by its Info.plist's display name, else its bundle name. The Info.plist's
// name, the same in every language ("WeChat"), stays as an alias when it
// differs, so agents can still find the app by it.
func appNames(localized, display, bundle string) (string, []string) {
	base := strings.TrimSpace(display)
	if base == "" {
		base = strings.TrimSpace(bundle)
	}
	localized = strings.TrimSpace(localized)
	if localized == "" || strings.EqualFold(localized, base) {
		return base, nil
	}
	if base == "" {
		return localized, nil
	}
	return localized, []string{base}
}

// appForExecutable maps a process's executable path to its app.
func (c *appCatalog) appForExecutable(exe string) (driver.App, bool) {
	if strings.HasPrefix(exe, "/System/Library/CoreServices/SpringBoard.app/") {
		return driver.App{ID: springBoard, Name: "Home Screen", System: true}, true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for dir := exe; dir != "/" && dir != "."; {
		i := strings.LastIndex(dir, "/")
		if i <= 0 {
			break
		}
		dir = dir[:i]
		if app, ok := c.byPath[dir]; ok {
			return app, true
		}
		// Paths under /private/var are listed without the /private prefix,
		// or the other way round.
		if app, ok := c.byPath[strings.TrimPrefix(dir, "/private")]; ok {
			return app, true
		}
		if app, ok := c.byPath["/private"+dir]; ok {
			return app, true
		}
	}
	return driver.App{}, false
}

const springBoard = "com.apple.springboard"

const featureListProcesses = "com.apple.coredevice.feature.listprocesses"

// processPaths lists the device's processes as pid -> executable path.
func (d *Device) processPaths(ctx context.Context) (map[uint64]string, error) {
	start := time.Now()
	look := lookupsOf(ctx)
	m, late, err := d.listProcesses(ctx, look)
	look.listed(time.Since(start), err)
	if late {
		look.listLate(err == nil)
	}
	return m, err
}

// procListWait is how long a caller waits for the process list, and
// procListTimeout how long the list itself may take. The list is read
// apart from its caller (procLists): cut short, its exchange would close
// the kept connection to the app service (procConn), and the next list
// would dial again, a round of handshakes through the tunnel. Over a slow
// link that made each list take longer than the wait, so that every list
// was cut and none came: a read waited 5 s for each of the two or three
// lists it asks for, all of them failing, about 10 s a read (GitHub issue
// #330).
var procListWait = 5 * time.Second

const procListTimeout = 20 * time.Second

// procLastKeep is how old the last list that came may be to serve a read
// whose own list did not come in time. A read asks the list for processes
// it sees on screen, which an older list has unless they started since,
// and a process id stays with its process: what an older list says of a
// process stands.
const procLastKeep = 30 * time.Second

var errProcListLate = errors.New("the process list did not come in time")

// procLists runs the process lists apart from their callers. A screen read
// waits for a list under way rather than ask for another, and waits at
// most once (appLookups.late): its other lookups take what has come.
type procLists struct {
	mu     sync.Mutex
	run    *procRun          // the list reads wait for; nil: none under way
	last   map[uint64]string // the last list that came
	lastAt time.Time
}

// procRun is one list read apart: done closes once m or err is set.
type procRun struct {
	done chan struct{}
	m    map[uint64]string
	err  error
}

// listProcesses returns the process list, read apart (procLists), and
// whether the caller's wait ran out. look is the screen read the caller
// is part of, nil for none: such a caller has a list of its own, read now,
// and no older one, as it may act on what it finds (stopping an app).
func (d *Device) listProcesses(ctx context.Context, look *appLookups) (map[uint64]string, bool, error) {
	list := d.procLister() // before the lock: waking the link may take a while
	p := &d.plists
	p.mu.Lock()
	r := p.run
	if r == nil || look == nil {
		r = d.startProcList(list)
		if look != nil {
			p.run = r
		}
	}
	p.mu.Unlock()
	select {
	case <-r.done:
		return r.m, false, r.err
	default:
	}
	wait := procListWait
	if look.waitedLate() {
		wait = 0
	}
	if wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-r.done:
			return r.m, false, r.err
		case <-t.C:
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
	if look != nil {
		p.mu.Lock()
		m, at := p.last, p.lastAt
		p.mu.Unlock()
		if m != nil && time.Since(at) < procLastKeep {
			return m, true, nil
		}
	}
	return nil, true, errProcListLate
}

// procLister returns what reads the process list: the phone's, over the
// link now, unless a test sets procsFn.
func (d *Device) procLister() func(context.Context) (map[uint64]string, error) {
	if d.procsFn != nil {
		return d.procsFn
	}
	l := d.link()
	return func(ctx context.Context) (map[uint64]string, error) {
		out, err := d.procs.list(ctx, l)
		if err != nil {
			return nil, err
		}
		return readProcesses(out), nil
	}
}

// startProcList starts list apart from its caller, with procListTimeout
// for its own deadline.
func (d *Device) startProcList(list func(context.Context) (map[uint64]string, error)) *procRun {
	r := &procRun{done: make(chan struct{})}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), procListTimeout)
		defer cancel()
		m, err := list(ctx)
		p := &d.plists
		p.mu.Lock()
		r.m, r.err = m, err
		if err == nil {
			p.last, p.lastAt = m, time.Now()
		}
		if p.run == r {
			p.run = nil
		}
		p.mu.Unlock()
		close(r.done)
	}()
	return r
}

// readProcesses reads the app service's process list as pid -> executable
// path.
func readProcesses(out map[string]any) map[uint64]string {
	procs, _ := out["processTokens"].([]any)
	m := make(map[uint64]string, len(procs))
	for _, p := range procs {
		t, _ := p.(map[string]any)
		pid := uint64(toInt64(t["processIdentifier"]))
		u, _ := t["executableURL"].(map[string]any)
		rel, _ := u["relative"].(string)
		if pid != 0 && rel != "" {
			m[pid] = executablePath(rel)
		}
	}
	return m
}

// procConn is the connection to the app service that the process list is
// read on, kept from one list to the next: over Wi-Fi a new one costs a
// round of handshakes through the tunnel each time, and a read lists the
// processes for each app that comes to the front. A list asked for while
// another is read goes on a connection of its own, closed after it, so no
// list waits for another.
type procConn struct {
	mu     sync.Mutex
	busy   bool       // a list is read on svc
	closed bool       // the device closed: keep nothing
	l      *link      // the link svc goes through
	svc    *cdService // dials on its first request, and again after one fails

	dial func(goios.DeviceEntry, string) (*xpc.Connection, error) // for tests
}

// list asks the phone for its processes over l.
func (p *procConn) list(ctx context.Context, l *link) (map[string]any, error) {
	p.mu.Lock()
	if p.busy || p.closed {
		p.mu.Unlock()
		svc := p.service(l)
		defer svc.Close()
		return svc.invokeRepeatable(ctx, featureListProcesses, "", nil)
	}
	p.busy = true
	var old *cdService
	if p.svc == nil || p.l != l {
		// A new link (the phone woke from resting): the old connection went
		// with the old tunnel.
		old, p.svc, p.l = p.svc, p.service(l), l
	}
	svc := p.svc
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.busy = false
		var gone *cdService
		if p.closed && p.svc == svc {
			gone, p.svc, p.l = svc, nil, nil // the device closed while it was read
		}
		p.mu.Unlock()
		if gone != nil {
			gone.Close()
		}
	}()
	if old != nil {
		old.Close()
	}
	if svc.connected() {
		out, err := svc.invoke(ctx, featureListProcesses, "", nil)
		var nr *noReplyError
		if !errors.As(err, &nr) {
			return out, err
		}
		// The phone closed the connection while it sat unused (it does,
		// when it locks, say): a new one now, without invokeRepeatable's
		// pause, which is for a service that just restarted.
	}
	return svc.invokeRepeatable(ctx, featureListProcesses, "", nil)
}

// service is a new connection to the app service over l, dialled on its
// first request.
func (p *procConn) service(l *link) *cdService {
	s := coreDevice(l.entry, appService)
	s.dial = p.dial
	return s
}

// take hands over the kept connection for the caller to close, as the
// phone rests or, with closed set, as the device closes: then each list
// goes on a connection of its own. A list read on it now keeps it; once
// the device closed, that list closes it as it ends, so closing does not
// wait for the phone.
func (p *procConn) take(closed bool) *cdService {
	p.mu.Lock()
	defer p.mu.Unlock()
	if closed {
		p.closed = true
	}
	if p.busy {
		return nil
	}
	s := p.svc
	p.svc, p.l = nil, nil
	return s
}

// visibleApp reports whether an app shows on the home screen: user and
// system apps, without hidden or web-clip helpers.
func visibleApp(a installationproxy.AppInfo) bool {
	id, _ := a["CFBundleIdentifier"].(string)
	if id == "" {
		return false
	}
	switch a["ApplicationType"] {
	case "User", "System":
	default:
		return false
	}
	if tags, ok := a["SBAppTags"].([]any); ok {
		for _, t := range tags {
			if s, _ := t.(string); s == "hidden" || s == "SBInternalAppTag" {
				return false
			}
		}
	}
	if b, _ := a["LSApplicationLaunchProhibited"].(bool); b {
		return false
	}
	return true
}

// Launch implements driver.Device. app is a bundle id or a display name; a
// link opens through OpenLink. A running app is brought to the front, not
// restarted.
func (d *Device) Launch(ctx context.Context, app string) error {
	return d.gone(d.launch(ctx, app))
}

// launch is Launch without marking a dropped connection (gone).
func (d *Device) launch(ctx context.Context, app string) error {
	if strings.Contains(app, "://") {
		return fmt.Errorf("launch %q: a link opens with OpenLink: %w", app, driver.ErrUnsupported)
	}
	id, err := d.resolveApp(ctx, app)
	if err != nil {
		return err
	}
	return d.startApp(ctx, id, "")
}

// startApp launches an app, with a link for it to open when link is not "".
func (d *Device) startApp(ctx context.Context, id, link string) error {
	d.clearLastTap()
	d.markInput()
	input, err := launchInput(id, link)
	if err != nil {
		return err
	}
	svc := coreDevice(d.link().entry, appService)
	svc.dial = d.appDial
	defer svc.Close()
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// Launching is safe to repeat (a running app only comes to the
	// front), so a connection that drops before the phone answers is
	// tried again once. A link is not: the app could open it twice.
	invoke := svc.invokeRepeatable
	if link != "" {
		invoke = svc.invoke
	}
	out, err := invoke(c, featureLaunchApplication, "", input)
	d.markLaunched()
	if err != nil {
		return fmt.Errorf("launch %s: %w", id, err)
	}
	d.launchedApp(id) // the inspector walk may scroll web pages (observe.go)
	tok, _ := out["processToken"].(map[string]any)
	d.logs.launched(id, int(toInt64(tok["processIdentifier"])))
	return nil
}

// launchInput is the launch request for an app, with the link the app opens
// when it comes up (payloadURL, as in devicectl's --payload-url).
func launchInput(id, link string) (map[string]any, error) {
	var platform bytes.Buffer
	if err := plist.NewBinaryEncoder(&platform).Encode(map[string]any{}); err != nil {
		return nil, err
	}
	opts := map[string]any{
		"arguments":                     []any{},
		"environmentVariables":          map[string]any{},
		"platformSpecificOptions":       platform.Bytes(),
		"standardIOUsesPseudoterminals": true,
		"startStopped":                  false,
		"terminateExisting":             false,
		"user":                          map[string]any{"active": true},
		"workingDirectory":              nil,
	}
	if link != "" {
		opts["payloadURL"] = map[string]any{"relative": link}
	}
	return map[string]any{
		"applicationSpecifier": map[string]any{
			"bundleIdentifier": map[string]any{"_0": id},
		},
		"options":               opts,
		"standardIOIdentifiers": map[string]any{},
	}, nil
}

// resolveApp turns a bundle id or display name into a bundle id.
func (d *Device) resolveApp(ctx context.Context, app string) (string, error) {
	return d.appCache().resolve(ctx, app, d.readAppList)
}

// resolve turns a bundle id or display name into a bundle id, from the
// list as it is: one older than appCacheTTL serves and is read again in
// the background (serve). An app it lacks, which may have been installed
// since, is looked for again in a list read now, unless the list came
// within appRecheck. Only a catalog never read, or one an install or
// uninstall dropped, is waited for first.
func (c *appCatalog) resolve(ctx context.Context, app string, browse func() (appList, error)) (string, error) {
	app = strings.TrimSpace(app)
	if app == "" {
		return "", fmt.Errorf("no app given: %w", driver.ErrNotFound)
	}
	if err := c.ready(ctx, browse); err != nil {
		return "", err
	}
	if id, ok := c.appID(app); ok {
		return id, nil
	}
	if _, err := c.await(ctx, appRecheck, browse); err != nil {
		return "", err
	}
	if id, ok := c.appID(app); ok {
		return id, nil
	}
	return "", fmt.Errorf("app %q: %w", app, driver.ErrNotFound)
}

// appID finds an app in the catalog (findAppID).
func (c *appCatalog) appID(app string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return findAppID(c.apps, app)
}

// findAppID finds an app by its bundle id, else by its name, an alias (the
// bundle's own name where the home screen's differs) or its bundle id in
// any case.
func findAppID(apps []driver.App, app string) (string, bool) {
	for _, a := range apps {
		if a.ID == app {
			return a.ID, true
		}
	}
	for _, a := range apps {
		if strings.EqualFold(a.Name, app) || strings.EqualFold(a.ID, app) ||
			slices.ContainsFunc(a.Aliases, func(n string) bool { return strings.EqualFold(n, app) }) {
			return a.ID, true
		}
	}
	return "", false
}
