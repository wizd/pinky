package policy

import (
	"testing"

	"github.com/DIYgod/pinky/internal/screen"
)

// Read-only mode types into an app's own search box that reads as no field,
// only its placeholder (Xianyu, GitHub issue #76), and still into no other
// field.
func TestReadOnlyImpliedSearchBox(t *testing.T) {
	xianyu := screen.App{Name: "闲鱼", ID: "com.taobao.fleamarket"}
	el := func(role, label string, y int) screen.Element {
		return screen.Element{Role: role, Label: label, Bounds: screen.Rect{X: 100, Y: y, W: 600, H: 80}}
	}
	search := func(els ...screen.Element) *screen.Screen {
		return &screen.Screen{App: xianyu, Width: 1170, Height: 2532, Keyboard: true, Elements: append([]screen.Element{
			el(screen.RoleButton, "返回", 150),
			el(screen.RoleText, "搜索宝贝/帖子/用户", 150),
			el(screen.RoleButton, "搜索", 150),
		}, els...)}
	}
	noKeyboard := search()
	noKeyboard.Keyboard = false
	buttonOnly := &screen.Screen{App: xianyu, Width: 1170, Height: 2532, Keyboard: true, Elements: []screen.Element{
		el(screen.RoleButton, "搜索", 150),
		el(screen.RoleText, "你好", 1500),
	}}
	low := &screen.Screen{App: xianyu, Width: 1170, Height: 2532, Keyboard: true, Elements: []screen.Element{
		el(screen.RoleText, "搜索聊天记录", 1500),
	}}
	e := commitsEngine(t)
	for _, tc := range []struct {
		name   string
		target *screen.Element
		s      *screen.Screen
		want   Decision
	}{
		{"placeholder at the top", nil, search(), Allow},
		{"placeholder as the target", &search().Elements[1], search(), Allow},
		{"no keyboard", nil, noKeyboard, Deny},
		{"another field on screen", nil, search(el(screen.RoleInput, "留言", 2000)), Deny},
		{"only a search button", nil, buttonOnly, Deny},
		{"search words low on the screen", nil, low, Deny},
		{"an ordinary field", &screen.Element{Role: screen.RoleInput, Label: "留言", States: []string{screen.StateFocused}}, search(), Deny},
		{"no screen", nil, nil, Deny},
	} {
		in := Input{Op: OpType, App: xianyu, Text: "奥特曼", Target: tc.target, Screen: tc.s, ReadOnly: true}
		v := e.Evaluate(in)
		if v.Decision != tc.want || (tc.want == Deny && v.Rule != RuleReadOnly) {
			t.Errorf("%s: %+v, want %v", tc.name, v, tc.want)
		}
	}
}

