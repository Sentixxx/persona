//go:build !windows

package node

import (
	"context"
	"errors"
	"io/fs"
	"os/exec"
	"runtime"
	"strconv"
	"time"
)

// readPaneEnv reads the engine pane variables from the process's environment: /proc/<pid>/environ on Linux,
// kern.procargs2 (falling back to ps -E) on macOS.
func readPaneEnv(pid int) map[string]string {
	if pid <= 0 {
		return nil
	}
	env := procEnvBytes(pid)
	if len(env) == 0 {
		return nil
	}
	return pickedEnv(string(env))
}

// procEnvBytes is pid's environment as it was started: NUL-separated from /proc/<pid>/environ on Linux or
// kern.procargs2 on macOS, falling back to ps -E on non-Linux systems when in-process reads fail; nil when
// it cannot be read.
func procEnvBytes(pid int) []byte {
	if pid <= 0 {
		return nil
	}
	if raw, err := readProcEnviron(pid); err == nil && raw != "" {
		return []byte(raw)
	} else if runtime.GOOS == "linux" || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	env, _ := exec.CommandContext(ctx, "ps", "-E", "-ww", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	return env
}
