package node

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

func TestDiscoverCodexSkipsBlockedHomeAndFindsHealthySocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix control socket fixture")
	}
	n := boundedTestNode(t)
	n.codices.scan = func() []codexProcess { return nil }
	n.codices.checked = func() ([]codexProcess, bool) { return nil, true }

	slowRoot, err := os.MkdirTemp("/tmp", "cxs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(slowRoot) })
	healthyRoot, err := os.MkdirTemp("/tmp", "cxh-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(healthyRoot) })

	slowHome := canonicalCodexHome(filepath.Join(slowRoot, ".codex"), n.home)
	healthyHome := canonicalCodexHome(filepath.Join(healthyRoot, ".codex"), n.home)
	for _, home := range []string{slowHome, healthyHome} {
		ctrl := filepath.Join(home, "app-server-control")
		if err := os.MkdirAll(ctrl, 0o700); err != nil {
			t.Fatal(err)
		}
		listenCodexControlSocket(t, filepath.Join(ctrl, "app-server-control.sock"))
	}
	n.configureCodex(proto.CodexConfig{Homes: []string{slowHome, healthyHome}})
	_ = blockCodexAppGlobFor(t, n, slowHome)

	done := make(chan struct{})
	go func() {
		n.discoverCodex()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("discoverCodex stalled on blocked home")
	}

	servers := n.codexInventory().Servers
	if slices.ContainsFunc(servers, func(s proto.CodexServer) bool { return s.Home == slowHome }) {
		t.Fatalf("discoverCodex probed blocked home socket despite unreadable index: %+v", servers)
	}
	if !slices.ContainsFunc(servers, func(s proto.CodexServer) bool { return s.Home == healthyHome }) {
		t.Fatalf("discoverCodex missed healthy home socket: %+v", servers)
	}
}

func TestUsageSnapshotDoesNotHoldLockDuringCollection(t *testing.T) {
	n := boundedTestNode(t)
	n.codices.index.mu.Lock()
	n.codices.index.scanWait = 5 * time.Second
	n.codices.index.listWait = 5 * time.Second
	n.codices.index.mu.Unlock()

	slowHome := canonicalCodexHome(filepath.Join(t.TempDir(), ".codex"), n.home)
	if err := os.MkdirAll(slowHome, 0o700); err != nil {
		t.Fatal(err)
	}
	n.configureCodex(proto.CodexConfig{Homes: []string{slowHome}})

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	oldGlob := codexAppDBGlob
	prefix := filepath.Clean(slowHome) + string(filepath.Separator)
	codexAppDBGlob = func(pattern string) ([]string, error) {
		if strings.HasPrefix(filepath.Clean(pattern), prefix) {
			enterOnce.Do(func() { close(entered) })
			<-release
		}
		return oldGlob(pattern)
	}
	unblock := func() {
		releaseOnce.Do(func() { close(release) })
		waitCodexIndexIdle(n)
	}
	t.Cleanup(func() {
		unblock()
		codexAppDBGlob = oldGlob
	})

	snapDone := make(chan proto.UsageSnapshot, 1)
	go func() { snapDone <- n.usageSnapshot() }()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("usageSnapshot never entered blocked home probe")
	}

	offDone := make(chan struct{})
	go func() {
		n.setUsageWindows(false)
		close(offDone)
	}()
	select {
	case <-offDone:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("setUsageWindows blocked while usageSnapshot held usageWin.mu during collection")
	}

	unblock()
	select {
	case snap := <-snapDone:
		if len(snap.Accounts) != 0 || snap.Enabled {
			t.Fatalf("usageSnapshot re-populated disabled snapshot: %+v", snap)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("usageSnapshot did not finish after unblock")
	}
}

func TestCodexUsageMeterSkipsBlockedHome(t *testing.T) {
	n := boundedTestNode(t)
	now := time.Now().UTC()
	rolloutDir := filepath.Join(n.codexHome(), "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	if err := os.MkdirAll(rolloutDir, 0o700); err != nil {
		t.Fatal(err)
	}
	healthyRollout := filepath.Join(rolloutDir, "rollout-2026-12-03T00-00-00-e1000000-0000-4000-8000-000000000001.jsonl")
	if err := os.WriteFile(healthyRollout, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	slowHome := canonicalCodexHome(filepath.Join(t.TempDir(), ".codex"), n.home)
	slowDir := filepath.Join(slowHome, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	if err := os.MkdirAll(slowDir, 0o700); err != nil {
		t.Fatal(err)
	}
	slowRollout := filepath.Join(slowDir, "rollout-2026-12-03T00-00-00-e1000000-0000-4000-8000-000000000002.jsonl")
	if err := os.WriteFile(slowRollout, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.configureCodex(proto.CodexConfig{Homes: []string{slowHome}})
	_ = blockCodexAppGlobFor(t, n, slowHome)

	paths := (codexUsage{tokenuse.Codex, (*Node).meteredCodexHomes}).paths(n, now.Add(-time.Hour))
	if !slices.Contains(paths, healthyRollout) {
		t.Fatalf("codexUsage.paths missed healthy rollout %q: %v", healthyRollout, paths)
	}
	if slices.Contains(paths, slowRollout) {
		t.Fatalf("codexUsage.paths walked blocked home rollout %q: %v", slowRollout, paths)
	}
}

func TestGitPlaceCacheRecoversFromPanicWithoutLeakingSlot(t *testing.T) {
	entered := make(chan string, gitPlaceReaders+2)
	c := newGitPlaceCache(func(cwd string) gitPlace {
		entered <- cwd
		if strings.HasPrefix(cwd, "/abort-") {
			runtime.Goexit()
		}
		return gitPlace{branch: "main"}
	})
	for i := range gitPlaceReaders {
		key := fmt.Sprintf("/abort-%d", i)
		c.lookup(key)
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("reader did not start")
		}
		c.mu.Lock()
		pending := c.entries[key].pending
		c.mu.Unlock()
		if pending != nil {
			select {
			case <-pending:
			case <-time.After(200 * time.Millisecond):
				t.Fatalf("aborted lookup %s leaked pending entry and reader slot", key)
			}
		}
	}
	if got := awaitGitPlace(t, c, "/healthy"); got.branch != "main" {
		t.Fatalf("healthy lookup = %+v, want branch main", got)
	}
}

func TestUsageWindowCodexHomesSkipsBlockedHomeBeforeRealPath(t *testing.T) {
	n := boundedTestNode(t)
	if err := os.MkdirAll(n.codexHome(), 0o700); err != nil {
		t.Fatal(err)
	}
	slowHome := canonicalCodexHome(filepath.Join(t.TempDir(), ".codex"), n.home)
	if err := os.MkdirAll(slowHome, 0o700); err != nil {
		t.Fatal(err)
	}
	n.configureCodex(proto.CodexConfig{Homes: []string{slowHome}})
	_ = blockCodexAppGlobFor(t, n, slowHome)

	oldReal := usageRealPath
	usageRealPath = func(p string) string {
		if filepath.Clean(p) == filepath.Clean(slowHome) {
			t.Fatalf("usageRealPath called on blocked Codex home %q", p)
		}
		return oldReal(p)
	}
	t.Cleanup(func() { usageRealPath = oldReal })

	homes := n.usageWindowCodexHomes()
	if !slices.Contains(homes, n.codexHome()) {
		t.Fatalf("usageWindowCodexHomes missed default home: %v", homes)
	}
	if slices.Contains(homes, slowHome) {
		t.Fatalf("usageWindowCodexHomes kept blocked home: %v", homes)
	}
}

func TestUsageSnapshotDoesNotClobberConcurrentRuntimeUsage(t *testing.T) {
	n := boundedTestNode(t)
	n.codices.index.mu.Lock()
	n.codices.index.scanWait = 5 * time.Second
	n.codices.index.listWait = 5 * time.Second
	n.codices.index.mu.Unlock()

	now := time.Now().UTC()
	rolloutDir := filepath.Join(n.codexHome(), "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	if err := os.MkdirAll(rolloutDir, 0o700); err != nil {
		t.Fatal(err)
	}
	resetAt := now.Add(2 * time.Hour).Unix()
	line := fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","rate_limits":{"plan_type":"plus","primary":{"used_percent":42,"window_minutes":300,"resets_at":%d}}}}`+"\n", now.Format(time.RFC3339), resetAt)
	if err := os.WriteFile(filepath.Join(rolloutDir, "rollout-2026-12-03T00-00-00-e2000000-0000-4000-8000-000000000001.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	slowHome := canonicalCodexHome(filepath.Join(t.TempDir(), ".codex"), n.home)
	if err := os.MkdirAll(slowHome, 0o700); err != nil {
		t.Fatal(err)
	}
	n.configureCodex(proto.CodexConfig{Homes: []string{slowHome}})

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	oldGlob := codexAppDBGlob
	prefix := filepath.Clean(slowHome) + string(filepath.Separator)
	codexAppDBGlob = func(pattern string) ([]string, error) {
		if strings.HasPrefix(filepath.Clean(pattern), prefix) {
			enterOnce.Do(func() { close(entered) })
			<-release
		}
		return oldGlob(pattern)
	}
	unblock := func() {
		releaseOnce.Do(func() { close(release) })
		waitCodexIndexIdle(n)
	}
	t.Cleanup(func() {
		unblock()
		codexAppDBGlob = oldGlob
	})

	snapDone := make(chan proto.UsageSnapshot, 1)
	go func() { snapDone <- n.usageSnapshot() }()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("usageSnapshot never entered blocked home probe")
	}

	runtimeDone := make(chan struct{})
	rt := &runtimeConn{}
	rt.hello.Runtime = "opencode"
	payload := fmt.Sprintf(`{"provider":"opencode","name":"OpenCode","account_key":"acct-1","sampled_at":%q,"windows":[{"window_minutes":300,"used_percent":17,"resets_at":%q}]}`,
		now.Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
	go func() {
		n.runtimeUsageWindows(rt, []byte(payload), now)
		close(runtimeDone)
	}()
	select {
	case <-runtimeDone:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("runtimeUsageWindows blocked while usageSnapshot held lock")
	}

	unblock()
	snap := <-snapDone
	if !slices.ContainsFunc(snap.Accounts, func(a proto.UsageNodeAccount) bool { return a.Provider == "opencode" }) {
		t.Fatalf("usageSnapshot dropped concurrent runtime sample: %+v", snap.Accounts)
	}
	if !slices.ContainsFunc(snap.Accounts, func(a proto.UsageNodeAccount) bool { return a.Provider == "codex" }) {
		t.Fatalf("usageSnapshot missed local Codex rollout sample: %+v", snap.Accounts)
	}
}

func TestClaudeDirActiveSinceReleasesMutexBeforeRealPath(t *testing.T) {
	n := &Node{home: t.TempDir()}
	d := newClaudeDirs()
	n.cdirs = d
	pidDir := filepath.Join(t.TempDir(), "claude-profile")
	d.mu.Lock()
	d.byPID = map[int]string{424242: pidDir}
	d.mu.Unlock()

	oldReal := claudeActiveRealPath
	sawUnlocked := false
	claudeActiveRealPath = func(p string) string {
		if d.mu.TryLock() {
			sawUnlocked = true
			d.mu.Unlock()
		} else {
			t.Fatal("claudeDirs.mu held across claudeActiveRealPath syscall")
		}
		return oldReal(p)
	}
	t.Cleanup(func() { claudeActiveRealPath = oldReal })

	if !n.claudeDirActiveSince(t.TempDir(), oldReal(pidDir), time.Now()) {
		t.Fatal("expected claudeDirActiveSince to match live PID dir")
	}
	if !sawUnlocked {
		t.Fatal("claudeActiveRealPath was never invoked")
	}
}
