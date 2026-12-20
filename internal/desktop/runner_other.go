//go:build !windows

package desktop

import (
	"os"
	"os/exec"
)

func hideWindow(_ *exec.Cmd) {}

func ensureExec(path string) {
	if st, err := os.Stat(path); err == nil && st.Mode()&0o111 == 0 {
		_ = os.Chmod(path, st.Mode()|0o755)
	}
}
