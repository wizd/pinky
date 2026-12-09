package ios

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DIYgod/pinky/internal/driver"
	"github.com/DIYgod/pinky/internal/screen"
)

// The trees below are cut down from what WebDriverAgent 16.15.3 sent for
// Settings on the iPhone 17e Simulator (iOS 27.0, 390×844 points at 3x),
// without the attributes Pinky does not read. XCTest's snapshot holds some
// elements twice under one parent: the same accessibility element, which
// WDA's element queries found under one uid.

// wdaSearchFieldTree is Settings' home screen: the search field at the
// bottom holds its Dictate button twice, the magnifying glass between.
const wdaSearchFieldTree = `{
 "type": "Application", "label": "Settings", "name": "Settings", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844},
 "children": [
  {"type": "Window", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
   {"type": "Toolbar", "label": "Toolbar", "name": "Toolbar", "rawIdentifier": "Toolbar", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
    {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 28, "y": 768, "width": 334, "height": 48}, "children": [
     {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 28, "y": 778, "width": 334, "height": 28}, "children": [
      {"type": "SearchField", "label": "Search", "name": "Search", "value": "Search", "placeholderValue": "Search", "traits": "SearchField", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "isFocused": "0", "rect": {"x": 28, "y": 778, "width": 334, "height": 28}, "children": [
       {"type": "Button", "label": "Dictate", "name": "Dictate", "rawIdentifier": "Dictate", "traits": "Button", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isFocused": "0", "rect": {"x": 329, "y": 781, "width": 18, "height": 22}},
       {"type": "Image", "label": "Search", "name": "magnifyingglass", "rawIdentifier": "magnifyingglass", "traits": "Image", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isFocused": "0", "rect": {"x": 40, "y": 782, "width": 21, "height": 20}},
       {"type": "Button", "label": "Dictate", "name": "Dictate", "rawIdentifier": "Dictate", "traits": "Button", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isFocused": "0", "rect": {"x": 329, "y": 781, "width": 18, "height": 22}}
      ]}
     ]}
    ]}
   ]}
  ]}
 ]
}`

