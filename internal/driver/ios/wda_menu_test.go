package ios

import "testing"

// wdaMenuTree is Preview's New Document menu, cut down from what
// WebDriverAgent 16.15.3 sent on the iPhone 17e Simulator (iOS 27.0,
// 390×844 points at 3x, 2026-12-04), without the attributes Pinky does not
// read: each item is a Cell with no label, which WDA calls accessible and
// XCTest does not, holding the item's Button of the same frame.
const wdaMenuTree = `{
 "type": "Application", "label": "Preview", "name": "Preview", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isNativeAccessibilityElement": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844},
 "children": [
  {"type": "Window", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isNativeAccessibilityElement": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
   {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isNativeAccessibilityElement": "0", "rect": {"x": 70, "y": 228, "width": 250, "height": 105}, "children": [
    {"type": "CollectionView", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isNativeAccessibilityElement": "0", "rect": {"x": 70, "y": 228, "width": 250, "height": 845}, "children": [
     {"type": "Cell", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "isNativeAccessibilityElement": "0", "rect": {"x": 70, "y": 238, "width": 250, "height": 43}, "children": [
      {"type": "Button", "label": "New Empty Image", "name": "New Empty Image", "traits": "Button", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "isNativeAccessibilityElement": "1", "rect": {"x": 70, "y": 238, "width": 250, "height": 43}, "children": [
       {"type": "Image", "label": "compose", "name": "square.and.pencil", "rawIdentifier": "square.and.pencil", "traits": "Image", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isNativeAccessibilityElement": "0", "rect": {"x": 99, "y": 248, "width": 22, "height": 21}}
      ]}
     ]},
     {"type": "Cell", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "isNativeAccessibilityElement": "0", "rect": {"x": 70, "y": 280, "width": 250, "height": 43}, "children": [
      {"type": "Button", "label": "New from Clipboard", "name": "New from Clipboard", "traits": "NotEnabled, Button", "isEnabled": "0", "isVisible": "1", "isAccessible": "1", "isNativeAccessibilityElement": "1", "rect": {"x": 70, "y": 280, "width": 250, "height": 43}, "children": [
       {"type": "Image", "label": "Document on a clipboard", "name": "document.on.clipboard", "rawIdentifier": "document.on.clipboard", "traits": "Image", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isNativeAccessibilityElement": "0", "rect": {"x": 99, "y": 289, "width": 22, "height": 25}}
      ]}
     ]}
    ]}
   ]}
  ]}
 ]
}`

// On the Simulator, a read of Preview's New Document menu listed each item
// twice: the item's button, and a button "" of its cell at the same place.
// Each item is listed once, as its button (wdaAccessible).
func TestWDAMenuItemsOnce(t *testing.T) {
	read := func(root *wdaNode) string {
		t.Helper()
		els, _, _ := wdaScreenElements(root, 3, 1170, 2532, wdaTreeApp(root))
		return listing(els)
	}
	const want = `button "New Empty Image" {210 714 750 129}
button "New from Clipboard" {210 840 750 129}`
	if got := read(parseWDATree(t, wdaMenuTree)); got != want {
		t.Errorf("menu:\n%s\nwant:\n%s", got, want)
	}

	// A cell whose first child carries no label still stands for its item.
	root := parseWDATree(t, wdaMenuTree)
	cell := &root.Children[0].Children[0].Children[0].Children[0]
	cell.Children[0] = wdaNode{Type: "Other", Rect: cell.Rect, Visible: true, Accessible: true}
	const unnamed = `button "" {210 714 750 129}
button "New from Clipboard" {210 840 750 129}`
	if got := read(root); got != unnamed {
		t.Errorf("item without a label:\n%s\nwant:\n%s", got, unnamed)
	}
}

