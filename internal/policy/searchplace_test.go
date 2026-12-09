package policy

import (
	"strings"
	"testing"

	"github.com/DIYgod/pinky/internal/screen"
)

// The phone of GitHub issue #156 is 1080x2400 (Xiaomi 12X).
const issueW, issueH = 1080, 2400

func rect(x, y, w, h int) screen.Rect { return screen.Rect{X: x, Y: y, W: w, H: h} }

// pddBox is Pinduoduo's search box as uiautomator reads it without Pinky's
// accessibility service: an EditText whose text is a suggested term in
// place of a hint, and whose resource id says nothing.
func pddBox() screen.Element {
	return screen.Element{Ref: 2, Role: screen.RoleInput, Label: "羽绒服女冬季", ID: "com.xunmeng.pinduoduo:id/pdd",
		Bounds: rect(210, 114, 570, 96), States: []string{screen.StateFocused, screen.StateEditable}}
}

// pddSearch is Pinduoduo's search page: back, the box with a camera icon
// in it, "搜索" beside it, and the history and suggestions below. Options
// drop the button or the headings.
func pddSearch(button, headings bool) *screen.Screen {
	els := []screen.Element{
		{Ref: 1, Role: screen.RoleButton, Label: "返回", Bounds: rect(0, 108, 120, 108)},
		pddBox(),
		{Ref: 3, Role: screen.RoleButton, Bounds: rect(792, 132, 60, 60)}, // the camera, no label
	}
	if button {
		els = append(els, screen.Element{Ref: 4, Role: screen.RoleButton, Label: "搜索", Bounds: rect(912, 126, 144, 72)})
	}
	if headings {
		els = append(els,
			screen.Element{Role: screen.RoleText, Label: "历史搜索", Bounds: rect(36, 270, 200, 60)},
			screen.Element{Ref: 5, Role: screen.RoleButton, Label: "羽绒服", Bounds: rect(36, 350, 160, 70)},
			screen.Element{Ref: 6, Role: screen.RoleButton, Label: "保温杯", Bounds: rect(220, 350, 160, 70)},
			screen.Element{Role: screen.RoleText, Label: "搜索发现", Bounds: rect(36, 470, 200, 60)},
			screen.Element{Ref: 7, Role: screen.RoleButton, Label: "加绒卫衣", Bounds: rect(36, 550, 400, 70)},
		)
	} else {
		els = append(els, screen.Element{Ref: 5, Role: screen.RoleButton, Label: "羽绒服", Bounds: rect(36, 350, 160, 70)})
	}
	return &screen.Screen{App: screen.App{Name: "拼多多", ID: "com.xunmeng.pinduoduo"}, Width: issueW, Height: issueH,
		Keyboard: true, Elements: els}
}

