// Package localops provides tiered, policy-bounded local shell and file
// operations for the PC/Mac host node.
//
// Three explicit modes:
//   - "off" (default): shell and file commands are refused.
//   - "workspace": shell cwd and file paths must stay strictly inside one of
//     the user's explicitly registered workspace directories (symlink-checked).
//   - "full": unrestricted home-relative / absolute paths and shell execution
//     (must be explicitly enabled on this computer; never available to org grants).
package localops

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Mode controls what local shell/file operations are permitted.
type Mode string

const (
	ModeOff       Mode = "off"
	ModeWorkspace Mode = "workspace"
	ModeFull      Mode = "full"
)

// ValidMode checks whether raw is a known localops mode.
func ValidMode(raw string) bool {
	switch Mode(strings.ToLower(strings.TrimSpace(raw))) {
	case ModeOff, ModeWorkspace, ModeFull:
		return true
	default:
		return false
	}
}

// NormalizeMode returns a valid Mode, defaulting to ModeOff.
func NormalizeMode(raw string) Mode {
	m := Mode(strings.ToLower(strings.TrimSpace(raw)))
	switch m {
	case ModeWorkspace, ModeFull:
		return m
	default:
		return ModeOff
	}
}

// Workspace is one explicitly authorized directory on this computer.
type Workspace struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"` // absolute cleaned path on disk (never sent to cloud)
}

// WireWorkspace is the sanitized summary sent to Maker in hello/config caps.
type WireWorkspace struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Config holds the live localops configuration.
type Config struct {
	ShellMode  Mode        `json:"shellMode"`
	FileMode   Mode        `json:"fileMode"`
	Workspaces []Workspace `json:"workspaces,omitempty"`
}

// WireWorkspaces returns the sanitized workspace summaries for cloud discovery.
func (c Config) WireWorkspaces() []WireWorkspace {
	if len(c.Workspaces) == 0 {
		return nil
	}
	out := make([]WireWorkspace, 0, len(c.Workspaces))
	for _, w := range c.Workspaces {
		if w.ID != "" && w.Name != "" {
			out = append(out, WireWorkspace{ID: w.ID, Name: w.Name})
		}
	}
	return out
}

// WorkspaceID derives a deterministic opaque id from an absolute directory path.
func WorkspaceID(absPath string) string {
	clean := filepath.Clean(absPath)
	h := sha256.Sum256([]byte("pinky-workspace\n" + strings.ToLower(clean)))
	return "ws_" + hex.EncodeToString(h[:6])
}

// Error is a structured localops error carrying a stable protocol code.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

func newErr(code, msg string) *Error { return &Error{Code: code, Message: msg} }

// sensitiveBaseNames are blocked from reading/writing in workspace mode to
// prevent accidental credential leaks from project folders.
var sensitiveExact = map[string]bool{
	".env": true, ".npmrc": true, ".netrc": true, ".pypirc": true,
	"id_rsa": true, "id_ed25519": true, "id_ecdsa": true, "id_dsa": true,
}

func isSensitiveFile(absPath string) bool {
	base := strings.ToLower(filepath.Base(absPath))
	if sensitiveExact[base] {
		return true
	}
	if strings.HasPrefix(base, ".env.") && !strings.HasSuffix(base, ".example") && !strings.HasSuffix(base, ".sample") && !strings.HasSuffix(base, ".template") {
		return true
	}
	ext := filepath.Ext(base)
	return ext == ".pem" || ext == ".key" || ext == ".p12" || ext == ".pfx"
}

// ResolvePath resolves raw under the active mode and returns the canonical
// absolute path (plus matched Workspace in workspace mode).
//
// In workspace mode, raw may be:
//   - a workspace id ("ws_abc123") or id + subpath ("ws_abc123/src/main.go")
//   - a workspace name + optional subpath ("my-app/README.md")
//   - an absolute or ~/ path that resolves inside an authorized workspace
//   - empty string when exactly one workspace exists (for shell default cwd)
func ResolvePath(raw string, mode Mode, workspaces []Workspace, allowEmptyDefault bool, checkSensitive bool) (string, *Workspace, error) {
	switch mode {
	case ModeOff:
		return "", nil, newErr("FULL_OFF", "这台电脑没有打开本地命令/文件能力。请在电脑上的 Pinky 设置中开启（授权目录模式或完全模式），或运行 pinky vcorp localops workspace|full。")
	case ModeFull:
		abs, err := resolveFullPath(raw, allowEmptyDefault)
		if err != nil {
			return "", nil, err
		}
		return abs, nil, nil
	case ModeWorkspace:
		if len(workspaces) == 0 {
			return "", nil, newErr("NO_WORKSPACE", "这台电脑开启了工作区模式，但还没有添加任何授权目录。请在 Pinky 设置中添加工作区目录，或运行 pinky vcorp workspace add <路径>。")
		}
		abs, ws, err := resolveWorkspacePath(raw, workspaces, allowEmptyDefault)
		if err != nil {
			return "", nil, err
		}
		if checkSensitive && isSensitiveFile(abs) {
			return "", nil, newErr("PERM_DENIED", fmt.Sprintf("工作区模式默认禁止访问敏感凭据文件：%s", filepath.Base(abs)))
		}
		return abs, ws, nil
	default:
		return "", nil, newErr("FULL_OFF", "这台电脑没有打开本地命令/文件能力。")
	}
}

