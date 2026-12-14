package ios

import (
	"reflect"
	"strings"
	"testing"

	"github.com/DIYgod/pinky/internal/screen"
)

// kbKey is a key as WDA lists it: its type, label, frame in points and
// traits.
type kbKey struct {
	typ, label string
	x, y, w    float64
	traits     string
}

// pinyinKeys are the keys of iOS's 26-key Pinyin keyboard in the tree's
// order, as XCTest read them on an iPhone 16 Simulator with iOS 27.0
// (393x852 points): every key plays a click. Their box is (4,575) to
// (391,791), the return key 搜索 at its bottom right.
func pinyinKeys() []kbKey {
	const key = "PlaysSound, KeyboardKey"
	var keys []kbKey
	row := func(y float64, letters string, xs ...float64) {
		for i, l := range strings.Split(letters, "") {
			keys = append(keys, kbKey{"Key", l, xs[i], y, 39, key})
		}
	}
	row(575, "qwertyuiop", 4, 43, 81, 120, 159, 197, 236, 274, 313, 352)
	row(629, "asdfghjkl", 23, 62, 100, 139, 178, 216, 255, 294, 332)
	keys = append(keys, kbKey{"Button", "shift", 4, 683, 51, key + ", Button"})
	row(683, "zxcvbnm", 62, 100, 139, 178, 216, 255, 294)
	return append(keys,
		kbKey{"Key", "删除", 340, 683, 51, key},
		kbKey{"Key", "数字", 4, 737, 49, key},
		kbKey{"Button", "表情符号", 52, 737, 49, key + ", Button"},
		kbKey{"Key", "space", 100, 737, 194, key},
		kbKey{"Button", "搜索", 294, 737, 97, key + ", NotEnabled, Button"})
}

// pinyinBox is the box of pinyinKeys in pixels, at 3x.
var pinyinBox = screen.Rect{X: 12, Y: 1725, W: 1161, H: 648}

// searchPage is WeChat's search page with the Pinyin keyboard up, as iOS 27
// first pushes it (GitHub issue #269): no types, and the keys in the app's
// own process with no Keyboard element over them. typed adds what typing n
// brings: the text in the box and the suggestion bar, whose candidates are
// keyboard keys that play no click. keyboardType gives the keys' container
// the type a later push or a walk gives it.
func searchPage(typed, keyboardType bool) []raxElement {
	const app = 10
	els := []raxElement{{Object: &axpObject{PID: app, ID: 1, IsApp: true}, Parent: -1, Label: "WeChat",
		Frame: axpRect{0, 0, 393, 852}, HasFrame: true, Enabled: true, Visible: true}}
	add := func(parent, role int, traits uint64, label, value string, f axpRect) int {
		els = append(els, raxElement{Object: &axpObject{PID: app, ID: uint64(len(els) + 1)}, Parent: parent,
			AXRole: role, Traits: traits, Label: label, Value: value,
			Frame: f, HasFrame: true, IsElement: true, Enabled: true, Visible: true})
		return len(els) - 1
	}
	field := add(0, axpRoleTextField, traitSearchField, "", "", axpRect{8, 72, 320, 36})
	els[field].Focused = true
	if typed {
		els[field].Value = "n"
	} else {
		add(0, axpRoleText, traitStaticText, "搜索本地或网络结果", "", axpRect{40, 79, 240, 22})
	}
	add(0, axpRoleButton, traitButton, "取消", "", axpRect{336, 72, 49, 36})
	add(0, axpRoleButton, traitButton, "朋友圈", "", axpRect{40, 200, 90, 40})
	add(0, axpRoleButton, traitButton, "音乐", "", axpRect{40, 640, 90, 40}) // behind the keyboard
	if typed {
		bar := add(0, axpRoleOther, 0, "", "", axpRect{0, 523, 348, 45})
		els[bar].IsElement = false
		add(bar, axpRoleButton, traitKeyboardKey|traitButton, "你, 你们的你", "", axpRect{1, 523, 41, 45})
		add(bar, axpRoleButton, traitKeyboardKey|traitButton, "能, 可能的能", "", axpRect{42, 523, 41, 45})
	}
	kb := add(0, axpRoleOther, 0, "", "", axpRect{0, 568, 393, 226})
	els[kb].IsElement = false
	if keyboardType {
		els[kb].Type = xcKeyboard
	}
	for _, k := range pinyinKeys() {
		traits := wdaTraits(k.traits)
		if typed && k.label == "搜索" {
			traits &^= traitNotEnabled
		}
		add(kb, axpRoleButton, traits, k.label, "", axpRect{k.x, k.y, k.w, 54})
	}
	add(0, axpRoleButton, traitKeyboardKey|traitButton, "Next keyboard", "English (US)", axpRect{8, 783, 69, 70})
	add(0, axpRoleButton, traitKeyboardKey|traitButton, "Dictate", "", axpRect{316, 783, 69, 70})
	return els
}