// A session read-only types into Pinduoduo's search box, which names
// itself by neither its label nor its id (GitHub issue #156), and into no
// other field that only sits near a search word.
func TestReadOnlySearchBoxByPlace(t *testing.T) {
	chat := screen.App{Name: "Chatter", ID: "com.example.chatter"}
	shop := screen.App{Name: "Dinely", ID: "com.example.dinely"}
	focused := []string{screen.StateFocused, screen.StateEditable}
	editable := []string{screen.StateEditable}
	scr := func(app screen.App, els ...screen.Element) *screen.Screen {
		return &screen.Screen{App: app, Width: issueW, Height: issueH, Keyboard: true, Elements: els}
	}

	// A chat: a search icon in the top bar, the composer above the keyboard.
	composer := screen.Element{Ref: 3, Role: screen.RoleInput, Label: "发消息", Bounds: rect(120, 1380, 700, 100), States: focused}
	chatScreen := scr(chat,
		screen.Element{Ref: 1, Role: screen.RoleButton, Label: "返回", Bounds: rect(0, 108, 120, 108)},
		screen.Element{Ref: 2, Role: screen.RoleButton, Label: "iv_search", ID: "com.example.chatter:id/iv_search", Bounds: rect(960, 120, 96, 96)},
		screen.Element{Role: screen.RoleText, Label: "帮我搜索一下这个", Bounds: rect(36, 600, 600, 80)},
		composer,
		screen.Element{Ref: 4, Role: screen.RoleButton, Label: "发送", Bounds: rect(840, 1390, 200, 80)},
	)
	// A comment box at the top of a post's page, "发布" beside it, and a
	// search link elsewhere.
	comment := screen.Element{Ref: 2, Role: screen.RoleInput, Label: "说点什么…", Bounds: rect(36, 200, 800, 100), States: focused}
	commentScreen := scr(chat,
		comment,
		screen.Element{Ref: 3, Role: screen.RoleButton, Label: "发布", Bounds: rect(860, 210, 180, 80)},
		screen.Element{Ref: 4, Role: screen.RoleButton, Label: "搜索", Bounds: rect(860, 1000, 180, 80)},
		screen.Element{Role: screen.RoleText, Label: "搜索聊天记录", Bounds: rect(36, 1200, 400, 60)},
	)
	// The same box with a "Search chat history" link on its row.
	commentRow := scr(chat,
		comment,
		screen.Element{Ref: 3, Role: screen.RoleButton, Label: "搜索聊天记录", Bounds: rect(860, 210, 180, 80)},
	)
	// An address form at the top of the page, a search button on its first
	// row, as an address book's own search.
	name := screen.Element{Ref: 2, Role: screen.RoleInput, Label: "收货人", Bounds: rect(36, 200, 800, 100), States: focused}
	addressScreen := scr(shop,
		name,
		screen.Element{Ref: 3, Role: screen.RoleButton, Label: "搜索", Bounds: rect(860, 210, 180, 80)},
		screen.Element{Ref: 4, Role: screen.RoleInput, Label: "手机号码", Bounds: rect(36, 320, 800, 100), States: editable},
		screen.Element{Ref: 5, Role: screen.RoleInput, Label: "详细地址", Bounds: rect(36, 440, 800, 100), States: editable},
	)
	// A payment's amount field alone at the top, with a search button.
	amount := screen.Element{Ref: 2, Role: screen.RoleInput, Label: "¥ 200", Content: "¥ 200", Bounds: rect(36, 200, 800, 100), States: focused}
	payScreen := scr(shop,
		amount,
		screen.Element{Ref: 3, Role: screen.RoleButton, Label: "搜索", Bounds: rect(860, 210, 180, 80)},
		screen.Element{Ref: 4, Role: screen.RoleButton, Label: "确认付款", Bounds: rect(36, 1300, 1000, 120)},
	)
	// A sign-in's code field alone at the top, with "历史搜索" on screen.
	code := screen.Element{Ref: 2, Role: screen.RoleInput, Label: "验证码", Bounds: rect(36, 200, 800, 100), States: focused}
	loginScreen := scr(shop,
		code,
		screen.Element{Ref: 3, Role: screen.RoleButton, Label: "搜索", Bounds: rect(860, 210, 180, 80)},
		screen.Element{Role: screen.RoleText, Label: "历史搜索", Bounds: rect(36, 400, 200, 60)},
	)
	// A sign-in's phone number at the top, the code field below.
	phone := screen.Element{Ref: 2, Role: screen.RoleInput, Label: "请输入手机号", Bounds: rect(36, 200, 800, 100), States: focused}
	phoneScreen := scr(shop,
		phone,
		screen.Element{Ref: 3, Role: screen.RoleButton, Label: "搜索", Bounds: rect(860, 210, 180, 80)},
		screen.Element{Ref: 4, Role: screen.RoleInput, Label: "验证码", Bounds: rect(36, 320, 800, 100), States: editable},
	)
	// A tall note field at the top, a search button beside it.
	note := screen.Element{Ref: 2, Role: screen.RoleInput, Label: "写点什么", Bounds: rect(36, 150, 800, 400), States: focused}
	noteScreen := scr(shop,
		note,
		screen.Element{Ref: 3, Role: screen.RoleButton, Label: "搜索", Bounds: rect(860, 210, 180, 80)},
	)
	// A field halfway down, with a search button on its row.
	mid := screen.Element{Ref: 2, Role: screen.RoleInput, Label: "备注", Bounds: rect(36, 1100, 800, 100), States: focused}
	midScreen := scr(shop,
		mid,
		screen.Element{Ref: 3, Role: screen.RoleButton, Label: "搜索", Bounds: rect(860, 1110, 180, 80)},
	)

	box := pddBox()
	e := Default()
	if err := e.SetPreset(PresetPayments); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		target screen.Element
		s      *screen.Screen
		want   Decision
	}{
		{"Pinduoduo's search page", box, pddSearch(true, true), Allow},
		{"Pinduoduo, the search button only", box, pddSearch(true, false), Allow},
		{"Pinduoduo, the headings only", box, pddSearch(false, true), Allow},
		{"Pinduoduo, no search button or heading", box, pddSearch(false, false), Deny},
		{"a chat's composer", composer, chatScreen, Deny},
		{"a comment box at the top", comment, commentScreen, Deny},
		{"a comment box beside a longer search link", comment, commentRow, Deny},
		{"an address form", name, addressScreen, Deny},
		{"a payment's amount", amount, payScreen, Deny},
		{"a sign-in's code", code, loginScreen, Deny},
		{"a sign-in's phone number", phone, phoneScreen, Deny},
		{"a tall note field", note, noteScreen, Deny},
		{"a field halfway down", mid, midScreen, Deny},
	} {
		target := tc.target
		in := Input{Op: OpType, App: tc.s.App, Text: "保温杯", Target: &target, Screen: tc.s, ReadOnly: true, ReadOnlyAccess: true}
		if got := IsSearchBox(&target, tc.s); got != (tc.want == Allow) {
			t.Errorf("%s: IsSearchBox %v", tc.name, got)
		}
		v := e.Evaluate(in)
		// A code field is refused before read-only mode is asked.
		if v.Decision != tc.want || (tc.want == Deny && v.Rule != RuleReadOnly && v.Rule != RuleCredentials) {
			t.Errorf("%s: %+v, want %v", tc.name, v, tc.want)
		}
	}
}

