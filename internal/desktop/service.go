package desktop

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxSnapsPerJob = 16
	sessionIdle    = 45 * time.Minute
)

// Grant identifies an organization-member task; nil for the device owner's own tasks.
type Grant struct {
	ID  string
	For string
}

// AppApprovalRequest asks the user to approve one or more desktop apps for a cloud task.
type AppApprovalRequest struct {
	JobID  string
	Title  string
	Apps   []string
	Reason string
	Grant  *Grant
}

// ActionApprovalRequest asks the user to confirm a sensitive write action (send, delete, etc.).
type ActionApprovalRequest struct {
	JobID  string
	Title  string
	App    string
	Cmd    string
	Target string
	Grant  *Grant
}

// Approver lets the host (e.g. Pinky UI / approval center) approve apps and sensitive actions.
// When nil, approvals are auto-allowed only if AutoApprove is true; otherwise denied.
type Approver interface {
	ApproveApps(ctx context.Context, req AppApprovalRequest) (bool, error)
	ApproveAction(ctx context.Context, req ActionApprovalRequest) (bool, error)
}

// Options configures a Desktop Service instance.
type Options struct {
	Bin           string
	Run           Runner // optional override for tests
	TempDir       string // where temporary screenshots are written before base64 encoding
	Approver      Approver
	AutoApprove   func() bool // owner desktop auto-approve (apps + sensitive actions)
	FullMode      func() bool // owner desktop full mode (bypasses app allowlist; never applies to grants)
	GrantAuto     func() bool // org-member desktop auto-approve
}

// Service manages per-job desktop sessions, policy enforcement, and agent-desktop execution.
type Service struct {
	opt  Options
	run  Runner
	mu   sync.Mutex
	jobs map[string]*jobSession
}

type jobSession struct {
	grantKey string
	apps     []string
	refused  []string
	snaps    []*SnapRecord // LRU slice, newest at end
	windows  map[string]*WindowInfo
	last     time.Time
	mu       sync.Mutex // serialize commands within one job
}

// NewService creates a new desktop Service.
func NewService(opt Options) *Service {
	runner := opt.Run
	if runner == nil {
		bin := opt.Bin
		runner = func(ctx context.Context, argv []string, timeout time.Duration) map[string]any {
			return RunBinary(ctx, bin, argv, timeout)
		}
	}
	return &Service{
		opt:  opt,
		run:  runner,
		jobs: map[string]*jobSession{},
	}
}

// Probe checks whether agent-desktop is available and responding.
func (s *Service) Probe(ctx context.Context) (ready bool, bin string, errMsg string) {
	bin = s.opt.Bin
	if bin == "" {
		bin = FindBinary()
	}
	env := s.run(ctx, []string{"list-apps"}, 15*time.Second)
	if asBool(env["ok"]) {
		return true, bin, ""
	}
	errObj, _ := env["error"].(map[string]any)
	return false, bin, asStr(errObj["message"], 300)
}

// EndJob drops a job's session state (approved apps, snapshots, window cache).
func (s *Service) EndJob(jobID string) {
	s.mu.Lock()
	delete(s.jobs, jobID)
	s.mu.Unlock()
}

// DropGrants immediately terminates all active organization-member desktop sessions.
func (s *Service) DropGrants() {
	s.mu.Lock()
	for id, js := range s.jobs {
		if js.grantKey != "" {
			delete(s.jobs, id)
		}
	}
	s.mu.Unlock()
}

