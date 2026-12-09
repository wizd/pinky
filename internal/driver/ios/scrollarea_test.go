package ios

import (
	"fmt"
	"strings"
	"testing"

	"github.com/DIYgod/pinky/internal/screen"
)

// A tn is a node of a made-up walk: its parent's position (0 is the app),
// its type, label and frame in points, whether it is an accessibility
// element, and whether it is web content.
type tn struct {
	parent int
	typ    int
	label  string
	f      axpRect
	elem   bool
	web    bool
}

// walkOf builds a walk of an app on an iPhone SE (375 x 667 points), with
// nodes after the app in walk order.
func walkOf(nodes ...tn) []raxElement {
	els := []raxElement{{Object: &axpObject{PID: 1, IsApp: true}, Parent: -1, Label: "App", Frame: axpRect{0, 0, 375, 667}, HasFrame: true, Type: xcOther, Visible: true}}
	for i, n := range nodes {
		pid := 1
		if n.web {
			pid = 2 // WebKit's web content process
		}
		els = append(els, raxElement{Object: &axpObject{PID: pid, ID: uint64(i + 1)}, Parent: n.parent, Type: n.typ, Label: n.label,
			Frame: n.f, HasFrame: true, IsElement: n.elem, Enabled: true, Visible: true, Web: n.web})
	}
	return els
}

// boxes lists elements as "label x,y wxh", one a line.
func boxes(els []screen.Element) string {
	var b strings.Builder
	for _, e := range els {
		fmt.Fprintf(&b, "%s %d,%d %dx%d\n", e.Label, e.Bounds.X, e.Bounds.Y, e.Bounds.W, e.Bounds.H)
	}
	return b.String()
}