// wdaKeyboardTree is the keyboard's window with Settings' search field
// focused: the dictation key beside the keyboard twice, with the text
// inside it, and a padding key at each end of each row of keys, of no
// size, which read the same and are other elements (other uids). One
// letter key of each row is left.
const wdaKeyboardTree = `{
 "type": "Application", "label": "Settings", "name": "Settings", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844},
 "children": [
  {"type": "Window", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
   {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 543, "width": 390, "height": 301}, "children": [
    {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 560, "width": 390, "height": 226}, "children": [
     {"type": "Keyboard", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 560, "width": 390, "height": 226}, "children": [
      {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 560, "width": 390, "height": 226}, "children": [
       {"type": "Other", "name": "UIKeyboardLayoutStar Preview", "rawIdentifier": "UIKeyboardLayoutStar Preview", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "rect": {"x": 0, "y": 560, "width": 390, "height": 226}, "children": [
        {"type": "Key", "label": "Padding-Left", "name": "Padding-Left", "traits": "PlaysSound, KeyboardKey", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "rect": {"x": 0, "y": 560, "width": 0, "height": 0}},
        {"type": "Key", "label": "Q", "name": "Q", "traits": "PlaysSound, KeyboardKey", "isEnabled": "1", "isVisible": "0", "isAccessible": "1", "rect": {"x": 4, "y": 567, "width": 39, "height": 54}},
        {"type": "Key", "label": "Padding-Right", "name": "Padding-Right", "traits": "PlaysSound, KeyboardKey", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "rect": {"x": 0, "y": 560, "width": 0, "height": 0}},
        {"type": "Key", "label": "Padding-Left", "name": "Padding-Left", "traits": "PlaysSound, KeyboardKey", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "rect": {"x": 0, "y": 560, "width": 0, "height": 0}},
        {"type": "Key", "label": "A", "name": "A", "traits": "PlaysSound, KeyboardKey", "isEnabled": "1", "isVisible": "0", "isAccessible": "1", "rect": {"x": 23, "y": 621, "width": 39, "height": 54}},
        {"type": "Key", "label": "Padding-Right", "name": "Padding-Right", "traits": "PlaysSound, KeyboardKey", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "rect": {"x": 0, "y": 560, "width": 0, "height": 0}},
        {"type": "Key", "label": "Padding-Left", "name": "Padding-Left", "traits": "PlaysSound, KeyboardKey", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "rect": {"x": 0, "y": 560, "width": 0, "height": 0}},
        {"type": "Key", "label": "Z", "name": "Z", "traits": "PlaysSound, KeyboardKey", "isEnabled": "1", "isVisible": "0", "isAccessible": "1", "rect": {"x": 61, "y": 675, "width": 40, "height": 54}},
        {"type": "Key", "label": "Padding-Right", "name": "Padding-Right", "traits": "PlaysSound, KeyboardKey", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "rect": {"x": 0, "y": 560, "width": 0, "height": 0}}
       ]}
      ]}
     ]}
    ]},
    {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "rect": {"x": 0, "y": 560, "width": 390, "height": 284}, "children": [
     {"type": "Button", "label": "Dictate", "name": "dictation", "rawIdentifier": "dictation", "traits": "KeyboardKey, Button", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isFocused": "0", "rect": {"x": 313, "y": 775, "width": 69, "height": 70}, "children": [
      {"type": "StaticText", "traits": "StaticText", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "isFocused": "0", "rect": {"x": 313, "y": 775, "width": 1, "height": 1}}
     ]},
     {"type": "Button", "label": "Dictate", "name": "dictation", "rawIdentifier": "dictation", "traits": "KeyboardKey, Button", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isFocused": "0", "rect": {"x": 313, "y": 775, "width": 69, "height": 70}, "children": [
      {"type": "StaticText", "traits": "StaticText", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "isFocused": "0", "rect": {"x": 313, "y": 775, "width": 1, "height": 1}}
     ]}
    ]}
   ]}
  ]}
 ]
}`

func parseWDATree(t *testing.T, s string) *wdaNode {
	t.Helper()
	var n wdaNode
	if err := json.Unmarshal([]byte(s), &n); err != nil {
		t.Fatal(err)
	}
	return &n
}

// outline writes a tree one node a line, its type and label, indented by
// depth.
func outline(n *wdaNode) string {
	var b strings.Builder
	var walk func(n *wdaNode, depth int)
	walk = func(n *wdaNode, depth int) {
		b.WriteString(strings.Repeat(" ", depth) + n.Type)
		if l := strOr(n.Label); l != "" {
			b.WriteString(" " + l)
		}
		b.WriteString("\n")
		for i := range n.Children {
			walk(&n.Children[i], depth+1)
		}
	}
	walk(n, 0)
	return b.String()
}

// listing writes elements one a line: role, label and bounds.
func listing(els []screen.Element) string {
	var lines []string
	for _, e := range els {
		lines = append(lines, fmt.Sprintf("%s %q %v", e.Role, e.Label, e.Bounds))
	}
	return strings.Join(lines, "\n")
}