// wdaPageUnderMenuTree is Safari showing its menu for a page's file input,
// cut down from what WebDriverAgent 16.15.3 sent on the iPhone 17e
// Simulator (iOS 27.0, 390×844 points at 3x, 2026-12-04), with one of the
// three web views Safari nests: XCTest calls the web view and Safari's
// toolbar under the menu not visible, and the page's elements visible.
const wdaPageUnderMenuTree = `{
 "type": "Application", "label": "Safari", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isNativeAccessibilityElement": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844},
 "children": [
  {"type": "Window", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isNativeAccessibilityElement": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
   {"type": "Other", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "isNativeAccessibilityElement": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
    {"type": "ScrollView", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "isNativeAccessibilityElement": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
     {"type": "WebView", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "isNativeAccessibilityElement": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
      {"type": "Other", "label": "Pinky test page", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isNativeAccessibilityElement": "0", "rect": {"x": 0, "y": 47, "width": 390, "height": 699}, "children": [
       {"type": "Other", "label": "File input test", "value": "1", "traits": "Header", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isNativeAccessibilityElement": "0", "rect": {"x": 8, "y": 68, "width": 374, "height": 39}, "children": [
        {"type": "StaticText", "label": "File input test", "value": "File input test", "traits": "Header, StaticText", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "isNativeAccessibilityElement": "1", "rect": {"x": 8, "y": 69, "width": 189, "height": 37}}
       ]},
       {"type": "Button", "label": "Choose File", "value": "no file selected", "traits": "Button", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "isNativeAccessibilityElement": "1", "rect": {"x": 8, "y": 185, "width": 266, "height": 21}},
       {"type": "Button", "label": "Plain button", "traits": "Button", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "isNativeAccessibilityElement": "1", "rect": {"x": 8, "y": 258, "width": 87, "height": 21}}
      ]}
     ]}
    ]},
    {"type": "Other", "isEnabled": "1", "isVisible": "0", "isAccessible": "0", "isNativeAccessibilityElement": "0", "rect": {"x": 0, "y": 746, "width": 390, "height": 98}, "children": [
     {"type": "Button", "label": "Back", "traits": "Button", "isEnabled": "1", "isVisible": "0", "isAccessible": "1", "isNativeAccessibilityElement": "1", "rect": {"x": 34, "y": 762, "width": 48, "height": 48}},
     {"type": "Button", "label": "Tabs", "traits": "Button", "isEnabled": "1", "isVisible": "0", "isAccessible": "1", "isNativeAccessibilityElement": "1", "rect": {"x": 308, "y": 762, "width": 48, "height": 48}}
    ]}
   ]},
   {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isNativeAccessibilityElement": "0", "rect": {"x": 0, "y": 0, "width": 390, "height": 844}, "children": [
    {"type": "Other", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isNativeAccessibilityElement": "0", "rect": {"x": 16, "y": 185, "width": 250, "height": 146}, "children": [
     {"type": "CollectionView", "isEnabled": "1", "isVisible": "1", "isAccessible": "0", "isNativeAccessibilityElement": "0", "rect": {"x": 16, "y": 185, "width": 250, "height": 844}, "children": [
      {"type": "Cell", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "isNativeAccessibilityElement": "0", "rect": {"x": 16, "y": 195, "width": 250, "height": 42}, "children": [
       {"type": "Button", "label": "Photo Library", "traits": "Button", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "isNativeAccessibilityElement": "1", "rect": {"x": 16, "y": 195, "width": 250, "height": 42}}
      ]},
      {"type": "Cell", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "isNativeAccessibilityElement": "0", "rect": {"x": 16, "y": 237, "width": 250, "height": 42}, "children": [
       {"type": "Button", "label": "Take Photo or Video", "traits": "Button", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "isNativeAccessibilityElement": "1", "rect": {"x": 16, "y": 237, "width": 250, "height": 42}}
      ]},
      {"type": "Cell", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "isNativeAccessibilityElement": "0", "rect": {"x": 16, "y": 279, "width": 250, "height": 42}, "children": [
       {"type": "Button", "label": "Choose File", "traits": "Button", "isEnabled": "1", "isVisible": "1", "isAccessible": "1", "isNativeAccessibilityElement": "1", "rect": {"x": 16, "y": 279, "width": 250, "height": 42}}
      ]}
     ]}
    ]}
   ]}
  ]}
 ]
}`

// On the Simulator, a read of Safari with that menu open listed the page
// under it next to the menu's items. The page is left out with its web
// view, which WDA calls not visible; a web view it calls visible keeps its
// page.
func TestWDAPageUnderMenu(t *testing.T) {
	read := func(root *wdaNode) string {
		t.Helper()
		els, _, _ := wdaScreenElements(root, 3, 1170, 2532, wdaTreeApp(root))
		return listing(els)
	}
	const menu = `button "Photo Library" {48 585 750 126}
button "Take Photo or Video" {48 711 750 126}
button "Choose File" {48 837 750 126}`
	root := parseWDATree(t, wdaPageUnderMenuTree)
	if got := read(root); got != menu {
		t.Errorf("menu over a page:\n%s\nwant:\n%s", got, menu)
	}

	web := &root.Children[0].Children[0].Children[0].Children[0]
	web.Visible = true
	const page = `text "File input test" {24 207 567 111}
button "Choose File, no file selected" {24 555 798 63}
button "Plain button" {24 774 261 63}
` + menu
	if got := read(root); got != page {
		t.Errorf("visible web view:\n%s\nwant:\n%s", got, page)
	}
}