func labelsOf(els []screen.Element) []string {
	var out []string
	for _, e := range els {
		out = append(out, e.Label)
	}
	return out
}

// GitHub issue #269: on iOS 27, WeChat's search listed the Pinyin
// keyboard's keys as its own buttons. Its keys only mark the keyboard as
// shown now, their box is its frame, and what it covers is left out, as
// with a Keyboard element; the suggestion bar and the globe and dictation
// buttons stay listed, as they do beside one.
func TestSystemKeysFirstPush(t *testing.T) {
	for _, typed := range []bool{false, true} {
		want := []string{"", "搜索本地或网络结果", "取消", "朋友圈", "Next keyboard, English (US)", "Dictate"}
		if typed {
			want = []string{"n", "取消", "朋友圈", "你, 你们的你", "能, 可能的能", "Next keyboard, English (US)", "Dictate"}
		}
		els := searchPage(typed, false)
		if n := len(systemKeys(els)); n != len(pinyinKeys()) {
			t.Errorf("typed %v: %d keys, want %d", typed, n, len(pinyinKeys()))
		}
		got, keyboard, kb := raxScreenElements(els, 3, 1179, 2556, "com.tencent.xin")
		if !keyboard || kb != pinyinBox || !reflect.DeepEqual(labelsOf(got), want) {
			t.Errorf("typed %v: keyboard %v at %v, elements %q; want the keyboard at %v and %q", typed, keyboard, kb, labelsOf(got), pinyinBox, want)
		}
		// A tree that types the keys' container lists the same.
		typedTree, keyboard2, kb2 := raxScreenElements(searchPage(typed, true), 3, 1179, 2556, "com.tencent.xin")
		if !keyboard2 || kb2 != kb || !reflect.DeepEqual(typedTree, got) {
			t.Errorf("typed %v: with a Keyboard element, keyboard %v at %v, %q", typed, keyboard2, kb2, labelsOf(typedTree))
		}
	}
}

// What an app draws as keys of its own stays listed, as does a page's own
// keyboard in a browser.
func TestSystemKeysAppKeys(t *testing.T) {
	const click, button = traitKeyboardKey | traitPlaysSound | traitButton, traitKeyboardKey | traitButton
	split := func(s string) []string { return strings.Split(s, "") }
	for _, c := range []struct {
		name   string
		labels []string
		traits uint64
		web    bool
	}{
		{"a calculator keypad", []string{"7", "8", "9", "×", "4", "5", "6", "−", "1", "2", "3", "+", "0", ".", "="}, click, false},
		{"a programmer calculator's hex keys", split("ABCDEF0123456789"), click, false},
		{"a PIN pad", split("1234567890"), click, false},
		{"a game's letter tiles", split("RSLTNEAIPO"), click, false},
		{"a game's alphabet", split("ABCDEFGHIJKLMNOPQRSTUVWXYZ"), click, false},
		{"an app's own keyboard", append(split("QWERTYUIOPASDFGHJKL"), append([]string{"ENTER"}, append(split("ZXCVBNM"), "⌫")...)...), button, false},
		{"a page's own keyboard", split("QWERTYUIOPASDFGHJKLZXCVBNM"), click, true},
	} {
		const app, page = 10, 30
		els := []raxElement{{Object: &axpObject{PID: app, ID: 1, IsApp: true}, Parent: -1, Label: "App",
			Frame: axpRect{0, 0, 393, 852}, HasFrame: true, Enabled: true, Visible: true}}
		for i, l := range c.labels {
			pid := app
			if c.web {
				pid = page
			}
			els = append(els, raxElement{Object: &axpObject{PID: pid, ID: uint64(10 + i)}, Parent: 0, Traits: c.traits, Label: l,
				Frame: axpRect{float64(i%10) * 39, 400 + float64(i/10)*54, 39, 54}, HasFrame: true, IsElement: true,
				Enabled: true, Visible: true, Web: c.web})
		}
		if keys := systemKeys(els); keys != nil {
			t.Errorf("%s: taken for the keyboard: %v", c.name, keys)
		}
		got, keyboard, _ := raxScreenElements(els, 3, 1179, 2556, "app")
		if keyboard || len(got) != len(c.labels) {
			t.Errorf("%s: keyboard %v, %d of %d keys listed: %q", c.name, keyboard, len(got), len(c.labels), labelsOf(got))
		}
	}
}