// GitHub issue #267: rednote's note editor listed a row half under its
// Post bar as an element like any other, and a tap on the row posted the
// note. What a scroll area cuts off, and what the app's own bars and
// buttons cover of it, is left out.
func TestRAXScrollAreas(t *testing.T) {
	bar := func(parent int) tn { return tn{parent: parent, typ: xcOther, f: axpRect{0, 607, 375, 60}} }
	for _, c := range []struct {
		name  string
		nodes []tn
		want  string
	}{
		{
			// The editor scrolls on under the bar. Its rows' middles lie
			// between the bar's two buttons: the bar covers them there too.
			name: "a bar over the last rows",
			nodes: []tn{
				{0, xcStaticText, "Edit note", axpRect{0, 20, 375, 44}, true, false},
				{0, xcScrollView, "", axpRect{0, 64, 375, 603}, false, false},
				{2, xcStaticText, "Title", axpRect{16, 80, 343, 44}, true, false},
				{2, xcButton, "Visibility", axpRect{0, 540, 375, 50}, true, false},
				{2, xcButton, "Advanced options", axpRect{0, 590, 375, 50}, true, false},
				{2, xcButton, "Declaration", axpRect{0, 640, 375, 50}, true, false},
				bar(0),
				{7, xcButton, "Save draft", axpRect{16, 615, 60, 44}, true, false},
				{7, xcButton, "Post", axpRect{200, 615, 160, 44}, true, false},
			},
			want: `Edit note 0,40 750x88
Title 32,160 686x88
Visibility 0,1080 750x100
Advanced options 0,1180 750x34
Save draft 32,1230 120x88
Post 400,1230 320x88
`,
		},
		{
			// The table ends where the bar begins; rows reach past it, above
			// and below.
			name: "rows a table cuts off",
			nodes: []tn{
				{0, xcTable, "", axpRect{0, 64, 375, 543}, false, false},
				{1, xcButton, "Row Z", axpRect{0, 20, 375, 50}, true, false},
				{1, xcButton, "Row A", axpRect{0, 500, 375, 50}, true, false},
				{1, xcButton, "Row B", axpRect{0, 590, 375, 50}, true, false},
				{1, xcButton, "Row C", axpRect{0, 640, 375, 50}, true, false},
				bar(0),
				{6, xcButton, "Post", axpRect{200, 615, 160, 44}, true, false},
			},
			want: `Row A 0,1000 750x100
Row B 0,1180 750x34
Post 400,1230 320x88
`,
		},
		{
			// What shows of a long text stays, however little of it that is.
			name: "a long text in a short scroll area",
			nodes: []tn{
				{0, xcScrollView, "", axpRect{16, 200, 343, 100}, false, false},
				{1, xcStaticText, "Terms", axpRect{16, 200, 343, 1000}, true, false},
			},
			want: "Terms 32,400 686x200\n",
		},
		{
			// A pill listed before the area covers nothing, a button over a
			// row's middle inside the same area neither, and nor does a
			// backdrop taller than a bar. A floating button covers only
			// itself, not the full-screen view that holds it, and a pill
			// listed after the area covers what lies under it.
			name: "what covers and what does not",
			nodes: []tn{
				{0, xcButton, "New posts", axpRect{137, 100, 100, 30}, true, false},
				{0, xcCollectionView, "", axpRect{0, 64, 375, 603}, false, false},
				{2, xcButton, "Post 1", axpRect{0, 90, 375, 50}, true, false},
				{2, xcButton, "Post 2", axpRect{0, 150, 375, 100}, true, false},
				{4, xcButton, "Like", axpRect{150, 175, 80, 50}, true, false},
				{2, xcButton, "Post 3", axpRect{0, 300, 375, 100}, true, false},
				{2, xcButton, "Item", axpRect{250, 540, 120, 120}, true, false},
				{0, xcImage, "Backdrop", axpRect{0, 0, 375, 667}, true, false},
				{0, xcOther, "", axpRect{0, 0, 375, 667}, false, false},
				{9, xcButton, "Compose", axpRect{300, 560, 56, 56}, true, false},
				{0, xcButton, "Back to top", axpRect{137, 330, 100, 40}, true, false},
			},
			want: `New posts 274,200 200x60
Post 1 0,180 750x100
Post 2 0,300 750x200
Like 300,350 160x100
Post 3 474,600 276x200
Item 500,1080 100x240
Backdrop 0,0 750x1334
Compose 600,1120 112x112
Back to top 274,660 200x80
`,
		},
		{
			// A carousel in a row shows what lies within both its frame and
			// the table's: none of one scrolled out of the table. The bar
			// covers a carousel's cards as the table's rows.
			name: "nested scroll areas",
			nodes: []tn{
				{0, xcTable, "", axpRect{0, 64, 375, 603}, false, false},
				{1, xcCollectionView, "", axpRect{0, 10, 375, 50}, false, false},
				{2, xcButton, "Chip", axpRect{10, 20, 80, 30}, true, false},
				{1, xcCell, "", axpRect{0, 130, 375, 120}, false, false},
				{4, xcCollectionView, "", axpRect{16, 140, 343, 100}, false, false},
				{5, xcButton, "Card 0", axpRect{-100, 140, 150, 100}, true, false},
				{5, xcButton, "Card 1", axpRect{60, 140, 150, 100}, true, false},
				{1, xcButton, "Row", axpRect{0, 500, 375, 50}, true, false},
				{1, xcCollectionView, "", axpRect{0, 580, 375, 100}, false, false},
				{9, xcButton, "Card 9", axpRect{10, 590, 150, 80}, true, false},
				bar(0),
				{11, xcButton, "Post", axpRect{200, 615, 160, 44}, true, false},
			},
			want: `Card 0 32,280 68x200
Card 1 120,280 300x200
Row 0,1000 750x100
Post 400,1230 320x88
`,
		},
		{
			// A cell scrolled partly out of the top of a list covers what
			// lies above the list (filter chips) with only what shows of
			// it: none of the chips.
			name: "a cell scrolled partly out",
			nodes: []tn{
				{0, xcCollectionView, "", axpRect{0, 64, 375, 44}, false, false},
				{1, xcButton, "Chip", axpRect{10, 70, 80, 32}, true, false},
				{0, xcTable, "", axpRect{0, 108, 375, 559}, false, false},
				{3, xcOther, "", axpRect{0, 60, 375, 80}, false, false},
				{4, xcStaticText, "Comment", axpRect{16, 62, 250, 60}, true, false},
				{4, xcButton, "Reply", axpRect{300, 110, 60, 30}, true, false},
			},
			want: `Chip 20,140 160x64
Comment 32,216 500x28
Reply 600,220 120x60
`,
		},
		{
			// A page lays itself out: its elements are not cut off, and cover
			// nothing.
			name: "web content",
			nodes: []tn{
				{0, xcScrollView, "", axpRect{0, 64, 375, 543}, false, false},
				{1, xcLink, "Footer", axpRect{10, 590, 200, 40}, true, true},
				{1, xcButton, "Native", axpRect{0, 495, 375, 50}, true, false},
				{0, xcStaticText, "Banner", axpRect{0, 500, 375, 40}, true, true},
			},
			want: `Footer 20,1180 400x80
Native 0,990 750x100
Banner 0,1000 750x80
`,
		},
		{
			// Settings on an iPhone 13 mini (iOS 27.0.1) listed a row by its
			// middle, which lay under the navigation bar, listed before the
			// list. The bar covers the list's rows wherever it is listed, and
			// so does the status bar above it: a row whose middle lies there
			// goes.
			name: "a navigation bar and the status bar over the rows",
			nodes: []tn{
				{0, xcNavigationBar, "", axpRect{0, 20, 375, 44}, false, false},
				{1, xcStaticText, "Settings", axpRect{150, 32, 75, 20}, true, false},
				{0, xcCollectionView, "", axpRect{0, 0, 375, 667}, false, false},
				{3, xcButton, "Apple Account", axpRect{16, -60, 343, 80}, true, false},
				{3, xcButton, "Control Centre", axpRect{16, 30, 343, 60}, true, false},
				{3, xcButton, "Accessibility", axpRect{16, 100, 343, 44}, true, false},
			},
			want: `Settings 300,64 150x40
Control Centre 32,128 686x52
Accessibility 32,200 686x88
`,
		},
		{
			// A navigation bar covers nothing of an area that does not reach
			// under all of it, such as a sheet whose top lies below the
			// bar's.
			name: "a navigation bar above an area",
			nodes: []tn{
				{0, xcNavigationBar, "", axpRect{0, 20, 375, 44}, false, false},
				{0, xcCollectionView, "", axpRect{0, 40, 375, 627}, false, false},
				{2, xcButton, "Sheet row", axpRect{16, 45, 343, 30}, true, false},
			},
			want: "Sheet row 32,90 686x60\n",
		},
		{
			// Nor of the area it lies in, which it scrolls with.
			name: "a navigation bar in a scroll area",
			nodes: []tn{
				{0, xcScrollView, "", axpRect{0, 0, 375, 667}, false, false},
				{1, xcNavigationBar, "", axpRect{0, 100, 375, 44}, false, false},
				{1, xcButton, "Header row", axpRect{16, 110, 343, 30}, true, false},
			},
			want: "Header row 32,220 686x60\n",
		},
		{
			// Settings' search field floats over the bottom of its list in a
			// glass capsule, and a tap up to 30 points above or below the
			// field does not reach the rows behind. A row whose middle lies
			// in that band keeps its part above it; one that lies within it
			// goes.
			name: "a search field's reach",
			nodes: []tn{
				{0, xcCollectionView, "", axpRect{0, 0, 375, 667}, false, false},
				{1, xcButton, "Siri", axpRect{16, 492, 343, 52}, true, false},
				{1, xcButton, "Face ID", axpRect{16, 552, 343, 52}, true, false},
				{1, xcButton, "Privacy", axpRect{16, 604, 343, 52}, true, false},
				{0, xcSearchField, "Search", axpRect{28, 600, 319, 28}, true, false},
			},
			want: `Siri 32,984 686x104
Face ID 32,1104 686x36
Search 56,1200 638x56
`,
		},
	} {
		got, _, _ := raxScreenElements(walkOf(c.nodes...), 2, 750, 1334, "com.xingin.discover")
		if g := boxes(got); g != c.want {
			t.Errorf("%s:\n%s\nwant:\n%s", c.name, g, c.want)
		}
	}
}

