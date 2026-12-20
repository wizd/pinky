package localops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	shellOutMax     = 4 * 1024 * 1024 // stdout and stderr cap each
	shellTimeoutDef = 60 * time.Second
	shellTimeoutMax = 7 * time.Minute
)

// Service executes tiered local shell and file operations and tracks active
// subprocesses per cloud job so job_end kills any runaway process trees.
type Service struct {
	getConfig func() Config

	mu     sync.Mutex
	active map[string]map[*exec.Cmd]context.CancelFunc
}

// NewService creates a localops Service backed by a dynamic config getter.
func NewService(getConfig func() Config) *Service {
	if getConfig == nil {
		getConfig = func() Config { return Config{ShellMode: ModeOff, FileMode: ModeOff} }
	}
	return &Service{
		getConfig: getConfig,
		active:    map[string]map[*exec.Cmd]context.CancelFunc{},
	}
}

// Config returns the current effective localops configuration.
func (s *Service) Config() Config {
	c := s.getConfig()
	c.ShellMode = NormalizeMode(string(c.ShellMode))
	c.FileMode = NormalizeMode(string(c.FileMode))
	return c
}

// EndJob terminates any active shell subprocess trees started by jobID.
func (s *Service) EndJob(jobID string) {
	s.mu.Lock()
	procs := s.active[jobID]
	delete(s.active, jobID)
	s.mu.Unlock()
	for cmd, cancel := range procs {
		cancel()
		killProcessTree(cmd)
	}
}

func (s *Service) track(jobID string, cmd *exec.Cmd, cancel context.CancelFunc) {
	if jobID == "" {
		return
	}
	s.mu.Lock()
	if s.active[jobID] == nil {
		s.active[jobID] = map[*exec.Cmd]context.CancelFunc{}
	}
	s.active[jobID][cmd] = cancel
	s.mu.Unlock()
}

func (s *Service) untrack(jobID string, cmd *exec.Cmd) {
	if jobID == "" {
		return
	}
	s.mu.Lock()
	if m := s.active[jobID]; m != nil {
		delete(m, cmd)
		if len(m) == 0 {
			delete(s.active, jobID)
		}
	}
	s.mu.Unlock()
}

func shellArgv(command, which string) (string, []string, error) {
	win := runtime.GOOS == "windows"
	sh := strings.ToLower(strings.TrimSpace(which))
	if sh == "" {
		if win {
			sh = "powershell"
		} else {
			sh = "sh"
		}
	}
	switch sh {
	case "powershell", "pwsh":
		exe := "pwsh"
		if sh == "powershell" && win {
			exe = "powershell.exe"
		}
		pre := `[Console]::OutputEncoding=[Text.Encoding]::UTF8;$OutputEncoding=[Text.Encoding]::UTF8;$ProgressPreference="SilentlyContinue";`
		return exe, []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", pre + command}, nil
	case "cmd":
		return "cmd.exe", []string{"/d", "/s", "/c", "chcp 65001 >nul & " + command}, nil
	case "bash":
		return "bash", []string{"-lc", command}, nil
	case "sh":
		return "/bin/sh", []string{"-c", command}, nil
	default:
		return "", nil, newErr("BAD_PARAMS", "shell 只认 powershell / pwsh / cmd / bash / sh")
	}
}

// RunShell executes one shell command respecting the configured ShellMode.
func (s *Service) RunShell(ctx context.Context, jobID string, params map[string]any) (map[string]any, error) {
	cfg := s.Config()
	if cfg.ShellMode == ModeOff {
		return nil, newErr("FULL_OFF", "这台电脑没有打开本地命令行能力。请在 Pinky 设置中开启（工作区模式或完全模式），或运行 pinky vcorp localops workspace|full。")
	}
	command := strParam(params["command"])
	if strings.TrimSpace(command) == "" {
		return nil, newErr("BAD_PARAMS", "shell 要给 command")
	}
	exe, args, err := shellArgv(command, strParam(params["shell"]))
	if err != nil {
		return nil, err
	}
	cwdRaw := strParam(params["cwd"])
	if cwdRaw == "" {
		cwdRaw = strParam(params["workspace"])
	}
	cwd, _, err := ResolvePath(cwdRaw, cfg.ShellMode, cfg.Workspaces, true, false)
	if err != nil {
		return nil, err
	}
	if st, serr := os.Stat(cwd); serr != nil || !st.IsDir() {
		return nil, newErr("NOT_FOUND", fmt.Sprintf("没有这个目录：%s", cwdRaw))
	}

	timeout := shellTimeoutDef
	if params["timeout"] != nil {
		ms := intParam(params["timeout"], int(shellTimeoutDef.Milliseconds()))
		if ms < 1000 {
			ms = 1000
		}
		if ms > int(shellTimeoutMax.Milliseconds()) {
			ms = int(shellTimeoutMax.Milliseconds())
		}
		timeout = time.Duration(ms) * time.Millisecond
	}

	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.Command(exe, args...)
	cmd.Dir = cwd
	configureProcessGroup(cmd)

	env := os.Environ()
	if extra, ok := params["env"].(map[string]any); ok {
		for k, v := range extra {
			if k != "" && !strings.ContainsAny(k, "=\x00") {
				env = append(env, k+"="+fmt.Sprint(v))
			}
		}
	}
	cmd.Env = env

	var stdout, stderr limitedBuf
	stdout.limit = shellOutMax
	stderr.limit = shellOutMax
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if stdin, ok := params["stdin"]; ok && stdin != nil {
		cmd.Stdin = strings.NewReader(fmt.Sprint(stdin))
	}

	started := time.Now()
	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, newErr("NOT_FOUND", fmt.Sprintf("%s：%v", exe, err))
		}
		return nil, newErr("SPAWN_FAILED", fmt.Sprintf("%s：%v", exe, err))
	}
	s.track(jobID, cmd, cancel)
	defer s.untrack(jobID, cmd)

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	timedOut := false
	var waitErr error
	select {
	case waitErr = <-done:
	case <-cctx.Done():
		timedOut = errors.Is(cctx.Err(), context.DeadlineExceeded)
		killProcessTree(cmd)
		waitErr = <-done
	}

	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	ms := time.Since(started).Milliseconds()
	truncated := stdout.cut || stderr.cut

	head := fmt.Sprintf("exit %d", exitCode)
	if timedOut {
		head += "（超时被杀）"
	}
	if truncated {
		head += "（输出过长，已截断）"
	}
	head += fmt.Sprintf(" · %dms · %s", ms, cwd)

	lines := []string{head}
	if out := stdout.String(); out != "" {
		lines = append(lines, out)
	}
	if errOut := stderr.String(); errOut != "" {
		lines = append(lines, "--- stderr ---\n"+errOut)
	}

	return map[string]any{
		"text":      strings.Join(lines, "\n"),
		"exitCode":  exitCode,
		"timedOut":  timedOut,
		"truncated": truncated,
		"ms":        ms,
		"cwd":       cwd,
	}, nil
}

type limitedBuf struct {
	buf   bytes.Buffer
	limit int
	cut   bool
}

func (b *limitedBuf) Write(p []byte) (int, error) {
	rem := b.limit - b.buf.Len()
	if rem <= 0 {
		b.cut = true
		return len(p), nil
	}
	if len(p) > rem {
		b.buf.Write(p[:rem])
		b.cut = true
		return len(p), nil
	}
	b.buf.Write(p)
	return len(p), nil
}

func (b *limitedBuf) String() string { return b.buf.String() }

func strParam(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func intParam(v any, dflt int) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	default:
		return dflt
	}
}
