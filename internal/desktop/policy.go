// Package desktop runs agent-desktop commands with deterministic safety policy
// enforcement, snapshot ref tracking, and compact model-facing rendering.
//
// The policy rules mirror vcorp-chrome's extension/desktop-policy.js so cloud
// agents get identical safety guarantees without routing through Chrome Native
// Messaging (no 1MB reply cap, no per-call Node cold start, native screenshots).
package desktop

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Error is a structured desktop policy or execution error with a stable code.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

func newErr(code, msg string) *Error { return &Error{Code: code, Message: msg} }

// CmdSpec describes one allowed agent-desktop subcommand.
type CmdSpec struct {
	Kind  string // "read" | "write"
	Cloud bool
	Local bool
	Ref   bool
}

// Cmds is the allowlist of supported agent-desktop subcommands.
// Unlike Chrome Native Messaging, Pinky connects over a 20MB WebSocket, so
// screenshot is allowed for cloud tasks.
var Cmds = map[string]CmdSpec{
	"list-apps":           {Kind: "read", Cloud: true, Local: true},
	"list-windows":        {Kind: "read", Cloud: true, Local: true},
	"snapshot":            {Kind: "read", Cloud: true, Local: true},
	"find":                {Kind: "read", Cloud: true, Local: true},
	"get":                 {Kind: "read", Cloud: true, Local: true, Ref: true},
	"screenshot":          {Kind: "read", Cloud: true, Local: true},
	"wait":                {Kind: "read", Cloud: true, Local: true},
	"click":               {Kind: "write", Cloud: true, Local: true, Ref: true},
	"double-click":        {Kind: "write", Cloud: true, Local: true, Ref: true},
	"right-click":         {Kind: "write", Cloud: true, Local: true, Ref: true},
	"type":                {Kind: "write", Cloud: true, Local: true, Ref: true},
	"set-value":           {Kind: "write", Cloud: true, Local: true, Ref: true},
	"clear":               {Kind: "write", Cloud: true, Local: true, Ref: true},
	"focus":               {Kind: "write", Cloud: true, Local: true, Ref: true},
	"select":              {Kind: "write", Cloud: true, Local: true, Ref: true},
	"toggle":              {Kind: "write", Cloud: true, Local: true, Ref: true},
	"check":               {Kind: "write", Cloud: true, Local: true, Ref: true},
	"uncheck":             {Kind: "write", Cloud: true, Local: true, Ref: true},
	"expand":              {Kind: "write", Cloud: true, Local: true, Ref: true},
	"collapse":            {Kind: "write", Cloud: true, Local: true, Ref: true},
	"scroll":              {Kind: "write", Cloud: true, Local: true, Ref: true},
	"scroll-to":           {Kind: "write", Cloud: true, Local: true, Ref: true},
	"press":               {Kind: "write", Cloud: true, Local: true},
	"launch":              {Kind: "write", Cloud: true, Local: true},
	"focus-window":        {Kind: "write", Cloud: false, Local: true},
	"clipboard-set":       {Kind: "write", Cloud: true, Local: true},
	"clipboard-get":       {Kind: "read", Cloud: false, Local: true},
	"list-notifications":  {Kind: "read", Cloud: false, Local: true},
	"notification-action": {Kind: "write", Cloud: false, Local: true},
}

const (
	StepsMax = 20
	AppsMax  = 10
)

var (
	refRe      = regexp.MustCompile(`^@s[a-z0-9]{4,40}:e\d{1,6}$`)
	refSnapRe  = regexp.MustCompile(`^@(s[a-z0-9]+):e\d+$`)
	refElemRe  = regexp.MustCompile(`:(e\d+)$`)
	sessionRe  = regexp.MustCompile(`^[\w-]{1,64}$`)
	windowRe   = regexp.MustCompile(`^w-\d{1,20}$`)
	comboRe    = regexp.MustCompile(`(?i)^[a-z0-9][a-z0-9+_-]{0,39}$`)
	roleRe     = regexp.MustCompile(`^[a-z_-]{1,30}$`)
	browserRe  = regexp.MustCompile("(?i)\\s[-–—]\\s(Google Chrome|Chromium|Microsoft\u200b? Edge|Brave|Mozilla Firefox|Opera|Vivaldi|Arc)$")
	payRe      = regexp.MustCompile(`(?i)支付|付款|下单|结算|购买|充值|提现|转账|打赏|续费|红包|pay\s?now|checkout|place\s?order|buy\s?now|purchase|transfer`)
	sensitiveRe = regexp.MustCompile(`(?i)发送|发布|提交|删除|移除|清空|卸载|格式化|退出登录|注销|send|submit|publish|delete|remove|erase|uninstall|format|sign\s?out|log\s?out`)
)