// The same on the WDA path, should a tree hold the keys without a Keyboard
// node: the keyboard is shown, at the keys' box.
func TestWDASystemKeys(t *testing.T) {
	const w, h = 1179, 2556
	key := func(k kbKey) wdaNode {
		n := wnode(k.typ, k.label, k.x, k.y, k.w, 54, true)
		n.Traits = k.traits
		return n
	}
	page := func(keyboardNode bool, keys []kbKey) wdaNode {
		var kids []wdaNode
		for _, k := range keys {
			kids = append(kids, key(k))
		}
		layout := wnode("Other", "", 0, 568, 393, 226, false, kids...)
		if keyboardNode {
			layout = wnode("Keyboard", "", 0, 568, 393, 226, false, layout)
		}
		next := key(kbKey{"Button", "Next keyboard", 8, 783, 69, "KeyboardKey, Button"})
		next.Value = "English (US)"
		return wnode("Application", "WeChat", 0, 0, 393, 852, false,
			wnode("Window", "", 0, 0, 393, 852, false,
				wnode("SearchField", "", 8, 72, 320, 36, true),
				wnode("StaticText", "搜索本地或网络结果", 40, 79, 240, 22, true),
				wnode("Button", "取消", 336, 72, 49, 36, true),
				wnode("Button", "朋友圈", 40, 200, 90, 40, true),
				wnode("Button", "音乐", 40, 640, 90, 40, true)),
			wnode("Window", "", 0, 0, 393, 852, false,
				wnode("Other", "", 0, 523, 393, 329, false,
					layout,
					wnode("Other", "", 0, 568, 393, 284, false,
						next,
						key(kbKey{"Button", "Dictate", 316, 783, 69, "KeyboardKey, Button"})))))
	}
	want := []string{"", "搜索本地或网络结果", "取消", "朋友圈", "Next keyboard, English (US)", "Dictate"}
	for _, c := range []struct {
		keyboardNode bool
		kb           screen.Rect
	}{
		{false, pinyinBox},
		{true, screen.Rect{X: 0, Y: 1704, W: 1179, H: 678}}, // the Keyboard node's frame
	} {
		root := page(c.keyboardNode, pinyinKeys())
		got, keyboard, kb := wdaScreenElements(&root, 3, w, h, "app:WeChat")
		if !keyboard || kb != c.kb || !reflect.DeepEqual(labelsOf(got), want) {
			t.Errorf("Keyboard node %v: keyboard %v at %v, elements %q; want it at %v and %q", c.keyboardNode, keyboard, kb, labelsOf(got), c.kb, want)
		}
	}
	// An app's own keyboard, whose keys play no click, stays listed.
	var own []kbKey
	for _, k := range pinyinKeys() {
		k.traits = "KeyboardKey, Button"
		own = append(own, k)
	}
	root := page(false, own)
	got, keyboard, _ := wdaScreenElements(&root, 3, w, h, "app:WeChat")
	if keyboard || len(got) != len(want)+len(own)+1 {
		t.Errorf("an app's own keyboard: keyboard %v, %d elements %q", keyboard, len(got), labelsOf(got))
	}
}

// The keys of iOS's own keyboard are no text the app shows, with or
// without a Keyboard element over them.
func TestShownWithoutKeyboardElement(t *testing.T) {
	page := searchPage(false, false)
	var app []raxElement // the page without the keys; what follows them hangs off the app
	for _, e := range page {
		if e.Traits&traitPlaysSound == 0 {
			app = append(app, e)
		}
	}
	with, without := shownFrom(page, true), shownFrom(app, true)
	if !with.same(without) {
		t.Errorf("the keys count as shown text: %v", with.items)
	}
	if n := with.showing("q"); n != 0 {
		t.Errorf("the q key shows q in %d elements", n)
	}
}