// A session read-only types into WeChat's search box on iPhone, which
// names nothing and whose placeholder comes as a text of its own over it
// (GitHub issue #269), whether or not the keyboard's keys are listed, and
// into no field that only a text near it or a text that is no placeholder
// names search. Enter in that box still counts as sending a message.
func TestReadOnlySearchPlaceholder(t *testing.T) {
	const w, h = 1179, 2556 // an iPhone's pixels; the issue's elements lie where it saw them
	wechat := screen.App{Name: "微信", ID: "com.tencent.xin"}
	focused := []string{screen.StateFocused, screen.StateEditable}
	editable := []string{screen.StateEditable}
	box := screen.Element{Ref: 54, Role: screen.RoleInput, Bounds: rect(102, 229, 963, 84), States: focused}
	placeholder := screen.Element{Ref: 55, Role: screen.RoleText, Label: "搜索本地或网络结果", Bounds: rect(150, 247, 658, 48)}
	// page is WeChat's search page with the box and what it shows below it,
	// with the placeholder or without it.
	page := func(withPlaceholder bool) []screen.Element {
		els := []screen.Element{box}
		if withPlaceholder {
			els = append(els, placeholder)
		}
		return append(els,
			screen.Element{Ref: 56, Role: screen.RoleButton, Label: "取消", Bounds: rect(1077, 241, 90, 60)},
			screen.Element{Role: screen.RoleText, Label: "搜索指定内容", Bounds: rect(420, 420, 339, 54)},
			screen.Element{Ref: 57, Role: screen.RoleButton, Label: "朋友圈", Bounds: rect(120, 540, 260, 90)},
			screen.Element{Ref: 58, Role: screen.RoleButton, Label: "文章", Bounds: rect(460, 540, 260, 90)},
			screen.Element{Ref: 59, Role: screen.RoleButton, Label: "公众号", Bounds: rect(800, 540, 260, 90)},
		)
	}
	// As the issue saw it, the keyboard's return key is listed and Pinky
	// does not know the keyboard; with a keyboard Pinky knows, its keys
	// are left out.
	listed := &screen.Screen{App: wechat, Width: w, Height: h, Elements: append(page(true),
		screen.Element{Ref: 97, Role: screen.RoleButton, Label: "搜索", Bounds: rect(915, 2250, 224, 84)})}
	known := &screen.Screen{App: wechat, Width: w, Height: h, Keyboard: true, KeyboardFrame: rect(0, 1548, w, 1008), Elements: page(true)}
	// A text that names search below the field is no placeholder.
	below := &screen.Screen{App: wechat, Width: w, Height: h, Keyboard: true, KeyboardFrame: rect(0, 1548, w, 1008), Elements: page(false)}
	// A chat's composer above the keyboard, the message drawn in it.
	composer := screen.Element{Ref: 3, Role: screen.RoleInput, Bounds: rect(120, 1420, 800, 100), States: focused}
	chat := &screen.Screen{App: wechat, Width: w, Height: h, Keyboard: true, KeyboardFrame: rect(0, 1548, w, 1008), Elements: []screen.Element{
		{Ref: 1, Role: screen.RoleButton, Label: "返回", Bounds: rect(0, 160, 120, 120)},
		composer,
		{Role: screen.RoleText, Label: "Did you find it?", Bounds: rect(150, 1446, 400, 48)},
		{Ref: 4, Role: screen.RoleButton, Label: "发送", Bounds: rect(940, 1430, 200, 80)},
	}}
	// An address form whose first field draws "搜索地址" in it.
	street := screen.Element{Ref: 2, Role: screen.RoleInput, Bounds: rect(36, 229, 1100, 100), States: focused}
	form := &screen.Screen{App: wechat, Width: w, Height: h, Keyboard: true, Elements: []screen.Element{
		street,
		{Role: screen.RoleText, Label: "搜索地址", Bounds: rect(60, 255, 300, 48)},
		{Ref: 3, Role: screen.RoleInput, Label: "收货人", Bounds: rect(36, 349, 1100, 100), States: editable},
		{Ref: 4, Role: screen.RoleInput, Label: "手机号码", Bounds: rect(36, 469, 1100, 100), States: editable},
	}}

	e := Default()
	if err := e.SetPreset(PresetPayments); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		target screen.Element
		s      *screen.Screen
		want   Decision
	}{
		{"WeChat's search box, the return key listed", box, listed, Allow},
		{"WeChat's search box, the keyboard known", box, known, Allow},
		{"a text that names search below the field", box, below, Deny},
		{"a chat's composer with its message drawn in it", composer, chat, Deny},
		{"an address form whose first field draws its placeholder", street, form, Deny},
	} {
		target := tc.target
		in := Input{Op: OpType, App: tc.s.App, Text: "周报", Target: &target, Screen: tc.s, ReadOnly: true, ReadOnlyAccess: true}
		if got := IsSearchBox(&target, tc.s); got != (tc.want == Allow) {
			t.Errorf("%s: IsSearchBox %v", tc.name, got)
		}
		if v := e.Evaluate(in); v.Decision != tc.want || (tc.want == Deny && v.Rule != RuleReadOnly) {
			t.Errorf("%s: %+v, want %v", tc.name, v, tc.want)
		}
	}

	// Enter in that box still sends: only a field that names itself a
	// search box sends nothing, lest a chat's compose field with a text
	// that names search over it send without asking. With preset 1 it asks
	// "Messages", and read-only, where it would ask, refuses it.
	commits := commitsEngine(t)
	for _, tc := range []struct {
		name string
		in   Input
	}{
		{"enter", Input{Op: OpKey, Key: "enter", App: wechat, Target: &box, Screen: known}},
		{"enter, no field shown as focused", Input{Op: OpKey, Key: "enter", App: wechat, Screen: known}},
		{"submit", Input{Op: OpType, App: wechat, Text: "周报", Submit: true, Target: &box, Screen: known}},
	} {
		if v := commits.Evaluate(tc.in); v.Decision != Ask || v.Rule != "Messages" || !v.Has(SendMessage) {
			t.Errorf("%s in WeChat's search box with preset 1: %+v, want to ask Messages", tc.name, v)
		}
		in := tc.in
		in.ReadOnly = true
		if v := commits.Evaluate(in); v.Decision != Deny || v.Rule != RuleReadOnly {
			t.Errorf("%s in WeChat's search box read-only with preset 1: %+v, want deny", tc.name, v)
		}
	}
}