var browserApps = map[string]bool{
	"chrome": true, "google chrome": true, "msedge": true, "microsoft edge": true,
	"brave": true, "brave browser": true, "chromium": true, "firefox": true,
	"mozilla firefox": true, "opera": true, "vivaldi": true, "arc": true,
	"safari": true, "yandex": true, "360se": true, "360chrome": true,
	"qqbrowser": true, "sogouexplorer": true, "doubao": true,
}

var secretApps = map[string]bool{
	"1password": true, "1password 7": true, "1password 8": true, "bitwarden": true,
	"keepass": true, "keepassxc": true, "lastpass": true, "dashlane": true,
	"enpass": true, "keychain access": true, "passwords": true, "keeper": true,
	"nordpass": true, "roboform": true, "proton pass": true,
}

var cloudDeniedApps = map[string]bool{
	"powershell": true, "windows powershell": true, "powershell_ise": true, "pwsh": true,
	"cmd": true, "command prompt": true, "windowsterminal": true, "terminal": true,
	"iterm": true, "iterm2": true, "conhost": true, "wt": true, "openconsole": true,
	"wsl": true, "bash": true, "sh": true, "zsh": true, "wscript": true, "cscript": true,
	"mshta": true, "rundll32": true, "python": true, "python3": true, "node": true,
	"explorer": true, "regedit": true, "mmc": true, "taskmgr": true, "sechealthui": true,
	"systemsettings": true, "control": true, "system preferences": true, "system settings": true,
	"mstsc": true, "gnome-terminal": true, "konsole": true, "xterm": true, "alacritty": true,
	"wezterm": true, "kitty": true, "warp": true, "ghostty": true,
	"cursor": true, "code": true, "visual studio code": true, "windsurf": true,
	"zed": true, "goose": true, "claude": true, "codex": true,
}

// IsValidAppName checks whether raw is a safe process/application name without paths.
func IsValidAppName(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" || len([]rune(s)) > 80 {
		return false
	}
	if strings.ContainsAny(s, `/\:`) {
		return false
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || r == ' ' || r == '.' || r == '_' || r == '(' || r == ')' || r == '-' {
			continue
		}
		return false
	}
	return true
}