// hostedPage is a page with iOS's own keyboard up as an iPhone 14 Pro on
// iOS 27.2.1 lists it: the keys are the app's own elements, right below
// it, after a view of the keyboard's size marked as a host (none when host
// is empty). The keys get labels and are placed as pinyinKeys are.
func hostedPage(labels []string, host axpRect) []raxElement {
	const app = 10
	els := []raxElement{{Object: &axpObject{PID: app, ID: 1, IsApp: true}, Parent: -1, Label: "Settings",
		Frame: axpRect{0, 0, 393, 852}, HasFrame: true, Enabled: true, Visible: true}}
	add := func(traits uint64, label string, f axpRect) {
		els = append(els, raxElement{Object: &axpObject{PID: app, ID: uint64(len(els) + 1)}, Parent: 0,
			AXRole: axpRoleButton, Traits: traits, Label: label,
			Frame: f, HasFrame: true, IsElement: true, Enabled: true, Visible: true})
	}
	add(traitButton, "General", axpRect{16, 200, 361, 52})
	add(traitButton, "Battery", axpRect{16, 640, 361, 52}) // behind the keyboard
	if host != (axpRect{}) {
		add(traitRemoteHost, "", host)
	}
	for i, k := range pinyinKeys()[:len(labels)] {
		add(traitKeyboardKey|traitPlaysSound, labels[i], axpRect{k.x, k.y, k.w, 54})
	}
	add(traitKeyboardKey|traitButton, "Next keyboard", axpRect{8, 783, 69, 70})
	add(traitKeyboardKey|traitButton, "Dictate", axpRect{316, 783, 69, 70})
	return els
}

// A layout that spells no row is the keyboard when its keys lie in the view
// iOS puts under it.
func TestSystemKeysWithoutLetters(t *testing.T) {
	numbers := strings.Split("1234567890-/:;()$&@.,?!", "")
	keyboardHost := axpRect{0, 568, 393, 284}
	for _, c := range []struct {
		name   string
		labels []string
		host   axpRect
		own    []string // keys the app draws itself, above the keyboard
		listed []string // nil: no keyboard, and every element is listed
	}{
		{"numbers and symbols", numbers, keyboardHost, nil, []string{"General", "Next keyboard", "Dictate"}},
		// The emoji layout: the box of the app's two keys does not reach the row behind.
		{"two keys", []string{"letters", "delete"}, keyboardHost, nil, []string{"General", "Battery", "Next keyboard", "Dictate"}},
		{"beside keys of the app's own", numbers, keyboardHost, []string{"+", "="}, []string{"General", "Next keyboard", "Dictate", "+", "="}},
		{"no view under the keys", numbers, axpRect{}, nil, nil},
		{"a host elsewhere", numbers, axpRect{0, 100, 393, 300}, nil, nil},
	} {
		els := hostedPage(c.labels, c.host)
		for i, l := range c.own {
			els = append(els, raxElement{Object: &axpObject{PID: 10, ID: uint64(900 + i)}, Parent: 0,
				Traits: traitKeyboardKey | traitPlaysSound, Label: l, Frame: axpRect{float64(16 + 60*i), 300, 52, 52},
				HasFrame: true, IsElement: true, Enabled: true, Visible: true})
		}
		got, keyboard, _ := raxScreenElements(els, 3, 1179, 2556, "com.apple.Preferences")
		if c.listed == nil {
			if n := len(c.labels) + 4; keyboard || len(got) != n {
				t.Errorf("%s: keyboard %v, %d of %d elements listed", c.name, keyboard, len(got), n)
			}
			continue
		}
		if n := len(systemKeys(els)); !keyboard || n != len(c.labels) || !reflect.DeepEqual(labelsOf(got), c.listed) {
			t.Errorf("%s: keyboard %v, %d keys, elements %q; want %d keys and %q", c.name, keyboard, n, labelsOf(got), len(c.labels), c.listed)
		}
	}
}