// protonBox, protonClose and protonHeading are Proton Mail's search page on
// a Pixel 9a (1080x2424) as GitHub issue #281 saw it: the focused box, which
// names nothing and shows no hint, "Close search" left of it in the top bar,
// and the heading of the recent searches below. The issue gave only their
// middles (@603,83, @75,85 and @471,253); the bounds are made up around them.
var (
	protonBox     = screen.Element{Ref: 259, Role: screen.RoleInput, Bounds: rect(150, 20, 906, 126), States: []string{screen.StateFocused}}
	protonClose   = screen.Element{Ref: 258, Role: screen.RoleButton, Label: "Close search", Bounds: rect(12, 22, 126, 126)}
	protonHeading = screen.Element{Ref: 813, Role: screen.RoleText, Label: "Recent mail searches", Bounds: rect(42, 226, 858, 54)}
)

var proton = screen.App{Name: "Proton Mail", ID: "ch.protonmail.android"}

// protonScreen is a screen of Proton Mail with the keyboard up.
func protonScreen(els ...screen.Element) *screen.Screen {
	return &screen.Screen{App: proton, Width: 1080, Height: 2424, Keyboard: true, KeyboardFrame: rect(0, 1500, 1080, 924), Elements: els}
}

// A read-only task types into Proton Mail's search box (GitHub issue #281),
// known by the button that closes search on its row or by the heading of the
// recent searches below it, each of which is enough; and into no field that
// only a bare "Close", a message that mentions recent searches, or a button
// that closes search elsewhere on the screen lies near.
func TestReadOnlyProtonMailSearch(t *testing.T) {
	focused := []string{screen.StateFocused}
	// A reply's compose field above the keyboard, "Close search" at the top.
	composer := screen.Element{Ref: 3, Role: screen.RoleInput, Bounds: rect(42, 1380, 850, 120), States: focused}
	reply := protonScreen(protonClose, composer, screen.Element{Ref: 4, Role: screen.RoleButton, Label: "Send", Bounds: rect(910, 1390, 130, 100)})
	// The box's place, with other texts near it.
	mention := protonScreen(protonBox, screen.Element{Role: screen.RoleText, Label: "I cleared my recent mail searches", Bounds: rect(42, 400, 900, 60)})
	bareClose := protonClose
	bareClose.Label = "Close"
	longHeading := protonHeading
	longHeading.Label = "Recent mail and contact searches"
	offRow := protonClose
	offRow.Bounds = rect(42, 1200, 400, 126)

	e := Default()
	if err := e.SetPreset(PresetPayments); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		target screen.Element
		s      *screen.Screen
		want   Decision
	}{
		{"Proton Mail's search page", protonBox, protonScreen(protonClose, protonBox, protonHeading), Allow},
		{"Proton Mail, the button that closes search only", protonBox, protonScreen(protonClose, protonBox), Allow},
		{"Proton Mail, the heading only", protonBox, protonScreen(protonBox, protonHeading), Allow},
		{"Proton Mail, neither", protonBox, protonScreen(protonBox), Deny},
		{"a compose field at the bottom, Close search at the top", composer, reply, Deny},
		{"a message that mentions recent mail searches", protonBox, mention, Deny},
		{"a bare Close beside the field", protonBox, protonScreen(bareClose, protonBox), Deny},
		{"more than two words between recent and searches", protonBox, protonScreen(protonBox, longHeading), Deny},
		{"Close search off the field's row", protonBox, protonScreen(protonBox, offRow), Deny},
	} {
		target := tc.target
		if got := IsSearchBox(&target, tc.s); got != (tc.want == Allow) {
			t.Errorf("%s: IsSearchBox %v", tc.name, got)
		}
		// As the issue: phone_connect { read_only: true }.
		in := Input{Op: OpType, App: proton, Text: "invoice", Target: &target, Screen: tc.s, ReadOnly: true}
		v := e.Evaluate(in)
		if v.Decision != tc.want || (tc.want == Deny && (v.Rule != RuleReadOnly || !strings.Contains(v.Reason, "may type only into search fields"))) {
			t.Errorf("%s: %+v, want %v", tc.name, v, tc.want)
		}
	}

	// The issue's own call submits the search. With the default preset,
	// which asks before payments only, it goes through. With preset 1, Enter
	// in a box known only by its place still sends and asks "Messages", which
	// read-only refuses (TestReadOnlySearchPlaceholder); typing alone does not.
	page := protonScreen(protonClose, protonBox, protonHeading)
	box := protonBox
	submit := Input{Op: OpType, App: proton, Text: "invoice", Submit: true, Target: &box, Screen: page, ReadOnly: true}
	if v := e.Evaluate(submit); v.Decision != Allow {
		t.Errorf("submit with the default preset: %+v", v)
	}
	commits := commitsEngine(t)
	if v := commits.Evaluate(submit); v.Decision != Deny || v.Rule != RuleReadOnly || !v.Has(SendMessage) ||
		!strings.Contains(v.Reason, "would need approval (Messages)") {
		t.Errorf("submit with preset 1: %+v, want deny for asking Messages", v)
	}
	typed := submit
	typed.Submit = false
	if v := commits.Evaluate(typed); v.Decision != Allow {
		t.Errorf("typing with preset 1: %+v", v)
	}
}

