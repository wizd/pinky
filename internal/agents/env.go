package agents

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Env is the computer as Setup sees it: where the person's home is, which
// folders hold commands, and how commands run. Tests give one of their
// own, with a home folder of their own, so that no test reads or changes
// the person's agents.
type Env struct {
	GOOS string
	Home string
	// Getenv reads the environment (APPDATA, XDG_CONFIG_HOME, CODEX_HOME…).
	Getenv func(string) string
	// Path lists the folders to look for agents' commands in, in order;
	// nil asks the person's login shell, once, and adds the usual places.
	Path func() []string
	// Run runs a command with the PATH of Path and returns what it
	// printed, stdout and stderr together.
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
	// Apps are the folders that hold applications (on macOS
	// /Applications and ~/Applications).
	Apps []string
	Now  func() time.Time
	// OpensWith says which app Windows opens files of an extension (such as
	// .mcpb) with, as the shell would open one; the zero Opener, or a nil
	// OpensWith, is no app. Only Windows asks.
	OpensWith func(ext string) Opener
}

// Opener is the app that Windows opens a type of file with, by the names
// its associations give it; any of them may be empty.
type Opener struct {
	// Name is the app's friendly name, such as Notepad.
	Name string
	// Program is the program it runs, such as
	// C:\Windows\System32\notepad.exe.
	Program string
	// AppID is its AppUserModelID, which names a packaged app such as one
	// from the Microsoft Store (Microsoft.WindowsNotepad_8wekyb3d8bbwe!App):
	// such an app may have no Program.
	AppID string
}

// PathEnv, when set, is the whole search path for agents' commands, and
// only ~/Applications holds applications: for tests of the app, which give
// it a home folder of their own and fake agents.
const PathEnv = "PINKY_AGENTS_PATH"

// SystemEnv is this computer, for the app.
func SystemEnv() *Env {
	home, _ := os.UserHomeDir()
	e := &Env{GOOS: runtime.GOOS, Home: home, Getenv: os.Getenv, Now: time.Now, OpensWith: opensWith}
	if runtime.GOOS == "darwin" {
		e.Apps = []string{"/Applications", filepath.Join(home, "Applications")}
	}
	var once sync.Once
	var path []string
	e.Path = func() []string {
		once.Do(func() { path = searchPath(e) })
		return path
	}
	e.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = withPath(os.Environ(), e.Path(), e.GOOS)
		cmd.Stdin = nil
		cmd.WaitDelay = 2 * time.Second // a child that keeps the output open
		hideWindow(cmd)
		return cmd.CombinedOutput()
	}
	if only := os.Getenv(PathEnv); only != "" {
		dirs := filepath.SplitList(only)
		e.Path = func() []string { return dirs }
		e.Apps = []string{filepath.Join(home, "Applications")}
		// Nor does it run anything else, such as open, which would open the
		// real Claude Desktop.
		run := e.Run
		e.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			for _, d := range dirs {
				if rel, err := filepath.Rel(d, name); err == nil && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
					return run(ctx, name, args...)
				}
			}
			return nil, fmt.Errorf("%s runs only the commands in %s, not %s", PathEnv, only, name)
		}
	}
	return e
}

// withPath replaces PATH in env.
func withPath(env, path []string, goos string) []string {
	sep := string(os.PathListSeparator)
	if goos == "windows" {
		sep = ";"
	}
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); ok && strings.EqualFold(k, "PATH") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "PATH="+strings.Join(path, sep))
}

// searchPath is where agents' commands are: the PATH of the person's login
// shell, which an app opened from the Dock or Finder lacks (it has only the
// system's folders), then this process's PATH, then the folders that
// installers of agents use.
func searchPath(e *Env) []string {
	var dirs []string
	if e.GOOS != "windows" {
		dirs = append(dirs, loginShellPath(e)...)
	}
	dirs = append(dirs, filepath.SplitList(e.Getenv("PATH"))...)
	dirs = append(dirs, usualDirs(e)...)
	return unique(dirs)
}

