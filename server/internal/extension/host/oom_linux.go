//go:build linux

package host

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// procRoot is the Linux procfs mount point; tests override it to simulate restricted environments.
var procRoot = "/proc"

const maxOOMScoreAdj = 1000

// applyProcessOOMScoreAdj raises /proc/<pid>/oom_score_adj (and any already-forked descendants)
// to at least score on Linux. Non-root processes with cap_drop: ALL can raise oom_score_adj to
// positive values; unsupported/read-only procfs returns an error so callers log and degrade safely.
func applyProcessOOMScoreAdj(pid, score int) error {
	if pid <= 0 || score <= 0 {
		return nil
	}
	if score > maxOOMScoreAdj {
		score = maxOOMScoreAdj
	}
	seen := map[int]bool{}
	queue := []int{pid}
	var firstErr error
	for len(queue) > 0 && len(seen) < 64 {
		cur := queue[0]
		queue = queue[1:]
		if seen[cur] {
			continue
		}
		seen[cur] = true
		if err := raisePIDOOMScoreAdj(cur, score); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
		for _, child := range childPIDs(cur) {
			if !seen[child] {
				queue = append(queue, child)
			}
		}
	}
	return firstErr
}

func raisePIDOOMScoreAdj(pid, score int) error {
	path := filepath.Join(procRoot, strconv.Itoa(pid), "oom_score_adj")
	if raw, err := os.ReadFile(path); err == nil {
		if cur, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil && cur >= score {
			return nil
		}
	}
	return os.WriteFile(path, []byte(fmt.Sprintf("%d\n", score)), 0)
}

func childPIDs(pid int) []int {
	pattern := filepath.Join(procRoot, strconv.Itoa(pid), "task", "*", "children")
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil
	}
	var out []int
	for _, m := range matches {
		b, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		for _, field := range strings.Fields(string(b)) {
			if cpid, err := strconv.Atoi(field); err == nil && cpid > 0 {
				out = append(out, cpid)
			}
		}
	}
	return out
}
