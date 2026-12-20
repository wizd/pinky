package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	macosHelperName    = "agent-desktop-macos-helper"
	linuxHelperName    = "agent-desktop-linux-clipboard-owner"
	macosHelperPathEnv = "AGENT_DESKTOP_MACOS_HELPER_PATH"
	maxOutputBytes     = 8 * 1024 * 1024
)

// Runner executes agent-desktop with the given argv and returns its JSON envelope.
type Runner func(ctx context.Context, argv []string, timeout time.Duration) map[string]any

// FindBinary locates the platform agent-desktop binary without requiring Node.js.
// Search order:
//  1. AGENT_DESKTOP_BIN environment variable
//  2. Bundled next to the Pinky executable or in macOS Contents/Helpers
//  3. PATH lookup ("agent-desktop")
func FindBinary() string {
	if env := strings.TrimSpace(os.Getenv("AGENT_DESKTOP_BIN")); env != "" {
		return env
	}
	plat := runtime.GOOS
	if plat == "windows" {
		plat = "win32"
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	arch := runtime.GOARCH
	altArch := ""
	if arch == "amd64" {
		altArch = "x64"
	}
	platNames := []string{fmt.Sprintf("agent-desktop-%s-%s%s", plat, arch, ext)}
	if altArch != "" {
		platNames = append(platNames, fmt.Sprintf("agent-desktop-%s-%s%s", plat, altArch, ext))
	}
	plainName := "agent-desktop" + ext

	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		var candidates []string
		if runtime.GOOS == "darwin" {
			helpers := filepath.Join(exeDir, "..", "Helpers")
			for _, n := range platNames {
				candidates = append(candidates, filepath.Join(helpers, n))
			}
			candidates = append(candidates, filepath.Join(helpers, plainName))
		}
		for _, n := range platNames {
			candidates = append(candidates, filepath.Join(exeDir, n), filepath.Join(exeDir, "helpers", n))
		}
		candidates = append(candidates,
			filepath.Join(exeDir, plainName),
			filepath.Join(exeDir, "helpers", plainName),
		)
		for _, p := range candidates {
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
	}
	if p, err := exec.LookPath(plainName); err == nil {
		return p
	}
	return plainName
}

// PrepareBinaryEnv ensures Unix execute bits and macOS helper path env.
func PrepareBinaryEnv(bin string) []string {
	env := os.Environ()
	if runtime.GOOS == "windows" || bin == "" || !filepath.IsAbs(bin) {
		return env
	}
	if _, err := os.Stat(bin); err != nil {
		return env
	}
	ensureExec(bin)
	binDir := filepath.Dir(bin)
	switch runtime.GOOS {
	case "linux":
		plain := filepath.Join(binDir, linuxHelperName)
		bundled := filepath.Join(binDir, fmt.Sprintf("%s-linux-%s", linuxHelperName, runtime.GOARCH))
		if _, err := os.Stat(plain); err == nil {
			ensureExec(plain)
		} else if _, err := os.Stat(bundled); err == nil {
			ensureExec(bundled)
		}
	case "darwin":
		if existing := os.Getenv(macosHelperPathEnv); existing != "" {
			if _, err := os.Stat(existing); err == nil {
				ensureExec(existing)
			}
			return env
		}
		bundled := filepath.Join(binDir, fmt.Sprintf("%s-darwin-%s", macosHelperName, runtime.GOARCH))
		plain := filepath.Join(binDir, macosHelperName)
		helper := ""
		if _, err := os.Stat(bundled); err == nil {
			helper = bundled
		} else if _, err := os.Stat(plain); err == nil {
			helper = plain
		}
		if helper != "" {
			ensureExec(helper)
			env = append(env, macosHelperPathEnv+"="+helper)
		}
	}
	return env
}

// RunBinary invokes agent-desktop directly (never via a shell) and parses its JSON envelope.
func RunBinary(ctx context.Context, bin string, argv []string, timeout time.Duration) map[string]any {
	if bin == "" {
		bin = FindBinary()
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(cctx, bin, argv...)
	cmd.Env = PrepareBinaryEnv(bin)
	hideWindow(cmd)

	var stdout, stderr cappedBuffer
	stdout.max = maxOutputBytes
	stderr.max = 4096
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if errors.Is(cctx.Err(), context.DeadlineExceeded) {
		return failEnv("TIMEOUT",
			fmt.Sprintf("agent-desktop %ds 没有回音，结果不明。先 snapshot 看现状，别直接重做。", int(timeout.Seconds())),
			"unknown")
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return failEnv("DESKTOP_UNAVAILABLE",
			fmt.Sprintf("这台电脑上没有找到 agent-desktop（%s）。请确认 Pinky 完整安装包或已配置 AGENT_DESKTOP_BIN。", bin),
			"not_delivered")
	}

	line := lastNonEmptyLine(stdout.String())
	if line != "" {
		var env map[string]any
		if json.Unmarshal([]byte(line), &env) == nil && env != nil {
			return env
		}
	}

	exitCode := -1
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		exitCode = exitErr.ExitCode()
	}
	if runtime.GOOS == "windows" && uint32(exitCode) == 0xC0000135 {
		return failEnv("DESKTOP_UNAVAILABLE",
			fmt.Sprintf("agent-desktop 启动失败（缺少系统运行库，退出码 0xC0000135）：请安装 Microsoft Visual C++ Redistributable 后重试（%s）", bin),
			"not_delivered")
	}
	raw := strings.TrimSpace(line)
	if raw == "" {
		raw = strings.TrimSpace(stderr.String())
	}
	if len(raw) > 300 {
		raw = raw[:300]
	}
	detail := "（无输出）"
	if raw != "" {
		detail = "：" + raw
	}
	return failEnv("INTERNAL", fmt.Sprintf("agent-desktop 的输出不是 JSON%s [退出码 %d，%s]", detail, exitCode, bin), "unknown")
}

func failEnv(code, message, delivery string) map[string]any {
	retry := "unknown"
	if delivery == "not_delivered" {
		retry = "safe"
	}
	return map[string]any{
		"ok": false,
		"error": map[string]any{
			"code":    code,
			"message": message,
			"disposition": map[string]any{
				"delivery": delivery,
				"retry":    retry,
			},
		},
	}
}

func lastNonEmptyLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if t != "" {
			return t
		}
	}
	return ""
}

type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	rem := b.max - b.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			b.buf.Write(p[:rem])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string { return b.buf.String() }