// A text is a search page's heading when it is all of one: a known heading,
// or recent, popular, trending or previous searches with at most two words
// between. A button or an icon closes search when its label says only that,
// in any supported language.
func TestSearchPageCues(t *testing.T) {
	for _, tc := range []struct {
		label string
		want  bool
	}{
		{"Recent mail searches", true},
		{"Recent searches", true},
		{"RECENT SEARCHES", true},
		{"Popular searches", true},
		{"Trending video searches", true},
		{"Previous people searches", true},
		{"Recent search", true},
		{"Search history", true},
		{"历史搜索", true},
		{"최근 검색어", true},

		{"I cleared my recent mail searches", false},
		{"Recent mail searches are kept on this phone", false},
		{"Recent mail and contact searches", false},
		{"Recent mail", false},
		{"Mail searches", false},
		{"Searches", false},
	} {
		if got := isSearchHeading(tc.label); got != tc.want {
			t.Errorf("heading %q: %v, want %v", tc.label, got, tc.want)
		}
	}

	for _, tc := range []struct {
		role, label string
		want        bool
	}{
		{screen.RoleButton, "Close search", true},
		{screen.RoleButton, "Exit search", true},
		{screen.RoleButton, "Cancel Search", true},
		{screen.RoleImage, "Close search", true},
		{screen.RoleButton, "关闭搜索", true},
		{screen.RoleButton, "取消搜索", true},
		{screen.RoleButton, "退出搜索", true},
		{screen.RoleButton, "關閉搜尋", true},
		{screen.RoleButton, "検索を閉じる", true},
		{screen.RoleButton, "검색 닫기", true},
		{screen.RoleButton, "Suche schließen", true},
		{screen.RoleButton, "Fermer la recherche", true},

		{screen.RoleButton, "Close", false},
		{screen.RoleButton, "Cancel", false},
		{screen.RoleButton, "取消", false},
		{screen.RoleButton, "閉じる", false},
		{screen.RoleButton, "Close search history", false},
		{screen.RoleButton, "Search", false},
		{screen.RoleText, "Close search", false},
	} {
		el := screen.Element{Role: tc.role, Label: tc.label}
		if got := closesSearch(&el); got != tc.want {
			t.Errorf("%s %q: %v, want %v", tc.role, tc.label, got, tc.want)
		}
	}
}

