// Package cover finds what an Android app draws over its own scroll areas
// (GitHub issue #267): a bar along the bottom with a Post button, a
// floating action button, a snackbar. Android clips a view's bounds to its
// ancestors, so a row partly scrolled out of its list reports only the part
// inside the list, but nothing else of the app's window clips them: a row
// that runs on under the app's bottom bar keeps its whole bounds and is
// visible to the user, and a tap on its middle lands on the bar's button.
//
// Each node's drawing order (AccessibilityNodeInfo.getDrawingOrder) says
// what lies on top: where the branches of two nodes part, the one its
// parent draws later lies over the other. Android sorts siblings by
// elevation first, so a floating button lies over the list whatever its
// place among them.
package cover

import (
	"slices"

	"github.com/DIYgod/pinky/internal/screen"
)

// MinVisibleDP is the least width and height, in dp, of what is left of a
// covered element. iOS keeps 8 points.
const MinVisibleDP = 8

// maxFree caps the free rectangles largestFree keeps while it cuts.
const maxFree = 64

// Tree holds the nodes of one window in tree order: each node after its
// parent, and a node's descendants before its next sibling.
type Tree struct {
	nodes []node
	over  map[int][]int // per scroll area, the nodes drawn over it
}

type node struct {
	up, depth int
	order     int         // drawing order among its siblings, 0 when unknown
	area      int         // the innermost scroll area around the node, -1 for none
	scroll    bool        // the node is a scroll area
	r         screen.Rect // its bounds within the window
}

// Add appends a node and returns its index. up is its parent's index, -1
// for a root. order is its drawing order (getDrawingOrder): 1 for what its
// parent draws first and higher for what it draws later, 0 when unknown, as
// for nodes of Compose and of web views. scroll says it is a scroll area: a
// scrollable node or a list. r is its bounds within the window.
func (t *Tree) Add(up, order int, scroll bool, r screen.Rect) int {
	n := node{up: up, order: order, area: -1, scroll: scroll, r: r}
	if up >= 0 {
		p := t.nodes[up]
		n.depth, n.area = p.depth+1, p.area
		if p.scroll {
			n.area = up
		}
	}
	t.nodes = append(t.nodes, n)
	return len(t.nodes) - 1
}

// Over returns the bounds of what lies on node i from outside its innermost
// scroll area: the nodes that are drawn over the area and overlap node i.
// Only what is no taller than bar pixels counts, as on iOS: a bar or a
// floating button covers what lies under it, while a large view drawn over
// the content, such as a transparent container around a floating button,
// does not hide all of it. Over returns nil for a node in no scroll area.
func (t *Tree) Over(i, bar int) []screen.Rect {
	a := t.nodes[i].area
	if a < 0 {
		return nil
	}
	ids, ok := t.over[a]
	if !ok {
		ar := t.nodes[a].r
		for j, n := range t.nodes {
			if n.r.H <= bar && overlap(n.r, ar) && t.above(j, a) {
				ids = append(ids, j)
			}
		}
		if t.over == nil {
			t.over = map[int][]int{}
		}
		t.over[a] = ids
	}
	var out []screen.Rect
	for _, j := range ids {
		if r := t.nodes[j].r; overlap(r, t.nodes[i].r) {
			out = append(out, r)
		}
	}
	return out
}

// above reports whether node i is drawn over node j: neither holds the
// other, and where their branches part, i's comes later in the drawing
// order. An unknown order says nothing.
func (t *Tree) above(i, j int) bool {
	ns := t.nodes
	for ns[i].depth > ns[j].depth {
		i = ns[i].up
	}
	for ns[j].depth > ns[i].depth {
		j = ns[j].up
	}
	if i == j {
		return false
	}
	for ns[i].up != ns[j].up {
		i, j = ns[i].up, ns[j].up
	}
	return ns[j].order > 0 && ns[i].order > ns[j].order
}

// Uncover returns what is left to tap of an element with bounds whole that
// over lies on: whole while its middle is free, else the largest part none
// of over covers, so that a tap on the middle of the bounds reaches the
// element. ok is false when that part is less than least pixels either way
// or less than a quarter of whole, too little to tap.
func Uncover(whole screen.Rect, over []screen.Rect, least int) (b screen.Rect, ok bool) {
	c := whole.Center()
	if !slices.ContainsFunc(over, func(o screen.Rect) bool { return o.Contains(c) }) {
		return whole, true
	}
	b = largestFree(whole, over)
	if b.W < least || b.H < least || 4*b.W*b.H < whole.W*whole.H {
		return screen.Rect{}, false
	}
	return b, true
}

// largestFree returns the largest rectangle within b that none of over
// overlaps. Each of over replaces the free rectangles it overlaps with
// their strips above, below, left and right of it, so the free rectangles
// stay the largest ones whatever the order of over.
func largestFree(b screen.Rect, over []screen.Rect) screen.Rect {
	free := []screen.Rect{b}
	for _, o := range over {
		var next []screen.Rect
		for _, f := range free {
			if !overlap(f, o) {
				next = append(next, f)
				continue
			}
			for _, s := range [...]screen.Rect{
				{X: f.X, Y: f.Y, W: f.W, H: o.Y - f.Y},                     // above
				{X: f.X, Y: o.Y + o.H, W: f.W, H: f.Y + f.H - (o.Y + o.H)}, // below
				{X: f.X, Y: f.Y, W: o.X - f.X, H: f.H},                     // left
				{X: o.X + o.W, Y: f.Y, W: f.X + f.W - (o.X + o.W), H: f.H}, // right
			} {
				if !s.Empty() {
					next = append(next, s)
				}
			}
		}
		free = maximal(next)
		if len(free) > maxFree {
			slices.SortStableFunc(free, func(a, b screen.Rect) int { return b.W*b.H - a.W*a.H })
			free = free[:maxFree]
		}
	}
	var best screen.Rect
	for _, f := range free {
		if f.W*f.H > best.W*best.H {
			best = f
		}
	}
	return best
}

// maximal drops the rectangles that lie within another, and repeats.
func maximal(rs []screen.Rect) []screen.Rect {
	var out []screen.Rect
	for i, r := range rs {
		inside := false
		for j, s := range rs {
			if i != j && within(r, s) && (r != s || j < i) {
				inside = true
				break
			}
		}
		if !inside {
			out = append(out, r)
		}
	}
	return out
}

// within reports whether r lies within s.
func within(r, s screen.Rect) bool {
	return r.X >= s.X && r.Y >= s.Y && r.X+r.W <= s.X+s.W && r.Y+r.H <= s.Y+s.H
}

// overlap reports whether a and b share some area.
func overlap(a, b screen.Rect) bool {
	return !a.Empty() && !b.Empty() && a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H
}