// A field is a search box by its name or its resource id, never by the text
// typed into it (GitHub issue #269): a chat's compose field that holds "Did
// you find it?" is none, and a search box that only its hint names stays one
// once it holds text.
func TestSearchFieldByName(t *testing.T) {
	for _, tc := range []struct {
		name string
		el   screen.Element
		want bool
	}{
		{"a search label", screen.Element{Label: "Search"}, true},
		{"a message that names search", screen.Element{Label: "Did you find it?", Content: "Did you find it?", Hint: "Message"}, false},
		{"a message after the field's name", screen.Element{Label: "Message, Did you find it?", Content: "Did you find it?"}, false},
		{"text in a box its hint names", screen.Element{Label: "cats", Content: "cats", Hint: "Search"}, true},
		{"text after the box's name", screen.Element{Label: "搜索, cats", Content: "cats"}, true},
		{"text in a box its id names", screen.Element{Label: "cats", Content: "cats", ID: "com.example.app:id/search_src_text"}, true},
	} {
		el := tc.el
		el.Role = screen.RoleInput
		if got := IsSearchField(&el); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	if IsSearchField(nil) {
		t.Error("no field is a search field")
	}

	// Read-only, the agent types on into a search box that holds text, and
	// not into a chat's composer whose message names search.
	chat := screen.App{Name: "Chatter", ID: "com.example.chatter"}
	focused := []string{screen.StateFocused, screen.StateEditable}
	e := commitsEngine(t)
	for _, tc := range []struct {
		name string
		el   screen.Element
		want Decision
	}{
		{"a search box that holds text", screen.Element{Role: screen.RoleInput, Label: "保温", Content: "保温", Hint: "搜索", States: focused}, Allow},
		{"a composer whose message names search", screen.Element{Role: screen.RoleInput, Label: "帮我搜索一下", Content: "帮我搜索一下", Hint: "发消息", States: focused}, Deny},
	} {
		el := tc.el
		v := e.Evaluate(Input{Op: OpType, App: chat, Text: "杯", Target: &el, ReadOnly: true})
		if v.Decision != tc.want || (tc.want == Deny && v.Rule != RuleReadOnly) {
			t.Errorf("read-only, %s: %+v, want %v", tc.name, v, tc.want)
		}
	}
}

// A field is a search box when its name says that search is what it is
// for, by a search word where its language puts what a field does, or when
// its resource id names search. A search word elsewhere makes none: in the
// channel or person a compose field names ("Message #find-a-job",
// "Message Findlay Smith"), empty or holding text, or in the package of
// the app the field is in.
func TestSearchFieldByPurpose(t *testing.T) {
	for _, tc := range []struct {
		name string
		el   screen.Element
		want bool
	}{
		{"search, then what", screen.Element{Label: "Search messages"}, true},
		{"find, then where", screen.Element{Label: "Find in conversation"}, true},
		{"a channel's search box", screen.Element{Label: "Search in #find-a-job"}, true},
		{"search in Spanish", screen.Element{Label: "Buscar en el chat"}, true},
		{"search in Chinese", screen.Element{Label: "搜索"}, true},
		{"a Chinese placeholder that starts with search", screen.Element{Label: "搜索本地或网络结果"}, true},
		{"a Chinese placeholder that says where", screen.Element{Label: "在微信中搜索"}, true},
		{"a Chinese prompt to type a search", screen.Element{Label: "请输入搜索内容"}, true},
		{"a Chinese prompt to type, then search", screen.Element{Label: "输入关键词搜索"}, true},
		{"Japanese, search last", screen.Element{Label: "YouTube を検索"}, true},
		{"Korean, search first", screen.Element{Label: "검색어를 입력하세요"}, true},
		{"Korean, search last", screen.Element{Label: "채팅방 검색"}, true},
		{"an Android id that names search", screen.Element{ID: "android:id/search_src_text"}, true},
		{"an iOS identifier that names search", screen.Element{ID: "SearchTextField"}, true},
		{"an id that runs words together", screen.Element{ID: "com.example.app:id/searchbox"}, true},

		{"a channel's compose field", *findAJob(""), false},
		{"a channel's compose field that holds text", *findAJob("Any leads?"), false},
		{"a channel's compose field as iOS reads it", screen.Element{Label: "Message #find-a-job, Any leads?", Content: "Any leads?"}, false},
		{"a channel named for search", screen.Element{Label: "Message #search-team"}, false},
		{"someone's handle", screen.Element{Label: "Message @findme"}, false},
		{"someone's name", screen.Element{Label: "Message Findlay Smith"}, false},
		{"a group's name in Chinese", screen.Element{Label: "发送给 专利检索"}, false},
		{"a field that does more than search", screen.Element{Label: "Ask Meta AI or Search"}, false},
		{"an app whose package names search", screen.Element{Label: "Message", ID: "com.example.searchapp:id/message_input"}, false},
		{"an id with research in it", screen.Element{ID: "com.example.notes:id/research_notes"}, false},
	} {
		el := tc.el
		el.Role = screen.RoleInput
		if got := IsSearchField(&el); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}

	// Read-only, the agent types into the channel's search box, and not
	// into its compose field.
	e := commitsEngine(t)
	for _, tc := range []struct {
		name string
		el   *screen.Element
		want Decision
	}{
		{"the channel's search box", &screen.Element{Role: screen.RoleInput, Label: "Search in #find-a-job"}, Allow},
		{"the channel's compose field", findAJob(""), Deny},
		{"the channel's compose field that holds text", findAJob("Any leads?"), Deny},
	} {
		v := e.Evaluate(Input{Op: OpType, App: slack, Text: "remote", Target: tc.el, ReadOnly: true})
		if v.Decision != tc.want || (tc.want == Deny && v.Rule != RuleReadOnly) {
			t.Errorf("read-only, %s: %+v, want %v", tc.name, v, tc.want)
		}
	}
}
