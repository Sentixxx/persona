package kb

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const extraDirTestBudget = 100 * time.Millisecond

func extraDirSearchFixture(t *testing.T) (e *Engine, first, second string) {
	t.Helper()
	e, _ = tierTestEngine(t)
	first, second = t.TempDir(), t.TempDir()
	tierWrite(t, first, "first.md", "quartz in the first folder\n")
	tierWrite(t, second, "second.md", "quartz in the second folder\n")
	e.ExtraDirs = []string{first, second}
	return e, first, second
}

func stubExtraDirProbe(t *testing.T, probe func(string) error) {
	t.Helper()
	previousProbe, previousBudget := probeExtraDir, extraDirProbeBudget
	probeExtraDir, extraDirProbeBudget = probe, extraDirTestBudget
	t.Cleanup(func() {
		probeExtraDir, extraDirProbeBudget = previousProbe, previousBudget
	})
}

func extraDirSearchResult[T any](t *testing.T, search func() T) T {
	t.Helper()
	result := make(chan T, 1)
	go func() { result <- search() }()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case got := <-result:
		return got
	case <-timer.C:
		t.Fatal("search did not return")
		var zero T
		return zero
	}
}

func TestSearchSkipsAndRetriesUnansweredExtraDir(t *testing.T) {
	e, first, second := extraDirSearchFixture(t)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var calls atomic.Int32
	stubExtraDirProbe(t, func(dir string) error {
		if dir == first {
			calls.Add(1)
			<-release
		}
		return nil
	})
	t.Cleanup(unblock)
	var logs []string
	e.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	search := func(query string) []Hit {
		t.Helper()
		return extraDirSearchResult(t, func() []Hit { return e.SearchRanked(query, false, 10) })
	}
	secondHit := Hit{Path: filepath.Join(second, "second.md"), Line: "quartz in the second folder"}
	checkPartial := func(out []Hit) {
		t.Helper()
		if !slices.Equal(out, []Hit{secondHit}) {
			t.Fatalf("expected only the second folder's hit, got %+v", out)
		}
	}

	started := time.Now()
	checkPartial(search("quartz"))
	if elapsed := time.Since(started); elapsed >= 600*time.Millisecond {
		t.Fatalf("search with a blocked probe took %s", elapsed)
	}
	started = time.Now()
	checkPartial(search("quartz"))
	if got := calls.Load(); got != 1 {
		t.Fatalf("blocked folder probed %d times, want 1", got)
	}
	if elapsed := time.Since(started); elapsed >= extraDirTestBudget {
		t.Fatalf("search with an expired probe took %s, want less than %s", elapsed, extraDirTestBudget)
	}
	checkPartial(e.Search("quartz", false, 10))
	if out := search("absent missing"); len(out) != 0 {
		t.Fatalf("search without hits returned %+v", out)
	}
	wantLog := "kb: extra folder did not answer within 100ms: skipped by searches until it does"
	if !slices.Equal(logs, []string{wantLog}) {
		t.Fatalf("logged %q, want one timeout log", logs)
	}

	e.extraDirProbeMu.Lock()
	p := e.extraDirProbes[first]
	e.extraDirProbeMu.Unlock()
	if p == nil {
		t.Fatal("blocked probe was removed before it returned")
	}
	unblock()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-p.done:
	case <-timer.C:
		t.Fatal("released probe did not finish")
	}
	out := search("quartz")
	firstHit := Hit{Path: filepath.Join(first, "first.md"), Line: "quartz in the first folder"}
	if !slices.Equal(out, []Hit{firstHit, secondHit}) || calls.Load() != 2 {
		t.Fatalf("expected both hits after a new probe, got %+v after %d probes of the first folder", out, calls.Load())
	}
}

func TestFilteredSearchSkipsUnansweredExtraDir(t *testing.T) {
	for _, tc := range []struct {
		name   string
		search func(*Engine, string, bool, int, func(string) bool, ...func(string) bool) []Hit
	}{
		{"SearchFiltered", (*Engine).SearchFiltered},
		{"SearchRankedFiltered", (*Engine).SearchRankedFiltered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, first, second := extraDirSearchFixture(t)
			release := make(chan struct{})
			stubExtraDirProbe(t, func(dir string) error {
				if dir == first {
					<-release
				}
				return nil
			})
			t.Cleanup(func() { close(release) })
			tierWrite(t, e.Store.Dir, "docs/core.md", "quartz in the knowledge base\n")
			got := extraDirSearchResult(t, func() []Hit { return tc.search(e, "quartz", false, 10, nil) })
			want := []Hit{
				{Path: "docs/core.md", Line: "quartz in the knowledge base"},
				{Path: filepath.Join(second, "second.md"), Line: "quartz in the second folder"},
			}
			if !slices.Equal(got, want) {
				t.Fatalf("search returned %+v, want %+v", got, want)
			}
		})
	}
}

func TestSearchSilentlySkipsExtraDirProbeError(t *testing.T) {
	e, first, second := extraDirSearchFixture(t)
	stubExtraDirProbe(t, func(dir string) error {
		if dir == first {
			return os.ErrPermission
		}
		return nil
	})
	got := extraDirSearchResult(t, func() []Hit { return e.Search("quartz", false, 10) })
	want := []Hit{{Path: filepath.Join(second, "second.md"), Line: "quartz in the second folder"}}
	if !slices.Equal(got, want) {
		t.Fatalf("search returned %+v, want %+v", got, want)
	}
}
