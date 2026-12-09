package cover

import (
	"math/rand"
	"slices"
	"testing"

	"github.com/DIYgod/pinky/internal/screen"
)

func rect(l, t, r, b int) screen.Rect { return screen.Rect{X: l, Y: t, W: r - l, H: b - t} }

// noteEditor is a window like the note editor of GitHub issue #267, on a
// 1080x2400 screen: a list that runs on under a bottom bar with Draft and
// Post, and a floating button over the list. The bar's own view is not
// important for accessibility, so Draft and Post hang from the root, and
// the floating button, declared first, is drawn last for its elevation.
type noteEditor struct {
	t                                                    *Tree
	root, list, row11, rowText, row12, row13             int
	row14, row15, label, draft, post, fab, big, backdrop int
}

func newNoteEditor() noteEditor {
	var e noteEditor
	t := &Tree{}
	e.t = t
	e.root = t.Add(-1, 0, false, rect(0, 0, 1080, 2400))
	e.backdrop = t.Add(e.root, 1, false, rect(0, 2000, 1080, 2400)) // drawn under the list
	e.list = t.Add(e.root, 2, true, rect(0, 254, 1080, 2337))
	e.row11 = t.Add(e.list, 1, false, rect(0, 1534, 1080, 1702))
	e.rowText = t.Add(e.row11, 1, false, rect(56, 1590, 600, 1646))
	e.row12 = t.Add(e.list, 2, false, rect(0, 1702, 1080, 1870))
	e.row13 = t.Add(e.list, 3, false, rect(0, 1870, 1080, 2038))
	e.row14 = t.Add(e.list, 4, false, rect(0, 2038, 1080, 2206))
	e.row15 = t.Add(e.list, 5, false, rect(0, 2206, 1080, 2337))
	e.label = t.Add(e.root, 3, false, rect(0, 128, 1080, 254))
	e.draft = t.Add(e.root, 4, false, rect(21, 2169, 367, 2316))
	e.post = t.Add(e.root, 5, false, rect(367, 2169, 1059, 2316))
	e.fab = t.Add(e.root, 6, false, rect(414, 1560, 666, 1812))
	e.big = t.Add(e.root, 7, false, rect(0, 254, 1080, 2337)) // a transparent container over everything
	return e
}

func TestAbove(t *testing.T) {
	e := newNoteEditor()
	tests := []struct {
		i, j int
		want bool
	}{
		{e.post, e.list, true},
		{e.list, e.post, false},
		{e.post, e.row15, true}, // through the list
		{e.fab, e.rowText, true},
		{e.row12, e.row11, true}, // siblings in the list
		{e.row11, e.row12, false},
		{e.list, e.backdrop, true},
		{e.backdrop, e.row14, false},
		{e.root, e.row12, false}, // an ancestor is not over its descendants
		{e.row12, e.root, false},
		{e.rowText, e.row11, false},
		{e.post, e.post, false},
	}
	for _, tt := range tests {
		if got := e.t.above(tt.i, tt.j); got != tt.want {
			t.Errorf("above(%d, %d) = %v, want %v", tt.i, tt.j, got, tt.want)
		}
	}

	// Unknown orders, as in Compose and web views, say nothing.
	u := &Tree{}
	root := u.Add(-1, 0, false, rect(0, 0, 1080, 2400))
	list := u.Add(root, 0, true, rect(0, 0, 1080, 2000))
	bar := u.Add(root, 0, false, rect(0, 1800, 1080, 2000))
	if u.above(bar, list) || u.above(list, bar) {
		t.Error("unknown orders tell what lies on top")
	}
	known := u.Add(root, 2, false, rect(0, 1800, 1080, 2000))
	if u.above(known, list) {
		t.Error("a known order is above an unknown one")
	}
}

func TestOver(t *testing.T) {
	e := newNoteEditor()
	bar := 2400 / 4
	if got := e.t.Over(e.row15, bar); !slices.Equal(got, []screen.Rect{e.t.nodes[e.draft].r, e.t.nodes[e.post].r}) {
		t.Errorf("over the last row: %v", got)
	}
	if got := e.t.Over(e.row12, bar); !slices.Equal(got, []screen.Rect{e.t.nodes[e.fab].r}) {
		t.Errorf("over the row under the floating button: %v", got)
	}
	// The row's text lies in the row, which lies in the list: what covers
	// the list covers it too.
	if got := e.t.Over(e.rowText, bar); !slices.Equal(got, []screen.Rect{e.t.nodes[e.fab].r}) {
		t.Errorf("over the row's text: %v", got)
	}
	if got := e.t.Over(e.row14, bar); !slices.Equal(got, []screen.Rect{e.t.nodes[e.draft].r, e.t.nodes[e.post].r}) {
		t.Errorf("over the row whose lower part lies under the bar: %v", got)
	}
	// The backdrop under the list and the big container over everything
	// do not count.
	if got := e.t.Over(e.row13, bar); len(got) != 0 {
		t.Errorf("over the row between the floating button and the bar: %v", got)
	}
	// Nothing outside a scroll area is covered.
	if got := e.t.Over(e.draft, bar); got != nil {
		t.Errorf("over Draft: %v", got)
	}
	if got := e.t.Over(e.list, bar); got != nil {
		t.Errorf("over the list itself: %v", got)
	}
}