// A read-only refusal says where read-only comes from and where it
// changes: the agent's access (Settings › Agents), the agent's own
// request, or Read-only mode (Settings › Safety). Asking the person
// through phone_request_approval lifts none (GitHub issue #156).
func TestReadOnlyReason(t *testing.T) {
	e := Default()
	if err := e.SetPreset(PresetPayments); err != nil {
		t.Fatal(err)
	}
	chat := screen.App{Name: "Chatter", ID: "com.example.chatter"}
	field := screen.Element{Role: screen.RoleInput, Label: "Message", Bounds: rect(36, 1380, 800, 100), States: []string{screen.StateFocused}}
	in := Input{Device: "pixel", Op: OpType, App: chat, Text: "hi", Target: &field,
		Screen: &screen.Screen{App: chat, Width: issueW, Height: issueH, Elements: []screen.Element{field}}}

	access := in
	access.ReadOnly, access.ReadOnlyAccess = true, true
	asked := in
	asked.ReadOnly = true
	for _, tc := range []struct {
		name string
		in   Input
		has  []string
		not  []string
	}{
		{"access", access, []string{"this agent has read-only access", "Settings › Agents", "phone_request_approval"}, []string{"Settings › Safety", "read_only"}},
		{"asked", asked, []string{"this task is read-only", "read_only", "phone_request_approval"}, []string{"Settings › Agents", "Settings › Safety"}},
	} {
		v := e.Evaluate(tc.in)
		if v.Decision != Deny || v.Rule != RuleReadOnly {
			t.Fatalf("%s: %+v", tc.name, v)
		}
		for _, s := range tc.has {
			if !strings.Contains(strings.ToLower(v.Reason), strings.ToLower(s)) {
				t.Errorf("%s: %q lacks %q", tc.name, v.Reason, s)
			}
		}
		for _, s := range tc.not {
			if strings.Contains(v.Reason, s) {
				t.Errorf("%s: %q has %q", tc.name, v.Reason, s)
			}
		}
	}

	if err := e.SetReadOnly("", true); err != nil {
		t.Fatal(err)
	}
	v := e.Evaluate(in)
	if v.Decision != Deny || !strings.Contains(v.Reason, "Read-only mode is on in Pinky's Settings › Safety") ||
		strings.Contains(v.Reason, "Settings › Agents") {
		t.Errorf("global: %+v", v)
	}
	v = e.Evaluate(access)
	if !strings.Contains(v.Reason, "Settings › Agents") || !strings.Contains(v.Reason, "Settings › Safety") {
		t.Errorf("both: %+v", v)
	}
}
