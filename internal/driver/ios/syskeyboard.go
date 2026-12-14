package ios

import (
	"slices"
	"strings"
	"unicode"
)

// traitPlaysSound is UIAccessibilityTraitPlaysSound.
const traitPlaysSound = 1 << 4

// iOS's own on-screen keyboard is usually told by a Keyboard element
// (XCUIElementType 19) over its keys, or on iOS 27 by a process of its own.
// Neither shows in every tree: a tree iOS 27 first pushes has no types, and
// an app can hold the keys in its own process. Pinky then listed the keys as
// the app's buttons and kept what the keyboard covers (GitHub issue #269,
// WeChat's search with the Pinyin keyboard, whose return key was listed as a
// button at the keyboard's bottom right).
//
// systemKeys finds such a keyboard by its keys. Every key it draws, letters,
// shift, delete, the space bar and the return key alike, is a keyboard key
// that plays a click (as XCTest reads the English and Pinyin keyboards on
// iOS 26.5 and 27.0), and its letters spell a keyboard row in the tree's
// order. Its keys are those that play a click in the innermost container
// holding its letters. The globe and dictation buttons and the suggestion
// bar are keyboard keys that play no click and lie outside that container:
// they stay listed, as they do beside a Keyboard element. Keys an app draws
// itself (a calculator, a PIN pad, a game's letter tiles, its own keyboard)
// hardly ever both play a click and spell a row, and stay listed too; so do
// a page's own elements in a browser.
//
// A layout that spells no row (numbers and symbols, emoji, another script)
// is told by the view iOS lays under its keyboard, marked traitRemoteHost:
// keys within its frame are the keyboard's. An app's own keys have no such
// view under them.
//
// systemKeys returns the positions of the keys in els, or nil when els
// shows no such keyboard. Parents come before their children in els.
func systemKeys(els []raxElement) map[int]bool {
	var hosts []axpRect
	for _, e := range els {
		if e.Traits&traitRemoteHost != 0 && e.HasFrame {
			hosts = append(hosts, e.Frame)
		}
	}
	var letters []int
	var hosted map[int]bool // the keys within a host's frame
	var spelled strings.Builder
	for i, e := range els {
		if !isSystemKey(e) {
			continue
		}
		if rs := []rune(strings.TrimSpace(e.Label)); len(rs) == 1 && unicode.IsLetter(rs[0]) {
			letters = append(letters, i)
			spelled.WriteRune(unicode.ToLower(rs[0]))
		}
		if e.HasFrame && slices.ContainsFunc(hosts, func(h axpRect) bool { return liesIn(e.Frame, h) }) {
			if hosted == nil {
				hosted = map[int]bool{}
			}
			hosted[i] = true
		}
	}
	if !spellsKeyboardRow(spelled.String()) {
		return hosted
	}
	top, ok := commonAncestor(els, letters)
	if !ok {
		return nil
	}
	keys := map[int]bool{}
	in := make([]bool, len(els)) // in top's subtree
	in[top] = true
	if isSystemKey(els[top]) {
		keys[top] = true
	}
	for i := top + 1; i < len(els); i++ {
		if p := els[i].Parent; p >= top && p < i && in[p] {
			in[i] = true
			if keys[p] || isSystemKey(els[i]) {
				keys[i] = true // a key, or what a key holds
			}
		}
	}
	return keys
}

// isSystemKey reports whether e is marked as iOS's own keyboard marks its
// keys: a keyboard key that plays a click, outside web content.
func isSystemKey(e raxElement) bool {
	const both = traitKeyboardKey | traitPlaysSound
	return e.Traits&both == both && !e.Web
}

// liesIn reports whether a frame lies within another, give or take a point,
// both in screen points.
func liesIn(f, in axpRect) bool {
	return f.X >= in.X-1 && f.Y >= in.Y-1 && f.X+f.W <= in.X+in.W+1 && f.Y+f.H <= in.Y+in.H+1
}

// spellsKeyboardRow reports whether letters, in order, hold a whole row of
// a keyboard (keyboardRows).
func spellsKeyboardRow(letters string) bool {
	for _, row := range keyboardRows {
		if strings.Contains(letters, row) {
			return true
		}
	}
	return false
}

// commonAncestor finds the innermost element of els that is, or holds,
// every element at lists. ok is false when they share none.
func commonAncestor(els []raxElement, at []int) (top int, ok bool) {
	if len(at) == 0 {
		return 0, false
	}
	// The first one and its containers, by how far up they are.
	up := map[int]int{}
	var chain []int
	for i := at[0]; ; {
		up[i] = len(chain)
		chain = append(chain, i)
		p := els[i].Parent
		if p < 0 || p >= i {
			break
		}
		i = p
	}
	far := 0
	for _, i := range at[1:] {
		for {
			if k, found := up[i]; found {
				far = max(far, k)
				break
			}
			p := els[i].Parent
			if p < 0 || p >= i {
				return 0, false
			}
			i = p
		}
	}
	return chain[far], true
}

// wdaSystemKeys finds the keys of iOS's own keyboard in WDA's page source
// (systemKeys), for when no Keyboard node holds them.
func wdaSystemKeys(root *wdaNode) map[*wdaNode]bool {
	var els []raxElement
	var nodes []*wdaNode
	var add func(n *wdaNode, parent, depth int, web bool)
	add = func(n *wdaNode, parent, depth int, web bool) {
		if depth > 80 {
			return
		}
		web = web || xcTypes[n.Type] == xcWebView
		i := len(els)
		els = append(els, raxElement{Parent: parent, Label: strOr(n.Label), Traits: wdaTraits(n.Traits), Web: web})
		nodes = append(nodes, n)
		for c := range n.Children {
			add(&n.Children[c], i, depth+1, web)
		}
	}
	add(root, -1, 0, false)
	keys := systemKeys(els)
	if keys == nil {
		return nil
	}
	out := make(map[*wdaNode]bool, len(keys))
	for i := range keys {
		out[nodes[i]] = true
	}
	return out
}
