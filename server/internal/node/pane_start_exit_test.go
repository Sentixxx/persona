package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// exitFakeHost is an in-memory host whose foreground argv a test controls. It reports plain shell names through
// ForegroundNamer (what the old detector saw) and full argv through foregroundArgvNamer (#21297).
type exitFakeHost struct {
	*readinessFrames
	names []string
	argvs [][]string
}

func (h *exitFakeHost) PaneForeground(context.Context, host.PaneRef) ([]string, error) {
	return h.names, nil
}

func (h *exitFakeHost) PaneForegroundArgv(context.Context, host.PaneRef) ([][]string, error) {
	return h.argvs, nil
}

func newExitNode(t *testing.T, names []string, argvs [][]string) (*Node, *paneStartExit) {
	t.Helper()
	n, _ := testNode(t)
	h := &exitFakeHost{
		readinessFrames: &readinessFrames{
			stateless: stateless{screenHost{bareHost: bareHost{kind: host.Orca}}},
			frames:    []string{"prompt\n"},
		},
		names: names,
		argvs: argvs,
	}
	n.hosts = host.NewRegistry(h)
	// A missing marker file: the start command has consumed it.
	p := &paneStartExit{file: filepath.Join(t.TempDir(), "agent-start-gone.sh")}
	return n, p
}

// Under load the foreground "shell" is Persona's own `zsh -ic … persona-codex-start …` wrapper. Its process name is
// zsh, so the old detector called the start dead after 3 s even though Codex exec'd ~20 s later (#21297).
func TestPaneStartExitOwnWrapperIsNotAnExit(t *testing.T) {
	n, p := newExitNode(t,
		[]string{"zsh"},
		[][]string{{"/usr/bin/zsh", "-ic", "builtin cd -- \"$1\"", "persona-codex-start", "/tmp/x", "--", "codex"}})
	p.since = time.Now().Add(-time.Hour) // far past any stall window
	if err := p.check(context.Background(), n, "orca:t1:l1", "Codex", ". ~/.persona/agent-start-1.sh"); err != nil {
		t.Fatalf("Persona's own start wrapper must not be judged an exited Codex: %v", err)
	}
}

// A foreground shell whose argv sources agent-start-*.sh is the same wrapper even before persona-codex-start execs.
func TestPaneStartExitAgentStartScriptArgvIsOwnWrapper(t *testing.T) {
	if !startWrapperArgv([]string{"zsh", "-c", ". /home/u/.persona/agent-start-4019585618.sh"}) {
		t.Fatal("agent-start sourcing line must be recognised as the own wrapper")
	}
	if startWrapperArgv([]string{"-zsh"}) {
		t.Fatal("an interactive login shell must not look like the own wrapper")
	}
}

// Pane content that changes renews the stall window: a slow start that keeps drawing is progress, not an exit.
func TestPaneStartExitScreenProgressRenews(t *testing.T) {
	n, p := newExitNode(t, []string{"zsh"}, [][]string{{"-zsh"}})
	ctx := context.Background()
	pane := "orca:t1:l1"

	if err := p.check(ctx, n, pane, "Codex", "loading MCP…"); err != nil {
		t.Fatal(err)
	}
	p.since = time.Now().Add(-time.Hour) // had been static long enough to trip the old window
	if err := p.check(ctx, n, pane, "Codex", "loading hooks…"); err != nil {
		t.Fatalf("a changed pane must renew the stall window, got %v", err)
	}
	if p.since.IsZero() || time.Since(p.since) > time.Second {
		t.Fatalf("progress did not restart the stall clock: since=%v", p.since)
	}

	// Once the pane is static again for the full window, a plain shell in front is still a real exit.
	p.since = time.Now().Add(-codexExitStallWait - time.Second)
	err := p.check(ctx, n, pane, "Codex", "loading hooks…")
	if err == nil || !strings.Contains(err.Error(), "Codex exited during startup") {
		t.Fatalf("a static plain shell past the window must still fail fast, got %v", err)
	}
}

// The Codex stall window tolerates a high-load exec gap (longer than Claude's fixed short window).
func TestPaneStartExitEngineWindows(t *testing.T) {
	n, p := newExitNode(t, []string{"zsh"}, [][]string{{"-zsh"}})
	// Past Claude's 3 s window but nowhere near Codex's 45 s load-tolerant one.
	p.since = time.Now().Add(-claudeGoneWait - time.Second)
	if err := p.check(context.Background(), n, "orca:t1:l1", "Codex", "static"); err != nil {
		t.Fatalf("Codex should use its longer load-tolerant window: %v", err)
	}

	p2 := &paneStartExit{file: p.file, since: time.Now().Add(-claudeGoneWait - time.Second)}
	if err := p2.check(context.Background(), n, "orca:t1:l1", "Claude Code", "static"); err == nil ||
		!strings.Contains(err.Error(), "Claude Code exited during startup") {
		t.Fatalf("Claude must keep its short gone window, got %v", err)
	}
}

// A marker that still exists means the start has not consumed its command yet: never an exit.
func TestPaneStartExitExistingMarkerWaits(t *testing.T) {
	n, _ := testNode(t)
	h := &exitFakeHost{
		readinessFrames: &readinessFrames{stateless: stateless{screenHost{bareHost: bareHost{kind: host.Orca}}}},
		names:           []string{"zsh"},
		argvs:           [][]string{{"-zsh"}},
	}
	n.hosts = host.NewRegistry(h)
	marker := filepath.Join(t.TempDir(), "agent-start-live.sh")
	if err := os.WriteFile(marker, []byte(". codex\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &paneStartExit{file: marker, since: time.Now().Add(-time.Hour)}
	if err := p.check(context.Background(), n, "orca:t1:l1", "Codex", "static"); err != nil {
		t.Fatalf("an unconsumed marker must not be judged exited: %v", err)
	}
}
