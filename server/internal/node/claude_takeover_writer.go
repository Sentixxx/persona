package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

const canStopClaudeWriter = runtime.GOOS == "linux" || runtime.GOOS == "darwin"

type claudeTakeoverWriter struct {
	pid                  int
	start, entrypoint    string
	interactive, matches bool
}

// Read the selected profile's registry afresh. The usual discovery scan ignores PIDs the node cannot signal;
// takeover needs to distinguish those from a stopped session. Neither a missing start mark nor an unreadable
// registry proves it is safe to start a second writer.
func claudeWriterIn(id, profile string) (claudeTakeoverWriter, error) {
	var writer claudeTakeoverWriter
	dir := filepath.Join(profile, "sessions")
	files, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return writer, err
	}
	for _, file := range files {
		name, ok := strings.CutSuffix(file.Name(), ".json")
		if !ok || !file.Type().IsRegular() {
			continue
		}
		pid, err := strconv.Atoi(name)
		if err != nil || pid <= 1 || !osproc.Alive(pid) {
			continue
		}
		c, err := readClaudeTakeoverProcess(filepath.Join(dir, file.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return writer, err
		}
		if c.SessionID != id {
			continue
		}
		start := procStartMark(pid)
		if fileStart := claudeFileStart(c.ProcStart); fileStart != "" && start != "" && fileStart != start {
			continue
		}
		if start == "" && (runtime.GOOS == "linux" && procGone(pid, "") || !osproc.Alive(pid)) {
			continue
		}
		if writer.pid != 0 {
			return writer, claudeTakeoverRefusal("fork_only")
		}
		writer = claudeTakeoverWriter{pid: pid, start: start, entrypoint: c.Entrypoint,
			interactive: !c.Spare && c.ParkedJobID == "" && (c.Kind == "" || c.Kind == "interactive"),
			matches:     claudeWriterStartedAs(c, start)}
	}
	return writer, nil
}

func readClaudeTakeoverProcess(path string) (claudeProc, error) {
	var c claudeProc
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	err = json.NewDecoder(io.LimitReader(f, claudeFileMaxBytes)).Decode(&c)
	return c, err
}

func claudeWriterStartedAs(c claudeProc, start string) bool {
	if mark := claudeFileStart(c.ProcStart); mark != "" {
		return mark == start
	}
	// macOS's registry has a wall-clock startedAt but no native procStart. Reject stale entries left by an earlier
	// process. Check the kernel's exact mark again before signaling.
	darwin, ok := strings.CutPrefix(start, "darwin:")
	if !ok || c.StartedAt <= 0 {
		return false
	}
	sec, usec, _ := strings.Cut(darwin, ".")
	s, err := strconv.ParseInt(sec, 10, 64)
	us, usErr := strconv.ParseInt(usec, 10, 64)
	return err == nil && usErr == nil && time.Unix(s, us*1000).UnixMilli() <= c.StartedAt
}

func (w claudeTakeoverWriter) canStop() bool {
	if !canStopClaudeWriter || !w.interactive || !w.matches || w.entrypoint != "cli" || w.pid == os.Getpid() || !osproc.AliveMine(w.pid) {
		return false
	}
	argv, err := processArgv(w.pid)
	return err == nil && isClaudeCmd(argv) && sameProcess(w.pid, w.start)
}

func (w claudeTakeoverWriter) gone() bool {
	if procGone(w.pid, w.start) && (runtime.GOOS == "linux" || !osproc.Alive(w.pid)) {
		return true
	}
	mark := procStartMark(w.pid)
	return w.start != "" && mark != "" && w.start != mark
}

func (w claudeTakeoverWriter) fillResume(r *resumed) {
	if w.pid == 0 {
		return
	}
	argv, err := processArgv(w.pid)
	if err != nil || !sameProcess(w.pid, w.start) {
		return
	}
	for i, arg := range argv {
		key, value, inline := strings.Cut(arg, "=")
		if !inline && i+1 < len(argv) && !strings.HasPrefix(argv[i+1], "--") {
			value = argv[i+1]
		}
		switch key {
		case "--model":
			r.execution.Model = firstNonEmpty(r.execution.Model, value)
		case "--permission-mode":
			r.mode = firstNonEmpty(r.mode, value)
		case "--dangerously-skip-permissions":
			r.mode = firstNonEmpty(r.mode, "bypassPermissions")
		}
	}
}

func (w claudeTakeoverWriter) stop(ctx context.Context, id, profile string) error {
	// Go uses a pidfd where supported. Take the handle before rechecking the registry and process identity, so a
	// reused PID cannot redirect the signal. On macOS the exact identity is checked up to the signal syscall.
	p, err := os.FindProcess(w.pid)
	if err != nil {
		if w.gone() {
			return nil
		}
		return claudeTakeoverRefusal("fork_only")
	}
	defer p.Release()
	current, err := claudeWriterIn(id, profile)
	if err != nil {
		return claudeTakeoverRefusal("fork_only")
	}
	if current.pid == 0 && w.gone() {
		return nil
	}
	if current != w || !w.canStop() {
		return claudeTakeoverRefusal("changed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Signal this process only. The shell, other sessions and the desktop app keep running.
	if err := p.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return claudeTakeoverRefusal("fork_only")
	}
	wait, cancel := context.WithTimeout(ctx, takeoverExitWait)
	defer cancel()
	for !w.gone() {
		if !sleepCtx(wait, 100*time.Millisecond) {
			return claudeTakeoverRefusal("fork_only")
		}
	}
	return nil
}
