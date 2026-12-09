package ios

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/driver"
)

// The trees below are cut down from what WebDriverAgent 16.15.3 sent for
// Preview on the iPhone 17e Simulator (iOS 27.0, 390×844 points at 3x,
// 2026-12-04), without the attributes Pinky does not read.

// wdaLaunchScreenTree is Preview's whole tree while its launch screen
// showed, after phone_launch: containers only, none with a label or an
// accessibility element.
const wdaLaunchScreenTree = `{
 "type": "Application", "label": "Preview", "name": "Preview", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844},
 "children": [
  {"type": "Window", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
   {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
    {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
     {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
      {"type": "Other", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
       {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
        {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
         {"type": "Other", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
          {"type": "Other", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}}
         ]},
         {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
          {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
           {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}}
          ]}
         ]}
        ]}
       ]},
       {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 47, "width": 390, "height": 763}}
      ]}
     ]}
    ]}
   ]}
  ]}
 ]
}`

// wdaPreviewTree is Preview's first screen, drawn 1.2 to 1.7 s later: its
// title and two of its buttons, in fewer of the containers around them.
const wdaPreviewTree = `{
 "type": "Application", "label": "Preview", "name": "Preview", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844},
 "children": [
  {"type": "Window", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
   {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
    {"type": "Other", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
     {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
      {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 40, "width": 390, "height": 764}, "children": [
       {"type": "StaticText", "label": "Preview", "name": "Preview", "value": "Preview", "traits": "StaticText", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "rect": {"x": 20, "y": 93, "width": 191, "height": 66}},
       {"type": "Button", "label": "New Document", "name": "New Document", "traits": "Button", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "rect": {"x": 20, "y": 228, "width": 350, "height": 52}, "children": [
        {"type": "StaticText", "label": "New Document", "name": "New Document", "value": "New Document", "traits": "StaticText", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 134, "y": 243, "width": 122, "height": 21}}
       ]},
       {"type": "Button", "label": "Scan Documents", "name": "Scan Documents", "traits": "Button", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "rect": {"x": 20, "y": 290, "width": 350, "height": 52}, "children": [
        {"type": "StaticText", "label": "Scan Documents", "name": "Scan Documents", "value": "Scan Documents", "traits": "StaticText", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 127, "y": 305, "width": 136, "height": 21}}
       ]}
      ]}
     ]}
    ]}
   ]}
  ]}
 ]
}`

// wdaPreviewListing is what a read of wdaPreviewTree lists.
const wdaPreviewListing = `text "Preview" {60 279 573 198}
button "New Document" {60 684 1050 156}
button "Scan Documents" {60 870 1050 156}`

// wdaPreviewApp is WDA's answer for Preview in front.
const wdaPreviewApp = `{"bundleId":"com.apple.Preview","name":"Preview","pid":43604}`

// wdaSafariTree is Safari's tree, cut down from what WebDriverAgent 16.15.3
// sent on the iPhone 17e Simulator (iOS 27.0, 390×844 points at 3x,
// 2026-12-04): page in the innermost of the three web views Safari nests,
// and Safari's toolbar, its address field reading address and its button
// next to it labelled button: Close (stop loading) while a page loads,
// refresh once it has.
func wdaSafariTree(page, address, button string) string {
	return `{
 "type": "Application", "label": "Safari", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844},
 "children": [
  {"type": "Window", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
   {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
    {"type": "ScrollView", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
     {"type": "WebView", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
      {"type": "WebView", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
       {"type": "WebView", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
        ` + page + `
       ]}
      ]}
     ]}
    ]},
    {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 746, "width": 390, "height": 98}, "children": [
     {"type": "Button", "label": "Back", "traits": "NotEnabled, Button", "isEnabled": "0", "isVisible": "1", "isAccessible": "1", "rect": {"x": 34, "y": 762, "width": 48, "height": 48}},
     {"type": "Button", "label": "Page Menu", "traits": "Button", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "rect": {"x": 90, "y": 762, "width": 48, "height": 48}},
     {"type": "TextField", "label": "Address", "value": "` + address + `", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "rect": {"x": 162, "y": 776, "width": 66, "height": 21}},
     {"type": "Button", "label": "` + button + `", "traits": "Button", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "rect": {"x": 269, "y": 776, "width": 19, "height": 21}},
     {"type": "Button", "label": "Tabs", "traits": "Button", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "rect": {"x": 308, "y": 762, "width": 48, "height": 48}}
    ]}
   ]}
  ]}
 ]
}`
}