// usualDirs are the folders where agents' installers put their commands.
func usualDirs(e *Env) []string {
	h := e.Home
	if e.GOOS == "windows" {
		var dirs []string
		if a := e.Getenv("APPDATA"); a != "" {
			dirs = append(dirs, filepath.Join(a, "npm"))
		}
		if l := e.Getenv("LOCALAPPDATA"); l != "" {
			dirs = append(dirs, filepath.Join(l, "Microsoft", "WinGet", "Links"), filepath.Join(l, "Programs", "Microsoft VS Code", "bin"))
		}
		return append(dirs, filepath.Join(h, ".local", "bin"), filepath.Join(h, ".bun", "bin"), filepath.Join(h, "scoop", "shims"))
	}
	dirs := []string{
		filepath.Join(h, ".local", "bin"), filepath.Join(h, ".claude", "local"),
		"/opt/homebrew/bin", "/usr/local/bin", filepath.Join(h, ".npm-global", "bin"),
		filepath.Join(h, ".bun", "bin"), filepath.Join(h, ".volta", "bin"), filepath.Join(h, ".yarn", "bin"),
		filepath.Join(h, "Library", "pnpm"), filepath.Join(h, ".local", "share", "pnpm"),
		filepath.Join(h, ".cargo", "bin"), "/snap/bin",
	}
	// Node's version managers keep a folder per version (v20.18.0): the
	// newest first, by version number, not by name (v18 comes before v8).
	// nvm's installer puts nvm in ~/.nvm, or in XDG_CONFIG_HOME when that
	// is set.
	for _, nvm := range []string{filepath.Join(h, ".nvm"), filepath.Join(xdgConfig(e), "nvm")} {
		dirs = append(dirs, nodeBinDirs(filepath.Join(nvm, "versions", "node"), "bin")...)
	}
	// fnm uses the first of these that is there: its data folder
	// (~/.local/share/fnm, or in XDG_DATA_HOME), then those of its older
	// versions, ~/.fnm and, on macOS, Application Support.
	fnm := []string{filepath.Join(xdgData(e), "fnm"), filepath.Join(h, ".fnm")}
	if e.GOOS == "darwin" {
		fnm = append(fnm, filepath.Join(h, "Library", "Application Support", "fnm"))
	}
	for _, root := range fnm {
		dirs = append(dirs, nodeBinDirs(filepath.Join(root, "node-versions"), "installation", "bin")...)
	}
	return dirs
}

// nodeBinDirs lists root/<version>/<sub...> for each folder of root that has
// it, the newest version first. root is where a Node version manager keeps
// one folder per version, such as v20.18.0. The folders are ordered by
// version number: by name, v18 comes before v8 and v20.18.0 before v20.9.0.
// A folder that is no version comes after every version.
func nodeBinDirs(root string, sub ...string) []string {
	m, _ := filepath.Glob(filepath.Join(append([]string{root, "*"}, sub...)...))
	version := func(dir string) string {
		rel, _ := filepath.Rel(root, dir)
		name, _, _ := strings.Cut(rel, string(filepath.Separator))
		return name
	}
	slices.SortStableFunc(m, func(a, b string) int {
		return compareNodeVersions(version(b), version(a))
	})
	return m
}

// parseNodeVersion reads a folder name such as v20.18.0, v22.0.0-rc.1 or v20:
// its major, minor and patch numbers (0 when left out) and what follows the
// first "-". ok is false for a name that is no version.
func parseNodeVersion(name string) (nums [3]int, pre string, ok bool) {
	core, rest, _ := strings.Cut(strings.TrimPrefix(name, "v"), "-")
	parts := strings.Split(core, ".")
	if len(parts) > len(nums) {
		return nums, "", false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nums, "", false
		}
		nums[i] = n
	}
	return nums, rest, true
}