func (s *Service) session(jobID string, grant *Grant) (*jobSession, error) {
	if jobID == "" {
		return nil, newErr("BAD_PARAMS", "缺少有效的任务号")
	}
	wantKey := ""
	if grant != nil {
		wantKey = grant.ID + "\x00" + grant.For
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for id, js := range s.jobs {
		if now.Sub(js.last) > sessionIdle {
			delete(s.jobs, id)
		}
	}
	js := s.jobs[jobID]
	if js != nil {
		if js.grantKey != wantKey {
			return nil, newErr("CLOUD_DENIED", "任务的来历和之前不一致")
		}
		js.last = now
		return js, nil
	}
	js = &jobSession{
		grantKey: wantKey,
		windows:  map[string]*WindowInfo{},
		last:     now,
	}
	s.jobs[jobID] = js
	return js, nil
}

func (s *Service) autoFor(grant *Grant) bool {
	if grant != nil {
		return s.opt.GrantAuto != nil && s.opt.GrantAuto()
	}
	return s.opt.AutoApprove != nil && s.opt.AutoApprove()
}

func (s *Service) fullFor(grant *Grant) bool {
	if grant != nil {
		return false // full mode is owner-only
	}
	return s.opt.FullMode != nil && s.opt.FullMode()
}

// RequestApps handles the cloud `apps` command: validates and requests approval for desktop apps.
func (s *Service) RequestApps(ctx context.Context, jobID, jobTitle string, grant *Grant, params map[string]any) (map[string]any, error) {
	js, err := s.session(jobID, grant)
	if err != nil {
		return nil, err
	}
	js.mu.Lock()
	defer js.mu.Unlock()

	var rawAdd []string
	if add, ok := params["add"].([]any); ok {
		for _, v := range add {
			rawAdd = append(rawAdd, asStr(v, 100))
		}
	} else if str, ok := params["add"].(string); ok && str != "" {
		rawAdd = append(rawAdd, str)
	}
	reason := asStr(params["reason"], 200)
	cleaned, bad, overflow := CleanApps(rawAdd)

	auto := s.autoFor(grant)
	var ask, grantNow []string
	for _, a := range cleaned {
		if containsStr(js.apps, a) || containsStr(js.refused, a) {
			continue
		}
		if auto {
			grantNow = append(grantNow, a)
		} else {
			ask = append(ask, a)
		}
	}

	capLimit := AppsMax
	if auto {
		capLimit = 50
	}
	for _, a := range grantNow {
		if !containsStr(js.apps, a) && len(js.apps) < capLimit {
			js.apps = append(js.apps, a)
		}
	}

	if len(ask) > 0 {
		allowed := false
		if s.opt.Approver != nil {
			var aerr error
			allowed, aerr = s.opt.Approver.ApproveApps(ctx, AppApprovalRequest{
				JobID:  jobID,
				Title:  jobTitle,
				Apps:   ask,
				Reason: reason,
				Grant:  grant,
			})
			if aerr != nil {
				return nil, newErr("APPROVAL_FAILED", aerr.Error())
			}
		}
		if allowed {
			for _, a := range ask {
				if !containsStr(js.apps, a) && len(js.apps) < AppsMax {
					js.apps = append(js.apps, a)
				}
			}
		} else {
			for _, a := range ask {
				if !containsStr(js.refused, a) {
					js.refused = append(js.refused, a)
				}
			}
		}
	}

	var lines []string
	grantedStr := "（无）"
	if len(js.apps) > 0 {
		grantedStr = strings.Join(js.apps, "、")
	}
	lines = append(lines, "本任务可以操作："+grantedStr)
	var no []string
	for _, a := range cleaned {
		if containsStr(js.refused, a) {
			no = append(no, a)
		}
	}
	if len(no) > 0 {
		lines = append(lines, "用户不同意："+strings.Join(no, "、")+"。不要再申请。")
	}
	if len(overflow) > 0 {
		lines = append(lines, fmt.Sprintf("超出一个任务最多 %d 个应用的上限，这次没有询问：%s", AppsMax, strings.Join(overflow, "、")))
	}
	if len(bad) > 0 {
		lines = append(lines, "不能申请（浏览器、密码管理器、终端这类一律不碰，或名字不合法）："+strings.Join(bad, "、"))
	}
	return map[string]any{
		"text": strings.Join(lines, "\n"),
		"apps": append([]string(nil), js.apps...),
	}, nil
}

// Run executes one cloud `desktop` command (or a `steps` batch).
func (s *Service) Run(ctx context.Context, jobID, jobTitle string, grant *Grant, params map[string]any) (map[string]any, error) {
	js, err := s.session(jobID, grant)
	if err != nil {
		return nil, err
	}
	js.mu.Lock()
	defer js.mu.Unlock()
	js.last = time.Now()

	if rawSteps, ok := params["steps"].([]any); ok {
		return s.runStepsLocked(ctx, js, jobID, jobTitle, grant, rawSteps)
	}
	return s.runOneLocked(ctx, js, jobID, jobTitle, grant, params, true)
}

func (s *Service) runStepsLocked(ctx context.Context, js *jobSession, jobID, jobTitle string, grant *Grant, raw []any) (map[string]any, error) {
	steps, err := CheckSteps(raw)
	if err != nil {
		return nil, err
	}
	var out []string
	for i, st := range steps {
		res, err := s.runOneLocked(ctx, js, jobID, jobTitle, grant, st, false)
		if err != nil {
			out = append(out, fmt.Sprintf("⏸ 第 %d/%d 步 %s：%s", i+1, len(steps), asStr(st["cmd"], 40), err.Error()))
			out = append(out, fmt.Sprintf("剩下 %d 步没做。", len(steps)-i-1))
			return map[string]any{"text": strings.Join(out, "\n"), "stopped": true}, nil
		}
		out = append(out, fmt.Sprintf("— %d/%d %s\n%s", i+1, len(steps), asStr(st["cmd"], 40), asStr(res["text"], 0)))
	}
	return map[string]any{"text": strings.Join(out, "\n\n")}, nil
}

func (s *Service) runOneLocked(ctx context.Context, js *jobSession, jobID, jobTitle string, grant *Grant, params map[string]any, allowSensitive bool) (map[string]any, error) {
	full := s.fullFor(grant)
	sessionName := "cloud-" + sanitizeSession(jobID)
	timeout := hostTimeout(params, 30*time.Second, full)

	// Full mode raw argv escape hatch.
	if full {
		if rawArgv, ok := params["argv"].([]any); ok {
			argv := make([]string, 0, len(rawArgv)+1)
			for _, v := range rawArgv {
				argv = append(argv, asStr(v, 100000))
			}
			if !FullArgvOK(argv) {
				return nil, newErr("DESKTOP_DENIED", "argv 不合法")
			}
			hasSession := false
			for _, a := range argv {
				if strings.HasPrefix(a, "--session") {
					hasSession = true
					break
				}
			}
			if !hasSession {
				argv = append(argv, "--session="+sessionName)
			}
			env := s.run(ctx, argv, timeout)
			cmd := argv[0]
			if !asBool(env["ok"]) {
				errObj, _ := env["error"].(map[string]any)
				code := asStr(errObj["code"], 40)
				if code == "" {
					code = "INTERNAL"
				}
				return nil, newErr(code, RenderEnvelope(cmd, env, nil))
			}
			return map[string]any{"text": RenderEnvelope(cmd, env, nil)}, nil
		}
	}

	// Pre-populate windows cache if referencing an unknown window id.
	if winID := asStr(params["window"], 40); winID != "" {
		if _, exists := js.windows[winID]; !exists {
			env := s.run(ctx, []string{"list-windows", "--session=" + sessionName}, 15*time.Second)
			if asBool(env["ok"]) {
				if list, ok := env["data"].([]any); ok {
					cacheWindows(js, list)
				}
			}
		}
	}

	autoDesk := s.autoFor(grant)
	chk, err := CheckDesktop(params, CheckContext{
		Channel:  "cloud",
		Session:  sessionName,
		Full:     full,
		AutoApps: autoDesk,
		Apps:     js.apps,
		Refused:  js.refused,
		Lookup:   func(id string) *SnapRecord { return findSnap(js, id) },
		Windows:  func(id string) *WindowInfo { return js.windows[id] },
	})
	if err != nil {
		return nil, err
	}

	if !full {
		if chk.Sensitive == "pay" {
			name := ""
			if chk.Target != nil {
				name = chk.Target.Name
			}
			return nil, newErr("PAY_REFUSED", fmt.Sprintf("「%s」像是要花钱的按钮。桌面能力不代做付款，请用户亲手点。", name))
		}
		if chk.Sensitive == "sensitive" {
			name := ""
			if chk.Target != nil {
				name = chk.Target.Name
			}
			if !allowSensitive {
				return nil, newErr("NEEDS_SINGLE_CALL", fmt.Sprintf("「%s」是发送/删除一类的动作，批处理不代做。单独调用一次 desktop %s。", name, chk.Cmd))
			}
			if !autoDesk {
				allowed := false
				if s.opt.Approver != nil {
					var aerr error
					allowed, aerr = s.opt.Approver.ApproveAction(ctx, ActionApprovalRequest{
						JobID:  jobID,
						Title:  jobTitle,
						App:    chk.App,
						Cmd:    chk.Cmd,
						Target: name,
						Grant:  grant,
					})
					if aerr != nil {
						return nil, newErr("APPROVAL_FAILED", aerr.Error())
					}
				}
				if !allowed {
					return nil, newErr("CONFIRM_DECLINED", fmt.Sprintf("用户没有同意 %s「%s」（%s），没有执行。这是明确的「别做」，不要换个方式重试。", chk.Cmd, name, chk.App))
				}
			}
		}
	}

	// Handle screenshot output file cleanly (works over 20MB WSS, no 1MB Native Messaging limit).
	shotFile := ""
	if chk.Cmd == "screenshot" {
		dir := s.opt.TempDir
		if dir == "" {
			dir = os.TempDir()
		}
		_ = os.MkdirAll(dir, 0o700)
		shotFile = filepath.Join(dir, fmt.Sprintf("pinky-desk-%d-%d.png", os.Getpid(), time.Now().UnixNano()))
		chk.Argv = append(chk.Argv, shotFile)
		defer os.Remove(shotFile)
	}

	env := s.run(ctx, chk.Argv, timeout)

	if asBool(env["ok"]) {
		switch chk.Cmd {
		case "snapshot", "find":
			if data, ok := env["data"].(map[string]any); ok {
				rec := RecordOf(data)
				if rec != nil {
					if rec.App == "" {
						rec.App = chk.App
					}
					if !full && chk.Cmd == "snapshot" {
						if err := CheckObserved(rec); err != nil {
							return nil, err
						}
					}
					rememberSnap(js, rec, chk.Cmd == "find")
				}
			}
		case "list-windows":
			if list, ok := env["data"].([]any); ok {
				cacheWindows(js, list)
				if !full {
					env["data"] = FilterWindows(list, "cloud")
				}
			}
		case "screenshot":
			if shotFile != "" {
				if raw, rerr := os.ReadFile(shotFile); rerr == nil && len(raw) > 0 {
					w, h := 0, 0
					if data, ok := env["data"].(map[string]any); ok {
						w = clampInt(data["width"], 0, 100000, 0)
						h = clampInt(data["height"], 0, 100000, 0)
					}
					label := "桌面截图"
					if w > 0 && h > 0 {
						label = fmt.Sprintf("截图 %d×%d", w, h)
					}
					return map[string]any{
						"text":    label,
						"dataUrl": "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw),
					}, nil
				}
			}
			// Fallback if agent-desktop returned inline base64 data.
			if data, ok := env["data"].(map[string]any); ok {
				if b64 := asStr(data["data"], 0); b64 != "" {
					format := asStr(data["format"], 16)
					if format == "" {
						format = "png"
					}
					return map[string]any{
						"text":    fmt.Sprintf("截图 %v×%v", data["width"], data["height"]),
						"dataUrl": fmt.Sprintf("data:image/%s;base64,%s", format, b64),
					}, nil
				}
			}
		}
	}

	if autoDesk && chk.App != "" {
		k := AppKey(chk.App)
		if k != "" && !containsStr(js.apps, k) && len(js.apps) < 50 {
			js.apps = append(js.apps, k)
		}
	}

	text := RenderEnvelope(chk.Cmd, env, chk.Target)
	if !asBool(env["ok"]) {
		errObj, _ := env["error"].(map[string]any)
		code := asStr(errObj["code"], 40)
		if code == "" {
			code = "INTERNAL"
		}
		return nil, newErr(code, text)
	}
	return map[string]any{"text": text}, nil
}

func hostTimeout(params map[string]any, base time.Duration, full bool) time.Duration {
	maxT := 90 * time.Second
	if full {
		maxT = 7 * time.Minute
	}
	d := base
	if params["timeout"] != nil {
		ms := clampInt(params["timeout"], 0, int(maxT.Milliseconds()), 0)
		if ms > 0 {
			d = time.Duration(ms)*time.Millisecond + 10*time.Second
		}
	}
	if d < base {
		d = base
	}
	if d > maxT {
		d = maxT
	}
	return d
}

func sanitizeSession(jobID string) string {
	var b strings.Builder
	for _, r := range jobID {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
		if b.Len() >= 56 {
			break
		}
	}
	if b.Len() == 0 {
		return "job"
	}
	return b.String()
}

func cacheWindows(js *jobSession, list []any) {
	for _, item := range list {
		w, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := asStr(w["id"], 40)
		if id == "" {
			continue
		}
		js.windows[id] = &WindowInfo{
			ID:    id,
			App:   asStr(w["app_name"], 80),
			Title: asStr(w["title"], 200),
		}
	}
}

func findSnap(js *jobSession, id string) *SnapRecord {
	for i := len(js.snaps) - 1; i >= 0; i-- {
		if js.snaps[i].ID == id {
			return js.snaps[i]
		}
	}
	return nil
}

func rememberSnap(js *jobSession, rec *SnapRecord, merge bool) {
	for i, existing := range js.snaps {
		if existing.ID == rec.ID {
			if merge {
				for k, v := range existing.Refs {
					if _, has := rec.Refs[k]; !has {
						rec.Refs[k] = v
					}
				}
			}
			js.snaps = append(js.snaps[:i], js.snaps[i+1:]...)
			break
		}
	}
	js.snaps = append(js.snaps, rec)
	if len(js.snaps) > maxSnapsPerJob {
		js.snaps = js.snaps[len(js.snaps)-maxSnapsPerJob:]
	}
}