// wdaPageLoading is what Safari's web view held while the page was still to
// come: one node with no size and nothing in it.
const wdaPageLoading = `{"type": "Other", "isEnabled": "0", "isVisible": "0", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 0, "height": 0}}`

// wdaPageLoaded is the page once it came, with three of its elements.
const wdaPageLoaded = `{"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
         {"type": "Other", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
          {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 47, "width": 390, "height": 844}, "children": [
           {"type": "Other", "label": "Pinky test page", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 47, "width": 390, "height": 896}, "children": [
            {"type": "StaticText", "label": "File input test", "value": "File input test", "traits": "Header, StaticText", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "rect": {"x": 8, "y": 69, "width": 189, "height": 37}},
            {"type": "Button", "label": "Choose File", "value": "no file selected", "traits": "Button", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "rect": {"x": 8, "y": 327, "width": 266, "height": 21}},
            {"type": "Button", "label": "Plain button", "traits": "Button", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "rect": {"x": 8, "y": 401, "width": 87, "height": 21}}
           ]}
          ]}
         ]}
        ]}`

// wdaPageBlank is a blank page (about:blank): nodes the size of the screen
// with nothing in them.
const wdaPageBlank = `{"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
         {"type": "Other", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
          {"type": "Other", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "rect": {"x": 0, "y": 47, "width": 390, "height": 844}, "children": [
           {"type": "Other", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "rect": {"x": 0, "y": 47, "width": 391, "height": 699}}
          ]}
         ]}
        ]}`

// wdaSafariApp is WDA's answer for Safari in front.
const wdaSafariApp = `{"bundleId":"com.apple.mobilesafari","name":"Safari","pid":51234}`

// startTimes sets the waits for an app that lists nothing yet, for a test.
func startTimes(t *testing.T, wait, late, poll time.Duration) {
	t.Helper()
	w, l, p := wdaStartWait, wdaStartLate, wdaStartPoll
	wdaStartWait, wdaStartLate, wdaStartPoll = wait, late, poll
	t.Cleanup(func() { wdaStartWait, wdaStartLate, wdaStartPoll = w, l, p })
}

// startingWDA is a WebDriverAgent with an app coming up: /source answers
// its trees one after the other, and the last one from then on, each after
// its time in slow (by its place in trees). The rest is f's.
type startingWDA struct {
	f       *fakeWDA
	mu      sync.Mutex
	trees   []string
	slow    map[int]time.Duration
	sources int // /source requests
}

func (s *startingWDA) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/source") {
		s.f.ServeHTTP(w, r)
		return
	}
	s.mu.Lock()
	tree, wait := s.trees[min(s.sources, len(s.trees)-1)], s.slow[s.sources]
	s.sources++
	s.mu.Unlock()
	if wait > 0 {
		select {
		case <-time.After(wait):
		case <-r.Context().Done():
			return
		}
	}
	fmt.Fprintf(w, `{"value":%s}`, tree)
}

// served is how many trees it was asked for.
func (s *startingWDA) served() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sources
}