// AppKey normalizes a process or application name for allowlist/blocklist comparisons.
func AppKey(raw string) string {
	s := strings.TrimSpace(raw)
	if i := strings.LastIndexAny(s, `/\`); i >= 0 {
		s = s[i+1:]
	}
	s = strings.ToLower(s)
	for _, ext := range []string{".exe", ".app", ".bat", ".cmd", ".lnk"} {
		if strings.HasSuffix(s, ext) {
			s = strings.TrimSuffix(s, ext)
			break
		}
	}
	if len(s) > 80 {
		s = s[:80]
	}
	return s
}

func IsBrowserApp(app string) bool { return browserApps[AppKey(app)] }

func IsBrowserMainTitle(title string) bool { return browserRe.MatchString(title) }

// DeniedApp returns a human-readable denial reason if the app is blocked on channel.
func DeniedApp(app, channel string) string {
	k := AppKey(app)
	if k == "" {
		return ""
	}
	if secretApps[k] {
		return fmt.Sprintf("%s 是密码管理器，桌面能力不碰它", app)
	}
	if channel == "cloud" && cloudDeniedApps[k] {
		return fmt.Sprintf("云端任务不能操作 %s", app)
	}
	return ""
}

// Sensitivity classifies a target control label as "pay", "sensitive", or "".
func Sensitivity(name string) string {
	if payRe.MatchString(name) {
		return "pay"
	}
	if sensitiveRe.MatchString(name) {
		return "sensitive"
	}
	return ""
}

// RefInfo describes one interactive element captured in a snapshot.
type RefInfo struct {
	Role string
	Name string
}

// WindowInfo is the cached app/title for a window id.
type WindowInfo struct {
	ID    string
	App   string
	Title string
}

// SnapRecord tracks the ownership and refs of one desktop snapshot.
type SnapRecord struct {
	ID         string
	App        string
	Window     *WindowInfo
	FileDialog bool
	Refs       map[string]RefInfo
}

// SnapshotIDOf extracts the snapshot id from a full ref such as "@s8f3k2p9:e8".
func SnapshotIDOf(ref string) string {
	m := refSnapRe.FindStringSubmatch(ref)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

// IsFileDialogTree detects native OS file open/save dialogs (and rejects web document spoofing).
func IsFileDialogTree(tree any) bool {
	var hasName, hasOK, hasWeb bool
	var walk func(n any, depth int)
	walk = func(n any, depth int) {
		if depth > 40 || hasWeb {
			return
		}
		m, ok := n.(map[string]any)
		if !ok {
			return
		}
		role := strings.ToLower(asStr(m["role"], 40))
		if role == "document" || role == "root_web_area" || role == "webarea" {
			hasWeb = true
			return
		}
		if nid, ok := m["native_id"].(map[string]any); ok {
			val := asStr(nid["value"], 40)
			if val == "1148" {
				hasName = true
			}
			if val == "1" && role == "button" {
				hasOK = true
			}
		}
		if children, ok := m["children"].([]any); ok {
			for _, c := range children {
				walk(c, depth+1)
			}
		}
	}
	walk(tree, 0)
	return !hasWeb && hasName && hasOK
}

// RecordOf builds a SnapRecord from a snapshot or find envelope's data payload.
func RecordOf(data map[string]any) *SnapRecord {
	if data == nil {
		return nil
	}
	sid := asStr(data["snapshot_id"], 64)
	if sid == "" {
		return nil
	}
	refs := map[string]RefInfo{}
	count := 0
	var walk func(node any, depth int)
	walk = func(node any, depth int) {
		if depth > 60 || count > 4000 {
			return
		}
		m, ok := node.(map[string]any)
		if !ok {
			return
		}
		if rid := asStr(m["ref_id"], 80); rid != "" {
			if em := refElemRe.FindStringSubmatch(rid); len(em) == 2 {
				refs[em[1]] = RefInfo{Role: asStr(m["role"], 30), Name: asStr(m["name"], 80)}
				count++
			}
		}
		if children, ok := m["children"].([]any); ok {
			for _, c := range children {
				walk(c, depth+1)
			}
		}
	}
	walk(data["tree"], 0)
	walk(data["match"], 0)
	if matches, ok := data["matches"].([]any); ok {
		for _, item := range matches {
			walk(item, 0)
		}
	}
	var win *WindowInfo
	if wm, ok := data["window"].(map[string]any); ok {
		win = &WindowInfo{
			ID:    asStr(wm["id"], 40),
			Title: asStr(wm["title"], 200),
		}
	}
	return &SnapRecord{
		ID:         sid,
		App:        asStr(data["app"], 80),
		Window:     win,
		FileDialog: data["tree"] != nil && IsFileDialogTree(data["tree"]),
		Refs:       refs,
	}
}

func browserGate(app, title string, fileDialog, preflight bool) string {
	if !IsBrowserApp(app) || fileDialog {
		return ""
	}
	if preflight && title != "" && !IsBrowserMainTitle(title) {
		return ""
	}
	t := ""
	if title != "" {
		r := []rune(title)
		if len(r) > 40 {
			r = r[:40]
		}
		t = fmt.Sprintf("「%s」", string(r))
	}
	return fmt.Sprintf("不能操作浏览器窗口（%s%s）：网页用浏览器工具；浏览器弹出的打开/另存为对话框，先 list-windows 拿到它的 window 再 snapshot。", app, t)
}

// CheckObserved re-verifies a snapshot after it returns from agent-desktop.
func CheckObserved(rec *SnapRecord) error {
	if rec == nil {
		return nil
	}
	title := ""
	if rec.Window != nil {
		title = rec.Window.Title
	}
	if gate := browserGate(rec.App, title, rec.FileDialog, false); gate != "" {
		return newErr("DESKTOP_DENIED", gate)
	}
	return nil
}

// FilterWindows removes or marks browser main windows and denied apps.
func FilterWindows(list []any, channel string) []any {
	out := make([]any, 0, len(list))
	for _, item := range list {
		w, ok := item.(map[string]any)
		if !ok {
			continue
		}
		appName := asStr(w["app_name"], 120)
		title := asStr(w["title"], 300)
		main := IsBrowserApp(appName) && IsBrowserMainTitle(title)
		if main && channel == "cloud" {
			continue
		}
		if main {
			cp := shallowCopy(w)
			cp["blocked"] = "浏览器主窗口：用浏览器工具操作"
			out = append(out, cp)
			continue
		}
		if why := DeniedApp(appName, channel); why != "" {
			if channel == "cloud" {
				continue
			}
			cp := shallowCopy(w)
			cp["blocked"] = why
			out = append(out, cp)
			continue
		}
		out = append(out, w)
	}
	return out
}

// CheckContext provides per-task state to CheckDesktop.
type CheckContext struct {
	Channel  string // "cloud" | "local"
	Session  string
	Full     bool
	AutoApps bool
	Apps     []string // approved app keys
	Refused  []string // refused app keys
	Lookup   func(snapshotID string) *SnapRecord
	Windows  func(windowID string) *WindowInfo
}

// CheckedCmd is the validated invocation returned by CheckDesktop.
type CheckedCmd struct {
	Cmd       string
	Argv      []string
	Kind      string
	App       string
	Target    *RefInfo
	Sensitive string
}

// CheckDesktop validates one desktop command and constructs a safe argv slice.
func CheckDesktop(params map[string]any, ctx CheckContext) (*CheckedCmd, error) {
	if params == nil {
		params = map[string]any{}
	}
	channel := "local"
	if ctx.Channel == "cloud" {
		channel = "cloud"
	}
	full := ctx.Full
	cmd := asStr(params["cmd"], 40)
	spec, ok := Cmds[cmd]
	if !ok {
		extra := ""
		if full {
			extra = "：其它命令用 argv 原样传"
		}
		shown := cmd
		if shown == "" {
			shown = "（没写 cmd）"
		}
		return nil, newErr("DESKTOP_DENIED", fmt.Sprintf("desktop 不支持 %s%s", shown, extra))
	}
	if !full {
		allowed := (channel == "cloud" && spec.Cloud) || (channel == "local" && spec.Local)
		if !allowed {
			who := "本机"
			if channel == "cloud" {
				who = "云端任务"
			}
			return nil, newErr("DESKTOP_DENIED", fmt.Sprintf("%s不能用 desktop %s", who, cmd))
		}
		if asBool(params["headed"]) && channel == "cloud" {
			return nil, newErr("DESKTOP_DENIED", "云端任务不能用真实鼠标键盘（headed）")
		}
	}

	argv := []string{cmd}
	app := strings.TrimSpace(asStr(params["app"], 80))
	win := asStr(params["window"], 40)
	if win != "" && !windowRe.MatchString(win) {
		return nil, newErr("DESKTOP_DENIED", "window 要用 list-windows 给的 id，如 w-460112")
	}
	title := ""
	if win != "" {
		var w *WindowInfo
		if ctx.Windows != nil {
			w = ctx.Windows(win)
		}
		if w == nil && !full {
			return nil, newErr("DESKTOP_DENIED", fmt.Sprintf("不认识窗口 %s：先 list-windows", win))
		}
		if w != nil {
			if app == "" {
				app = w.App
			}
			title = w.Title
			if AppKey(w.App) != AppKey(app) {
				return nil, newErr("DESKTOP_DENIED", fmt.Sprintf("窗口 %s 属于 %s，不是 %s", win, w.App, app))
			}
		}
	}

	var rec *SnapRecord
	var target *RefInfo
	if spec.Ref || params["root"] != nil {
		rawRef := params["root"]
		if spec.Ref {
			rawRef = params["ref"]
		}
		ref := asStr(rawRef, 60)
		if !refRe.MatchString(ref) {
			return nil, newErr("DESKTOP_DENIED", "ref 要用快照里完整的形式，如 @s8f3k2p9:e8")
		}
		if ctx.Lookup != nil {
			rec = ctx.Lookup(SnapshotIDOf(ref))
		}
		if rec == nil && !full {
			return nil, newErr("DESKTOP_DENIED", fmt.Sprintf("不认识 %s 所属的快照：先在这个会话里 snapshot 一次", ref))
		}
		if rec != nil {
			app = rec.App
			if rec.Window != nil {
				title = rec.Window.Title
			}
			if em := refElemRe.FindStringSubmatch(ref); len(em) == 2 {
				if info, exists := rec.Refs[em[1]]; exists {
					cp := info
					target = &cp
				}
			}
			if spec.Ref && target == nil && !full {
				return nil, newErr("DESKTOP_DENIED", fmt.Sprintf("快照里没有记录 %s：先重新 snapshot 再点，不能按猜测编号操作", ref))
			}
		}
		if spec.Ref {
			argv = append(argv, ref)
		} else {
			argv = append(argv, "--root", ref)
		}
	}

	appless := map[string]bool{
		"list-apps": true, "clipboard-set": true, "clipboard-get": true,
		"list-notifications": true, "notification-action": true,
	}
	if !full && app == "" && !appless[cmd] && !(cmd == "wait" && params["ms"] != nil && params["text"] == nil) {
		if channel == "cloud" || cmd != "list-windows" {
			return nil, newErr("DESKTOP_DENIED", fmt.Sprintf("desktop %s 要给 app 或 window", cmd))
		}
	}
	if app != "" && !full {
		if !IsValidAppName(app) {
			return nil, newErr("DESKTOP_DENIED", fmt.Sprintf("应用名不合法（不能包含路径或特殊字符）：%s", app))
		}
		if why := DeniedApp(app, channel); why != "" {
			return nil, newErr("DESKTOP_DENIED", why)
		}
		key := AppKey(app)
		autoOk := ctx.AutoApps && !containsStr(ctx.Refused, key)
		if channel == "cloud" && !autoOk && !containsStr(ctx.Apps, key) {
			return nil, newErr("APP_NOT_APPROVED", fmt.Sprintf("本任务还不能操作 %s。先用 apps 申请，用户点头之后再来。", app))
		}
		if cmd != "list-windows" {
			fd := rec != nil && rec.FileDialog
			preflight := cmd == "snapshot" && win != "" && rec == nil
			if gate := browserGate(app, title, fd, preflight); gate != "" {
				return nil, newErr("DESKTOP_DENIED", gate)
			}
		}
	}

	opt := func(name, val string) { argv = append(argv, name+"="+val) }
	where := func() {
		if win != "" {
			opt("--window-id", win)
		} else if app != "" {
			opt("--app", app)
		}
	}
	var tail []string

	switch cmd {
	case "list-windows":
		if app != "" {
			opt("--app", app)
		}
	case "snapshot":
		if rec == nil {
			where()
		}
		if !asBool(params["all"]) {
			argv = append(argv, "-i")
		}
		argv = append(argv, "--compact")
		if asBool(params["skeleton"]) {
			argv = append(argv, "--skeleton")
		}
		if params["timeout"] != nil {
			opt("--timeout-ms", strconv.Itoa(clampInt(params["timeout"], 500, 20000, 3000)))
		}
	case "find":
		if rec == nil {
			where()
		}
		if params["role"] == nil && params["name"] == nil && params["text"] == nil {
			return nil, newErr("DESKTOP_DENIED", "find 要给 role / name / text 里至少一个")
		}
		if params["role"] != nil {
			role := asStr(params["role"], 30)
			if !roleRe.MatchString(role) {
				return nil, newErr("DESKTOP_DENIED", "role 不合法")
			}
			opt("--role", role)
		}
		if params["name"] != nil {
			opt("--name", asStr(params["name"], 200))
		}
		if params["text"] != nil {
			opt("--text", asStr(params["text"], 200))
		}
		if params["nth"] != nil {
			opt("--nth", strconv.Itoa(clampInt(params["nth"], 0, 500, 0)))
		} else {
			opt("--limit", "20")
		}
	case "get":
		if params["property"] != nil {
			prop := asStr(params["property"], 10)
			switch prop {
			case "text", "value", "title", "bounds", "role", "states":
				opt("--property", prop)
			default:
				return nil, newErr("DESKTOP_DENIED", "property 不合法")
			}
		}
	case "screenshot":
		where()
	case "wait":
		if params["text"] != nil {
			opt("--text", asStr(params["text"], 200))
			opt("--app", app)
			opt("--timeout", strconv.Itoa(clampInt(params["timeout"], 100, 60000, 10000)))
		} else if params["windowTitle"] != nil {
			opt("--window", asStr(params["windowTitle"], 200))
			opt("--timeout", strconv.Itoa(clampInt(params["timeout"], 100, 60000, 10000)))
		} else {
			argv = append(argv, strconv.Itoa(clampInt(params["ms"], 0, 30000, 1000)))
		}
	case "type":
		if params["text"] == nil {
			return nil, newErr("DESKTOP_DENIED", "type 要给 text")
		}
		tail = append(tail, asStr(params["text"], 5000))
	case "set-value", "select":
		if params["value"] == nil {
			return nil, newErr("DESKTOP_DENIED", fmt.Sprintf("%s 要给 value", cmd))
		}
		tail = append(tail, asStr(params["value"], 5000))
	case "scroll":
		dir := asStr(params["direction"], 10)
		switch dir {
		case "up", "down", "left", "right":
		default:
			dir = "down"
		}
		opt("--direction", dir)
		opt("--amount", strconv.Itoa(clampInt(params["amount"], 1, 50, 3)))
	case "press":
		combo := asStr(params["keys"], 40)
		if !comboRe.MatchString(combo) {
			return nil, newErr("DESKTOP_DENIED", "keys 要写成 return / escape / ctrl+s 这样")
		}
		if channel == "cloud" && !full {
			parts := strings.Split(strings.ToLower(combo), "+")
			has := func(k string) bool { return containsStr(parts, k) }
			sys := has("win") || has("super") || has("meta") ||
				(has("cmd") && (has("space") || has("tab") || has("q"))) ||
				(has("alt") && (has("tab") || has("f4") || has("space"))) ||
				(has("ctrl") && has("alt")) ||
				(has("ctrl") && has("shift") && has("esc"))
			if sys {
				return nil, newErr("DESKTOP_DENIED", fmt.Sprintf("云端不能发送系统级快捷键：%s", combo))
			}
		}
		argv = append(argv, combo)
		where()
	case "launch":
		tail = append(tail, app)
	case "focus-window":
		where()
	case "clipboard-set":
		if params["text"] == nil {
			return nil, newErr("DESKTOP_DENIED", "clipboard-set 要给 text")
		}
		tail = append(tail, asStr(params["text"], 20000))
	case "list-notifications":
		if params["app"] != nil {
			opt("--app", asStr(params["app"], 80))
		}
		opt("--limit", "20")
	case "notification-action":
		by := asStr(params["app"], 80)
		if by == "" {
			return nil, newErr("DESKTOP_DENIED", "notification-action 要给 app：通知来自哪个应用")
		}
		if IsBrowserApp(by) || strings.Contains(strings.ToLower(by), "vcorp") || strings.Contains(strings.ToLower(by), "pinky") {
			return nil, newErr("DESKTOP_DENIED", "不能替用户点浏览器或 Pinky 发出的通知——那里面有任务批准和付款确认")
		}
		opt("--expected-app", by)
		argv = append(argv, strconv.Itoa(clampInt(params["index"], 1, 100, 1)))
		tail = append(tail, asStr(params["action"], 60))
	}

	if asBool(params["headed"]) {
		argv = append(argv, "--headed")
	}
	session := asStr(ctx.Session, 64)
	if session != "" {
		if !sessionRe.MatchString(session) {
			return nil, newErr("DESKTOP_DENIED", "session 不合法")
		}
		if cmd != "list-apps" && cmd != "clipboard-set" && cmd != "clipboard-get" {
			opt("--session", session)
		}
	}
	if len(tail) > 0 {
		argv = append(argv, "--")
		argv = append(argv, tail...)
	}

	sens := ""
	if spec.Kind == "write" && target != nil {
		sens = Sensitivity(target.Name)
	}
	return &CheckedCmd{
		Cmd:       cmd,
		Argv:      argv,
		Kind:      spec.Kind,
		App:       app,
		Target:    target,
		Sensitive: sens,
	}, nil
}

// CheckSteps validates a batch steps list.
func CheckSteps(raw []any) ([]map[string]any, error) {
	if len(raw) == 0 {
		return nil, newErr("DESKTOP_DENIED", "steps 要是非空数组")
	}
	if len(raw) > StepsMax {
		return nil, newErr("DESKTOP_DENIED", fmt.Sprintf("steps 最多 %d 步", StepsMax))
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		st, ok := item.(map[string]any)
		if !ok {
			return nil, newErr("DESKTOP_DENIED", "steps 的每一步都要是对象")
		}
		if st["steps"] != nil {
			return nil, newErr("DESKTOP_DENIED", "steps 不能嵌套")
		}
		cmd := asStr(st["cmd"], 40)
		if _, exists := Cmds[cmd]; !exists {
			return nil, newErr("DESKTOP_DENIED", fmt.Sprintf("steps 里不支持 %s", cmd))
		}
		out = append(out, st)
	}
	return out, nil
}

// CleanApps filters requested app names for the cloud `apps` command.
func CleanApps(raw []string) (apps, bad, overflow []string) {
	var all []string
	for _, item := range raw {
		if !IsValidAppName(item) {
			r := []rune(item)
			if len(r) > 40 {
				r = r[:40]
			}
			bad = append(bad, string(r))
			continue
		}
		k := AppKey(item)
		if k == "" || IsBrowserApp(k) || DeniedApp(k, "cloud") != "" {
			r := []rune(item)
			if len(r) > 40 {
				r = r[:40]
			}
			bad = append(bad, string(r))
			continue
		}
		if !containsStr(all, k) {
			all = append(all, k)
		}
	}
	if len(all) > AppsMax {
		return all[:AppsMax], bad, all[AppsMax:]
	}
	return all, bad, nil
}

// FullArgvOK checks raw argv passed in desktop full mode.
func FullArgvOK(argv []string) bool {
	if len(argv) == 0 || len(argv) > 200 {
		return false
	}
	for _, a := range argv {
		if len(a) > 100000 || strings.ContainsRune(a, 0) {
			return false
		}
	}
	return true
}

func asStr(v any, max int) string {
	if v == nil {
		return ""
	}
	s := fmt.Sprint(v)
	s = strings.ReplaceAll(s, "\x00", "")
	if max > 0 && len(s) > max {
		// Truncate cleanly at rune boundary.
		var b strings.Builder
		for _, r := range s {
			if b.Len()+len(string(r)) > max {
				break
			}
			b.WriteRune(r)
		}
		return b.String()
	}
	return s
}

func asBool(v any) bool {
	b, ok := v.(bool)
	return ok && b
}

func clampInt(v any, lo, hi, dflt int) int {
	var n int
	switch x := v.(type) {
	case float64:
		n = int(x)
	case int:
		n = x
	case int64:
		n = int(x)
	case string:
		p, err := strconv.Atoi(strings.TrimSpace(x))
		if err != nil {
			return dflt
		}
		n = p
	default:
		return dflt
	}
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}

func containsStr(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func shallowCopy(m map[string]any) map[string]any {
	cp := make(map[string]any, len(m)+1)
	for k, v := range m {
		cp[k] = v
	}
	return cp
}

// MachineIDFilePath returns the shared machine-id path (~/.vcorp-chrome/machine-id)
// so Pinky and vcorp-chrome on the same machine can correlate via the same machineId.
func MachineIDFilePath(homeDir string) string {
	return filepath.Join(homeDir, ".vcorp-chrome", "machine-id")
}