// compareNodeVersions is positive when the folder a is a newer Node version
// than b, negative when older, and 0 when they are the same. A release is
// newer than its prereleases, and a name that is no version is older than
// any version.
func compareNodeVersions(a, b string) int {
	an, apre, aok := parseNodeVersion(a)
	bn, bpre, bok := parseNodeVersion(b)
	if aok != bok {
		if aok {
			return 1
		}
		return -1
	}
	if !aok {
		return 0
	}
	if c := slices.Compare(an[:], bn[:]); c != 0 {
		return c
	}
	switch {
	case apre == bpre:
		return 0
	case apre == "":
		return 1
	case bpre == "":
		return -1
	}
	return comparePrerelease(apre, bpre)
}

// comparePrerelease compares two prereleases the way semver does: part by
// part, numbers by value (rc.10 is newer than rc.9) and below words, and a
// prerelease that runs out first is older (rc below rc.1).
func comparePrerelease(a, b string) int {
	ap, bp := strings.Split(a, "."), strings.Split(b, ".")
	for i := range min(len(ap), len(bp)) {
		an, aerr := strconv.ParseUint(ap[i], 10, 64)
		bn, berr := strconv.ParseUint(bp[i], 10, 64)
		var c int
		switch {
		case aerr == nil && berr == nil:
			c = cmp.Compare(an, bn)
		case aerr == nil:
			c = -1
		case berr == nil:
			c = 1
		default:
			c = strings.Compare(ap[i], bp[i])
		}
		if c != 0 {
			return c
		}
	}
	return cmp.Compare(len(ap), len(bp))
}

func unique(dirs []string) []string {
	seen := map[string]bool{}
	out := dirs[:0:0]
	for _, d := range dirs {
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

// loginShellPath asks the person's shell for its PATH, as a terminal would
// have it: a login, interactive shell, with nothing to read and 5 s to
// answer. Shells that may print greetings get a marker to find the answer
// by.
func loginShellPath(e *Env) []string {
	shell := e.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
		if e.GOOS == "linux" {
			shell = "/bin/bash"
		}
	}
	switch filepath.Base(shell) {
	case "zsh", "bash", "fish", "sh", "ksh", "dash":
	default:
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	const mark = "__PINKY_PATH__"
	cmd := exec.CommandContext(ctx, shell, "-l", "-i", "-c", `printf '\n`+mark+`%s`+mark+`\n' "$PATH"`)
	cmd.Stdin = nil
	cmd.Env = append(os.Environ(), "TERM=dumb")
	cmd.WaitDelay = time.Second // what the shell's files start may keep its output open
	out, _ := cmd.Output()
	_, after, ok := bytes.Cut(out, []byte(mark))
	if !ok {
		return nil
	}
	path, _, ok := bytes.Cut(after, []byte(mark))
	if !ok {
		return nil
	}
	if filepath.Base(shell) == "fish" {
		// fish prints its PATH list with spaces.
		return strings.Fields(string(path))
	}
	return filepath.SplitList(string(path))
}

// lookPath finds a command in Path, with Windows' extensions there.
func (e *Env) lookPath(name string) string {
	exts := []string{""}
	if e.GOOS == "windows" {
		exts = []string{".exe", ".cmd", ".bat"}
	}
	if e.Path == nil {
		return ""
	}
	for _, dir := range e.Path() {
		// Windows' app execution aliases stand in for Store apps: a claude
		// there may open Claude Desktop.
		if e.GOOS == "windows" && strings.EqualFold(filepath.Base(filepath.Clean(dir)), "WindowsApps") {
			continue
		}
		for _, ext := range exts {
			p := filepath.Join(dir, name+ext)
			if fi, err := os.Stat(p); err == nil && e.runs(fi) {
				return p
			}
		}
	}
	return ""
}

// runs reports whether a file found on the search path may be run: one
// with an execute bit. Windows has no execute bits (Go reports none on
// it), so there, and for an Env of Windows, any file may.
func (e *Env) runs(fi os.FileInfo) bool {
	return !fi.IsDir() && (e.GOOS == "windows" || runtime.GOOS == "windows" || fi.Mode()&0o111 != 0)
}

// getenv reads the environment, never failing.
func (e *Env) getenv(k string) string {
	if e.Getenv == nil {
		return ""
	}
	return e.Getenv(k)
}

// exists reports whether path is there.
func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