func resolveFullPath(raw string, allowEmpty bool) (string, error) {
	s := strings.TrimSpace(raw)
	if strings.ContainsRune(s, 0) {
		return "", newErr("BAD_PARAMS", "路径包含非法字符")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", newErr("FS_ERROR", "无法获取用户主目录："+err.Error())
	}
	if s == "" {
		if !allowEmpty {
			return "", newErr("BAD_PARAMS", "缺少路径参数")
		}
		return home, nil
	}
	if s == "~" {
		return home, nil
	}
	if strings.HasPrefix(s, "~/") || strings.HasPrefix(s, `~\`) {
		return filepath.Clean(filepath.Join(home, s[2:])), nil
	}
	if filepath.IsAbs(s) {
		return filepath.Clean(s), nil
	}
	return filepath.Clean(filepath.Join(home, s)), nil
}

func resolveWorkspacePath(raw string, workspaces []Workspace, allowEmpty bool) (string, *Workspace, error) {
	s := strings.TrimSpace(raw)
	if strings.ContainsRune(s, 0) {
		return "", nil, newErr("BAD_PARAMS", "路径包含非法字符")
	}
	if s == "" {
		if allowEmpty && len(workspaces) == 1 {
			w := workspaces[0]
			realRoot, err := canonicalPath(w.Path)
			if err != nil {
				return "", nil, newErr("NOT_FOUND", fmt.Sprintf("授权工作区 %s 不存在或不可访问", w.Name))
			}
			return realRoot, &w, nil
		}
		var names []string
		for _, w := range workspaces {
			names = append(names, fmt.Sprintf("%s（%s）", w.ID, w.Name))
		}
		return "", nil, newErr("BAD_PARAMS", "请指定授权工作区路径（可用工作区："+strings.Join(names, "、")+"）")
	}

	// 1. Check explicit workspace ID or Name prefix: "ws_xxx" or "ws_xxx/sub/path"
	normSlash := strings.ReplaceAll(s, `\`, "/")
	head, rest, _ := strings.Cut(normSlash, "/")
	for i := range workspaces {
		w := workspaces[i]
		if head == w.ID || strings.EqualFold(head, w.Name) {
			candidate := w.Path
			if rest != "" {
				candidate = filepath.Join(w.Path, filepath.FromSlash(rest))
			}
			checked, err := verifyInsideWorkspace(candidate, w.Path)
			if err != nil {
				return "", nil, err
			}
			return checked, &w, nil
		}
	}

	// 2. Check direct absolute / tilde path against registered workspace roots
	candidate, err := resolveFullPath(s, false)
	if err != nil {
		return "", nil, err
	}
	for i := range workspaces {
		w := workspaces[i]
		if checked, err := verifyInsideWorkspace(candidate, w.Path); err == nil {
			return checked, &w, nil
		}
	}
	var names []string
	for _, w := range workspaces {
		names = append(names, fmt.Sprintf("%s（%s）", w.ID, w.Name))
	}
	return "", nil, newErr("PERM_DENIED", fmt.Sprintf("路径不在已授权的工作区目录内。可用工作区：%s", strings.Join(names, "、")))
}

// canonicalPath resolves symlinks even when the target leaf does not exist yet
// (by resolving the deepest existing ancestor and re-appending the remaining tail).
func canonicalPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(real), nil
	}
	// Walk up until an existing ancestor is found.
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("path does not exist: %s", p)
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{real}, tail...)
			return filepath.Clean(filepath.Join(parts...)), nil
		}
	}
}

func verifyInsideWorkspace(target, root string) (string, error) {
	realRoot, err := canonicalPath(root)
	if err != nil {
		return "", newErr("NOT_FOUND", "授权工作区目录不存在")
	}
	realTarget, err := canonicalPath(target)
	if err != nil {
		return "", newErr("NOT_FOUND", "目标路径无效或上级目录不存在")
	}
	rel, err := filepath.Rel(realRoot, realTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", newErr("PERM_DENIED", "路径超出授权工作区范围")
	}
	return realTarget, nil
}