// phone_launch of Preview on the iPhone 17e Simulator (iOS 27.0,
// 2026-12-04): WDA's activate returned with Preview's launch screen in
// front, and the read after it listed nothing, OCR only the status bar.
// Now a read that finds an app just come to the front listing nothing
// waits until it lists something, and reads the screen again.
func TestWDAReadWaitsForAnAppComingUp(t *testing.T) {
	startTimes(t, 2*time.Second, 2*time.Second, 10*time.Millisecond)
	home := wdaApp{BundleID: springBoard, PID: 60}
	for _, c := range []struct {
		what    string
		before  wdaApp // the app the read before showed
		locked  bool
		want    string // what the read lists
		sources int    // the trees it asked for
	}{
		// From the home screen: phone_launch, or a tap on the app's icon.
		{"launched", home, false, wdaPreviewListing, 4},
		// The same app in another process: LaunchLocale quits it first.
		{"started again", wdaApp{BundleID: "com.apple.Preview", Name: "Preview", PID: 41000}, false, wdaPreviewListing, 4},
		// The read before showed it in this process, listing nothing: an
		// app that never lists anything, such as a game, is not waited for
		// on each read.
		{"read before", wdaApp{BundleID: "com.apple.Preview", Name: "Preview", PID: 43604}, false, "", 1},
		// The lock screen in front.
		{"locked", home, true, "", 1},
	} {
		t.Run(c.what, func(t *testing.T) {
			f := &startingWDA{f: &fakeWDA{app: wdaPreviewApp, locked: c.locked},
				trees: []string{wdaLaunchScreenTree, wdaLaunchScreenTree, wdaPreviewTree}}
			srv := httptest.NewServer(f)
			defer srv.Close()
			d := &WDADevice{c: newWDAURL(srv.URL, ""), width: 1170, height: 2532, scale: 3}
			defer d.trees.close()
			d.trees.sawApp(c.before)
			s, err := d.Observe(context.Background(), driver.ObserveOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got := listing(s.Elements); got != c.want {
				t.Errorf("elements:\n%s\nwant:\n%s", got, c.want)
			}
			if s.Locked != c.locked {
				t.Errorf("locked %v", s.Locked)
			}
			if n := f.served(); n != c.sources {
				t.Errorf("asked for %d trees, want %d", n, c.sources)
			}
		})
	}
}

// On the Simulator, the tree asked for while Preview drew its first screen
// took 2.4 to 2.8 s, and came after wdaStartWait: the read waits for it,
// wdaStartLate at most. A tree that takes longer is left to the next read,
// which takes it when it comes instead of asking again.
func TestWDAReadWaitsForASlowFirstTree(t *testing.T) {
	startTimes(t, 100*time.Millisecond, time.Second, 10*time.Millisecond)
	read := func(f *startingWDA) *WDADevice {
		t.Helper()
		srv := httptest.NewServer(f)
		t.Cleanup(srv.Close)
		d := &WDADevice{c: newWDAURL(srv.URL, ""), width: 1170, height: 2532, scale: 3}
		t.Cleanup(d.trees.close)
		d.trees.sawApp(wdaApp{BundleID: springBoard, PID: 60})
		return d
	}
	observe := func(what string, d *WDADevice, want string) time.Duration {
		t.Helper()
		start := time.Now()
		s, err := d.Observe(context.Background(), driver.ObserveOptions{})
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got := listing(s.Elements); got != want {
			t.Fatalf("%s: elements:\n%s\nwant:\n%s", what, got, want)
		}
		return time.Since(start)
	}
	trees := []string{wdaLaunchScreenTree, wdaLaunchScreenTree, wdaPreviewTree}

	// The first screen's tree, asked for within wdaStartWait, takes
	// 400 ms.
	f := &startingWDA{f: &fakeWDA{app: wdaPreviewApp}, trees: trees, slow: map[int]time.Duration{2: 400 * time.Millisecond}}
	if took := observe("slow", read(f), wdaPreviewListing); took < 400*time.Millisecond {
		t.Errorf("slow: the read took %v", took)
	}
	if n := f.served(); n != 4 {
		t.Errorf("slow: asked for %d trees, want 4", n)
	}

	// It takes a second, longer than wdaStartWait and wdaStartLate.
	startTimes(t, 100*time.Millisecond, 100*time.Millisecond, 10*time.Millisecond)
	f = &startingWDA{f: &fakeWDA{app: wdaPreviewApp}, trees: trees, slow: map[int]time.Duration{2: time.Second}}
	d := read(f)
	if took := observe("too slow", d, ""); took > 700*time.Millisecond {
		t.Errorf("too slow: the read took %v", took)
	}
	observe("the next read", d, wdaPreviewListing)
	if n := f.served(); n != 3 {
		t.Errorf("too slow: asked for %d trees, want 3", n)
	}
}

// An app that lists nothing for good, such as a game, costs one wait when
// it comes to the front: wdaStartWait when its trees come at once, and at
// most half of what the read's context has left. The reads after it do not
// wait.
func TestWDAReadWaitsOnceForAnAppListingNothing(t *testing.T) {
	startTimes(t, 300*time.Millisecond, 5*time.Second, 10*time.Millisecond)
	f := &startingWDA{f: &fakeWDA{app: `{"bundleId":"com.example.game","name":"Game","pid":9}`},
		trees: []string{wdaLaunchScreenTree}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	d := &WDADevice{c: newWDAURL(srv.URL, ""), width: 1170, height: 2532, scale: 3}
	defer d.trees.close()
	d.trees.sawApp(wdaApp{BundleID: springBoard, PID: 60})
	read := func(ctx context.Context, what string) (time.Duration, int) {
		t.Helper()
		start, before := time.Now(), f.served()
		s, err := d.Observe(ctx, driver.ObserveOptions{})
		if err != nil || len(s.Elements) != 0 || s.App.ID != "com.example.game" {
			t.Fatalf("%s: %v\n%s", what, err, s.Render())
		}
		return time.Since(start), f.served() - before
	}

	if took, n := read(context.Background(), "come to the front"); took < wdaStartWait || took > wdaStartWait+2*time.Second || n < 2 {
		t.Fatalf("come to the front: the read took %v and asked for %d trees", took, n)
	}
	if took, n := read(context.Background(), "read again"); took >= wdaStartWait || n != 1 {
		t.Fatalf("read again: the read took %v and asked for %d trees", took, n)
	}

	// Started again, with a read that has a second left: it waits about
	// half of that, and leaves the rest.
	startTimes(t, 10*time.Second, 10*time.Second, 10*time.Millisecond)
	f.f.mu.Lock()
	f.f.app = `{"bundleId":"com.example.game","name":"Game","pid":10}`
	f.f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if took, n := read(ctx, "a second left"); took < 400*time.Millisecond || took > 900*time.Millisecond || n < 2 {
		t.Fatalf("a second left: the read took %v and asked for %d trees", took, n)
	}
}

// safariToolbar is what a read lists of Safari's toolbar in wdaSafariTree.
func safariToolbar(address, button string) string {
	return `button "Back" {102 2286 144 144}
button "Page Menu" {270 2286 144 144}
input "Address, ` + address + `" {486 2328 198 63}
button "` + button + `" {807 2328 57 63}
button "Tabs" {924 2286 144 144}`
}

// The pages of wdaSafariTree, and whether each is still to come.
func TestWDAPageToCome(t *testing.T) {
	loading := wdaSafariTree(wdaPageLoading, `\u200e127.0.0.1`, "Close")
	for _, c := range []struct {
		what, tree string
		want       bool
	}{
		{"loading", loading, true},
		{"loaded", wdaSafariTree(wdaPageLoaded, `\u200e127.0.0.1`, "refresh"), false},
		{"blank", wdaSafariTree(wdaPageBlank, "about:blank", "refresh"), false},
		{"no web view", wdaLaunchScreenTree, false},
		{"a page under a menu", wdaPageUnderMenuTree, false},
	} {
		if got := wdaPageToCome(parseWDATree(t, c.tree)); got != c.want {
			t.Errorf("%s: %v, want %v", c.what, got, c.want)
		}
	}

	// The innermost web view, not visible: under a menu or a sheet.
	root := parseWDATree(t, loading)
	inner := &root.Children[0].Children[0].Children[0].Children[0].Children[0].Children[0]
	inner.Visible = false
	if wdaPageToCome(root) {
		t.Error("a web view not visible holds a page to come")
	}
	// A node with no size that holds the page.
	inner.Visible = true
	inner.Children[0].Children = []wdaNode{{Type: "StaticText", Visible: true, Accessible: true, Rect: wdaRect{X: 8, Y: 69, Width: 189, Height: 37}}}
	if wdaPageToCome(root) {
		t.Error("a node with no size holding the page is a page to come")
	}
	// A web view with nothing in it.
	inner.Children = nil
	if wdaPageToCome(root) {
		t.Error("an empty web view holds a page to come")
	}
	if wdaPageToCome(nil) {
		t.Error("no tree holds a page to come")
	}
}

// phone_launch of a web link with Safari not running, on the iPhone 17e
// Simulator (iOS 27.0, 2026-12-04): Safari came to the front with its
// toolbar listed and the page still to come, and the read listed the
// toolbar alone. Now a read that finds an app just come to the front with a
// page still to come waits for the page too, and reads the screen again.
func TestWDAReadWaitsForAPageToCome(t *testing.T) {
	startTimes(t, 2*time.Second, 2*time.Second, 10*time.Millisecond)
	loading := wdaSafariTree(wdaPageLoading, `\u200e127.0.0.1`, "Close")
	loaded := wdaSafariTree(wdaPageLoaded, `\u200e127.0.0.1`, "refresh")
	page := `text "File input test" {24 207 567 111}
button "Choose File, no file selected" {24 981 798 63}
button "Plain button" {24 1203 261 63}
` + safariToolbar(`\u200e127.0.0.1`, "refresh")
	home := wdaApp{BundleID: springBoard, PID: 60}
	for _, c := range []struct {
		what    string
		before  wdaApp // the app the read before showed
		trees   []string
		want    string // what the read lists
		sources int    // the trees it asked for
	}{
		// From the home screen.
		{"launched", home, []string{loading, loading, loading, loaded}, page, 5},
		// The read before showed Safari in this process: a page Safari
		// loads in front is the settle's to wait for.
		{"read before", wdaApp{BundleID: "com.apple.mobilesafari", Name: "Safari", PID: 51234},
			[]string{loading, loading, loaded}, safariToolbar(`\u200e127.0.0.1`, "Close"), 1},
		// A blank page is no page to come.
		{"blank", home, []string{wdaSafariTree(wdaPageBlank, "about:blank", "refresh")},
			safariToolbar("about:blank", "refresh"), 1},
	} {
		t.Run(c.what, func(t *testing.T) {
			f := &startingWDA{f: &fakeWDA{app: wdaSafariApp}, trees: c.trees}
			srv := httptest.NewServer(f)
			defer srv.Close()
			d := &WDADevice{c: newWDAURL(srv.URL, ""), width: 1170, height: 2532, scale: 3}
			defer d.trees.close()
			d.trees.sawApp(c.before)
			s, err := d.Observe(context.Background(), driver.ObserveOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got := listing(s.Elements); got != c.want {
				t.Errorf("elements:\n%s\nwant:\n%s", got, c.want)
			}
			if n := f.served(); n != c.sources {
				t.Errorf("asked for %d trees, want %d", n, c.sources)
			}
		})
	}

	// A page that does not come in time leaves the read what it listed,
	// once: the next read does not wait.
	startTimes(t, 100*time.Millisecond, 100*time.Millisecond, 10*time.Millisecond)
	f := &startingWDA{f: &fakeWDA{app: wdaSafariApp}, trees: []string{loading}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	d := &WDADevice{c: newWDAURL(srv.URL, ""), width: 1170, height: 2532, scale: 3}
	defer d.trees.close()
	d.trees.sawApp(home)
	for i, wait := range []bool{true, false} {
		before := f.served()
		s, err := d.Observe(context.Background(), driver.ObserveOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got, want := listing(s.Elements), safariToolbar(`\u200e127.0.0.1`, "Close"); got != want {
			t.Errorf("read %d: elements:\n%s\nwant:\n%s", i, got, want)
		}
		if n := f.served() - before; (n > 1) != wait {
			t.Errorf("read %d asked for %d trees", i, n)
		}
	}
}
