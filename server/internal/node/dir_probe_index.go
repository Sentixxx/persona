package node

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// A discovered Claude or Antigravity directory can sit on an offline mount or
// trigger a macOS folder-permission prompt whose open(2)/stat(2) never returns.
// Keep at most one probe per directory and bound blocked workers globally.
var dirProbeSlots = make(chan struct{}, 16)

const (
	dirProbeWait     = 100 * time.Millisecond
	dirProbeListWait = 300 * time.Millisecond
)

var errDirUnavailable = errors.New("directory unavailable")

type dirProbeRun struct {
	done    chan struct{}
	started time.Time
	real    string
	ok      bool
}

type dirProbeIndex struct {
	mu        sync.Mutex
	runs      map[string]*dirProbeRun
	probeWait time.Duration // 0 uses dirProbeWait
	listWait  time.Duration // 0 uses dirProbeListWait
}

func (i *dirProbeIndex) listBudget() time.Duration {
	if i == nil {
		return dirProbeListWait
	}
	i.mu.Lock()
	d := i.listWait
	i.mu.Unlock()
	if d > 0 {
		return d
	}
	return dirProbeListWait
}

var dirProbeEval = probeDirectory

func probeDirectory(dir string) (string, bool) {
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return "", false
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", false
	}
	return real, true
}

// readable verifies that dir is an accessible directory and resolves its physical path
// within deadline. Once a probe overruns its wait budget, later calls skip dir immediately
// without spawning additional blocked workers until the in-flight probe completes.
func (i *dirProbeIndex) readable(dir string, deadline time.Time) (string, bool) {
	if dir == "" {
		return "", false
	}
	// Resolve symlinks before parent components, as Claude discovery requires.
	key := dir
	if i == nil {
		return dirProbeEval(key)
	}
	i.mu.Lock()
	if i.runs == nil {
		i.runs = make(map[string]*dirProbeRun)
	}
	probeWait := i.probeWait
	if probeWait <= 0 {
		probeWait = dirProbeWait
	}
	run := i.runs[key]
	if run != nil && time.Since(run.started) >= probeWait {
		i.mu.Unlock()
		return "", false
	}
	if run == nil {
		select {
		case dirProbeSlots <- struct{}{}:
		default:
			i.mu.Unlock()
			return "", false
		}
		eval := dirProbeEval
		run = &dirProbeRun{done: make(chan struct{}), started: time.Now()}
		i.runs[key] = run
		go func() {
			var real string
			var ok bool
			defer func() {
				<-dirProbeSlots
				i.mu.Lock()
				run.real = real
				run.ok = ok
				if i.runs[key] == run {
					delete(i.runs, key)
				}
				close(run.done)
				i.mu.Unlock()
			}()
			real, ok = eval(key)
		}()
	}
	i.mu.Unlock()

	if !waitCodexScanWithin(run.done, run.started, deadline, probeWait) {
		return "", false
	}
	return run.real, run.ok
}

func (n *Node) dirReadable(dir string, deadline time.Time) (string, bool) {
	if n == nil {
		return dirProbeEval(dir)
	}
	return n.dirProbes.readable(dir, deadline)
}

func (n *Node) resolveReadableDir(dir string, deadline time.Time) (string, error) {
	real, ok := n.dirReadable(dir, deadline)
	if !ok {
		return "", errDirUnavailable
	}
	return real, nil
}