func TestUncover(t *testing.T) {
	e := newNoteEditor()
	bar, least := 2400/4, 21
	tests := []struct {
		name string
		el   int
		want screen.Rect // empty: left out
	}{
		// Under Post and Draft, only the bar's padding shows.
		{"row under the bar", e.row15, screen.Rect{}},
		// The floating button lies on its middle: the strip to its left is
		// the largest part left.
		{"row under the floating button", e.row12, rect(0, 1702, 414, 1870)},
		// Its lower part lies under the bar, its middle does not.
		{"row over the bar", e.row14, rect(0, 2038, 1080, 2206)},
		// The floating button lies on its right end only.
		{"text in a row", e.rowText, rect(56, 1590, 600, 1646)},
	}
	for _, tt := range tests {
		got, ok := Uncover(e.t.nodes[tt.el].r, e.t.Over(tt.el, bar), least)
		if ok != !tt.want.Empty() || got != tt.want {
			t.Errorf("%s: %v %v, want %v", tt.name, got, ok, tt.want)
		}
	}

	whole := rect(0, 0, 100, 100)
	// Half under a bar along its bottom: the upper half is left.
	if got, ok := Uncover(whole, []screen.Rect{rect(0, 40, 100, 120)}, 8); !ok || got != rect(0, 0, 100, 40) {
		t.Errorf("half under a bar: %v %v", got, ok)
	}
	// What is left must be least pixels high and wide.
	if got, ok := Uncover(whole, []screen.Rect{rect(0, 5, 100, 120)}, 8); ok {
		t.Errorf("a sliver is left: %v", got)
	}
	// And a quarter of the whole.
	if got, ok := Uncover(whole, []screen.Rect{rect(0, 20, 100, 120)}, 8); ok {
		t.Errorf("a fifth is left: %v", got)
	}
	// Post lies on the middle, and Draft on the strip to Post's left,
	// which is the largest part Post alone leaves: the strip above both
	// is what is left, whichever comes first.
	post, draft := rect(45, 35, 100, 100), rect(0, 40, 45, 100)
	for _, over := range [][]screen.Rect{{post, draft}, {draft, post}} {
		if got, ok := Uncover(whole, over, 8); !ok || got != rect(0, 0, 100, 35) {
			t.Errorf("under %v: %v %v", over, got, ok)
		}
	}
}

// largestFree finds the largest free rectangle: compare it with trying
// every rectangle whose edges lie on the edges of the rectangles.
func TestLargestFree(t *testing.T) {
	rnd := rand.New(rand.NewSource(267))
	for n := 0; n < 500; n++ {
		b := screen.Rect{X: rnd.Intn(20), Y: rnd.Intn(20), W: 1 + rnd.Intn(60), H: 1 + rnd.Intn(60)}
		over := make([]screen.Rect, 1+rnd.Intn(5))
		for k := range over {
			over[k] = screen.Rect{X: rnd.Intn(80), Y: rnd.Intn(80), W: 1 + rnd.Intn(30), H: 1 + rnd.Intn(30)}
		}
		got := largestFree(b, over)
		if !got.Empty() && !within(got, b) {
			t.Fatalf("%v under %v: %v is not within", b, over, got)
		}
		for _, o := range over {
			if overlap(got, o) {
				t.Fatalf("%v under %v: %v overlaps %v", b, over, got, o)
			}
		}
		if want := bruteLargest(b, over); got.W*got.H != want {
			t.Fatalf("%v under %v: %v has area %d, want %d", b, over, got, got.W*got.H, want)
		}
	}
}

func bruteLargest(b screen.Rect, over []screen.Rect) int {
	xs, ys := []int{b.X, b.X + b.W}, []int{b.Y, b.Y + b.H}
	for _, o := range over {
		xs = append(xs, o.X, o.X+o.W)
		ys = append(ys, o.Y, o.Y+o.H)
	}
	best := 0
	for _, x0 := range xs {
		for _, x1 := range xs {
			for _, y0 := range ys {
				for _, y1 := range ys {
					r := screen.Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
					if r.Empty() || !within(r, b) || r.W*r.H <= best {
						continue
					}
					if !slices.ContainsFunc(over, func(o screen.Rect) bool { return overlap(r, o) }) {
						best = r.W * r.H
					}
				}
			}
		}
	}
	return best
}