func TestDropRepeats(t *testing.T) {
	// The search field's Dictate button, repeated after the magnifying
	// glass, stays once, in its place.
	root := parseWDATree(t, wdaSearchFieldTree)
	dropRepeats(root)
	want := `Application Settings
 Window
  Toolbar Toolbar
   Other
    Other
     SearchField Search
      Button Dictate
      Image Search
`
	if got := outline(root); got != want {
		t.Errorf("search field:\n%s\nwant:\n%s", got, want)
	}

	// The dictation key and the text inside it: once. The padding keys,
	// alike but of no size, stay.
	root = parseWDATree(t, wdaKeyboardTree)
	dropRepeats(root)
	want = `Application Settings
 Window
  Other
   Other
    Keyboard
     Other
      Other
       Key Padding-Left
       Key Q
       Key Padding-Right
       Key Padding-Left
       Key A
       Key Padding-Right
       Key Padding-Left
       Key Z
       Key Padding-Right
   Other
    Button Dictate
     StaticText
`
	if got := outline(root); got != want {
		t.Errorf("keyboard:\n%s\nwant:\n%s", got, want)
	}
	els, kb, _ := wdaScreenElements(root, 3, 1170, 2532, wdaTreeApp(root))
	if got, want := listing(els), `button "Dictate" {939 2325 207 207}`; !kb || got != want {
		t.Errorf("keyboard shown %v, elements:\n%s\nwant:\n%s", kb, got, want)
	}

	// Look-alikes that are other elements stay: two containers without a
	// name in one place (as in Reminders on the same Simulator, other
	// uids), named elements that only overlap, and named elements alike
	// but for their value or what they hold.
	empty := wnode("Other", "", 38, 754, 314, 52, false)
	on, off := wnode("Switch", "Wi-Fi", 0, 100, 390, 44, true), wnode("Switch", "Wi-Fi", 0, 100, 390, 44, true)
	on.Value, off.Value = "1", "0"
	app := wnode("Application", "App", 0, 0, 390, 844, false,
		wnode("Other", "", 38, 754, 314, 52, false, empty, empty),
		wnode("Button", "Edit", 300, 50, 80, 44, true),
		wnode("Button", "Done", 300, 50, 80, 44, true),
		on, off,
		wnode("Cell", "Inbox", 0, 150, 390, 44, true, wnode("StaticText", "3", 350, 160, 20, 20, true)),
		wnode("Cell", "Inbox", 0, 150, 390, 44, true, wnode("StaticText", "4", 350, 160, 20, 20, true)))
	root = &app
	want = outline(root)
	dropRepeats(root)
	if got := outline(root); got != want {
		t.Errorf("look-alikes:\n%s\nwant:\n%s", got, want)
	}
	if v := root.Children[3].Value; v != "1" {
		t.Errorf("first switch's value %v", v)
	}
}

// The report: on the WDA path, Settings' home screen listed the search
// field's Dictate button twice, at {987 2343 54 66}, under two refs, where
// the iOS 27 path lists it once. Reads take the tree through sourceNow:
// the button is listed once, under the ref a read without the repeat
// gives it.
func TestWDAObserveListsARepeatOnce(t *testing.T) {
	f := &fakeWDA{app: `{"bundleId":"com.apple.Preferences","name":"Settings","pid":8}`, source: wdaSearchFieldTree}
	srv := httptest.NewServer(f)
	defer srv.Close()
	d := &WDADevice{c: newWDAURL(srv.URL, ""), width: 1170, height: 2532, scale: 3}
	refs := screen.NewRefs()
	read := func() *screen.Screen {
		t.Helper()
		s, err := d.Observe(context.Background(), driver.ObserveOptions{})
		if err != nil {
			t.Fatal(err)
		}
		refs.Assign(s)
		return s
	}
	s := read()
	want := `input "Search" {84 2334 1002 84}
button "Dictate" {987 2343 54 66}`
	if got := listing(s.Elements); got != want {
		t.Fatalf("elements:\n%s\nwant:\n%s", got, want)
	}

	once := parseWDATree(t, wdaSearchFieldTree)
	field := &once.Children[0].Children[0].Children[0].Children[0].Children[0]
	field.Children = field.Children[:2]
	b, err := json.Marshal(once)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.source = string(b)
	f.mu.Unlock()
	s2 := read()
	if got := listing(s2.Elements); got != want {
		t.Fatalf("without the repeat, elements:\n%s\nwant:\n%s", got, want)
	}
	for i := range s.Elements {
		if s.Elements[i].Ref != s2.Elements[i].Ref {
			t.Errorf("%q: ref [%d] with the repeat, [%d] without", s.Elements[i].Label, s.Elements[i].Ref, s2.Elements[i].Ref)
		}
	}
}