// The WDA path follows the same rules (GitHub issue #267).
func TestWDAScrollAreas(t *testing.T) {
	const w, h = 375, 667 // points; scale 1 keeps them as pixels
	for _, c := range []struct {
		name string
		root wdaNode
		want string
	}{
		{
			name: "a bar over the last rows",
			root: wnode("Application", "rednote", 0, 0, w, h, false,
				wnode("Window", "", 0, 0, w, h, false,
					wnode("StaticText", "Edit note", 0, 20, w, 44, true),
					wnode("ScrollView", "", 0, 64, w, 603, false,
						wnode("StaticText", "Title", 16, 80, 343, 44, true),
						wnode("Button", "Visibility", 0, 540, w, 50, true),
						wnode("Button", "Advanced options", 0, 590, w, 50, true),
						wnode("Button", "Declaration", 0, 640, w, 50, true)),
					wnode("Other", "", 0, 607, w, 60, false,
						wnode("Button", "Save draft", 16, 615, 60, 44, true),
						wnode("Button", "Post", 200, 615, 160, 44, true)))),
			want: `Edit note 0,20 375x44
Title 16,80 343x44
Visibility 0,540 375x50
Advanced options 0,590 375x17
Save draft 16,615 60x44
Post 200,615 160x44
`,
		},
		{
			name: "rows a table cuts off",
			root: wnode("Application", "Notes", 0, 0, w, h, false,
				wnode("Table", "", 0, 64, w, 543, false,
					wnode("Cell", "", 0, 590, w, 50, false,
						wnode("Button", "Row B", 0, 590, w, 50, true)),
					wnode("Button", "Row C", 0, 640, w, 50, true))),
			want: "Row B 0,590 375x17\n",
		},
		{
			name: "a cell scrolled partly out",
			root: wnode("Application", "Feed", 0, 0, w, h, false,
				wnode("CollectionView", "", 0, 64, w, 44, false,
					wnode("Button", "Chip", 10, 70, 80, 32, true)),
				wnode("Table", "", 0, 108, w, 559, false,
					wnode("Other", "", 0, 60, w, 80, false,
						wnode("StaticText", "Comment", 16, 62, 250, 60, true),
						wnode("Button", "Reply", 300, 110, 60, 30, true)))),
			want: `Chip 10,70 80x32
Comment 16,108 250x14
Reply 300,110 60x30
`,
		},
		{
			// A web view's elements, its own scroll areas' included, are not
			// cut off and cover nothing.
			name: "web content",
			root: wnode("Application", "Safari", 0, 0, w, h, false,
				wnode("ScrollView", "", 0, 64, w, 543, false,
					wnode("WebView", "", 0, 64, w, 543, false,
						wnode("Link", "Footer", 10, 590, 200, 40, true),
						wnode("ScrollView", "", 0, 100, w, 100, false,
							wnode("Link", "Inner", 0, 150, w, 100, true))),
					wnode("Button", "Native", 0, 495, w, 50, true)),
				wnode("WebView", "", 0, 500, w, 40, false,
					wnode("StaticText", "Banner", 0, 500, w, 40, true))),
			want: `Footer 10,590 200x40
Inner 0,150 375x100
Native 0,495 375x50
Banner 0,500 375x40
`,
		},
		{
			// Settings on the iOS 27.0 Simulator: the navigation bar cut a
			// row down to its part above the bar, under the status bar, where
			// a tap scrolls the list back to the top. The search field's
			// capsule is in the tree here, and the field's reach beyond it
			// counts as on the iOS 27 path.
			name: "a navigation bar and the status bar over the rows",
			root: wnode("Application", "Settings", 0, 0, w, h, false,
				wnode("Window", "", 0, 0, w, h, false,
					wnode("NavigationBar", "Settings", 0, 20, w, 44, false,
						wnode("StaticText", "Settings", 150, 32, 75, 20, true)),
					wnode("CollectionView", "", 0, 0, w, h, false,
						wnode("Button", "Apple Account", 16, -30, 343, 80, true),
						wnode("Button", "Control Centre", 16, 30, 343, 60, true),
						wnode("Button", "Face ID", 16, 548, 343, 52, true)),
					wnode("Other", "", 28, 590, 319, 48, false,
						wnode("SearchField", "Search", 28, 600, 319, 28, true)))),
			want: `Settings 150,32 75x20
Control Centre 16,64 343x26
Face ID 16,548 343x22
Search 28,600 319x28
`,
		},
	} {
		got, _, _ := wdaScreenElements(&c.root, 1, w, h, "app:"+c.name)
		if g := boxes(got); g != c.want {
			t.Errorf("%s:\n%s\nwant:\n%s", c.name, g, c.want)
		}
	}
}
