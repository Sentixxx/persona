package node

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func staleCodexNode(t *testing.T, quiet time.Duration) (*Node, *assistantProc, *codexConn) {
	t.Helper()
	n := assistantNode(t)
	p := &assistantProc{
		id:     "codex-stale-1",
		agent:  "codex",
		exited: make(chan struct{}),
		busy:   true,
		born:   time.Now().Add(-quiet - time.Minute),
	}
	p.lastOut.Store(int64(time.Minute)) // quiet for `quiet`
	c := &codexConn{
		n:        n,
		p:        p,
		threadID: p.id,
		turnID:   "turn-1",
		pending:  map[int64]chan codexReply{},
		asks:     map[string]context.CancelFunc{},
		files:    map[string][]string{},
		writeMessage: func([]byte) error {
			return errors.New("wedged pipe")
		},
	}
	p.cx = c
	n.procs[p.id] = p
	return n, p, c
}

func TestCodexStaleTurnReconcilesWhenThreadReadShowsIdle(t *testing.T) {
	prevTurn, prevRecheck, prevProbe, prevFn := assistantStaleTurn, assistantStaleRecheck, codexStaleProbeTimeout, codexRuntimeTurn
	assistantStaleTurn = 50 * time.Millisecond
	assistantStaleRecheck = 10 * time.Millisecond
	codexStaleProbeTimeout = 500 * time.Millisecond
	var probed atomic.Int32
	codexRuntimeTurn = func(_ context.Context, _ *assistantProc) (bool, error) {
		probed.Add(1)
		return false, nil // no inProgress turn
	}
	t.Cleanup(func() {
		assistantStaleTurn, assistantStaleRecheck, codexStaleProbeTimeout, codexRuntimeTurn = prevTurn, prevRecheck, prevProbe, prevFn
	})

	n, p, c := staleCodexNode(t, 5*time.Minute)
	n.reconcileStaleTurn(p)

	waitFor(t, "codex stale turn cleared", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.busy
	})
	if probed.Load() != 1 {
		t.Fatalf("expected 1 codex probe, got %d", probed.Load())
	}
	if got := c.turn(); got != "" {
		t.Fatalf("expected c.turnID to be cleared, got %q", got)
	}
	if got := rowStatus(t, n, p.id); got != proto.StatusDone {
		t.Fatalf("row status = %q, want done", got)
	}
}

func TestCodexStaleTurnRespectsPendingPhoneApproval(t *testing.T) {
	prevTurn, prevRecheck, prevFn := assistantStaleTurn, assistantStaleRecheck, codexRuntimeTurn
	assistantStaleTurn = 50 * time.Millisecond
	assistantStaleRecheck = 10 * time.Millisecond
	var probed atomic.Int32
	codexRuntimeTurn = func(_ context.Context, _ *assistantProc) (bool, error) {
		probed.Add(1)
		return false, nil
	}
	t.Cleanup(func() {
		assistantStaleTurn, assistantStaleRecheck, codexRuntimeTurn = prevTurn, prevRecheck, prevFn
	})

	n, p, c := staleCodexNode(t, 20*time.Minute)
	c.mu.Lock()
	c.asks["req-1"] = func() {}
	c.mu.Unlock()

	n.reconcileStaleTurn(p)
	p.mu.Lock()
	busy, probing := p.busy, p.staleProbing
	p.mu.Unlock()
	if probing || probed.Load() != 0 {
		t.Fatalf("expected no probe while a phone approval ask is pending, probing=%v probed=%d", probing, probed.Load())
	}
	if !busy {
		t.Fatal("turn with pending phone approval must remain busy")
	}
}

func TestCodexStaleTurnTimesOutAndRecyclesWedgedProcess(t *testing.T) {
	prevTurn, prevRecheck, prevTimeout, prevProbe, prevFn := assistantStaleTurn, assistantStaleRecheck, codexStaleTurnTimeout, codexStaleProbeTimeout, codexRuntimeTurn
	assistantStaleTurn = 50 * time.Millisecond
	assistantStaleRecheck = 10 * time.Millisecond
	codexStaleTurnTimeout = 100 * time.Millisecond
	codexStaleProbeTimeout = 150 * time.Millisecond
	codexRuntimeTurn = func(_ context.Context, _ *assistantProc) (bool, error) {
		return false, context.DeadlineExceeded
	}
	t.Cleanup(func() {
		assistantStaleTurn, assistantStaleRecheck, codexStaleTurnTimeout, codexStaleProbeTimeout, codexRuntimeTurn = prevTurn, prevRecheck, prevTimeout, prevProbe, prevFn
	})

	n, p, _ := staleCodexNode(t, 15*time.Minute)
	n.reconcileStaleTurn(p)

	waitFor(t, "wedged codex process timed out and removed", func() bool {
		p.mu.Lock()
		busy := p.busy
		p.mu.Unlock()
		n.mu.Lock()
		_, stillRegistered := n.procs[p.id]
		n.mu.Unlock()
		return !busy && !stillRegistered
	})
	p.mu.Lock()
	busy, turnErr, kind := p.busy, p.turnError, p.turnErrorKind
	p.mu.Unlock()
	if busy {
		t.Fatal("expected wedged Codex turn to clear p.busy after inactivity timeout")
	}
	if turnErr == "" || kind != proto.TurnErrorTransient {
		t.Fatalf("expected transient turnError on wedged Codex timeout, got err=%q kind=%q", turnErr, kind)
	}
}

// End-to-end pipe test (without stubbing codexRuntimeTurn): verifies that the watchdog's own
// thread/read RPC reply traversing codexConn.receive() does NOT advance p.lastOut, so a missed
// turn/completed is reconciled cleanly in production.
func TestCodexStaleTurnPipeReconcilesMissedCompletion(t *testing.T) {
	prevTurn, prevRecheck, prevProbe := assistantStaleTurn, assistantStaleRecheck, codexStaleProbeTimeout
	assistantStaleTurn = time.Minute
	assistantStaleRecheck = 10 * time.Millisecond
	codexStaleProbeTimeout = time.Second
	t.Cleanup(func() {
		assistantStaleTurn, assistantStaleRecheck, codexStaleProbeTimeout = prevTurn, prevRecheck, prevProbe
	})

	n := assistantNode(t)
	p, c, server := newFakeCodex(t, n, t.TempDir())
	p.id = "codex-pipe-idle"
	p.mu.Lock()
	p.busy = true
	p.born = time.Now().Add(-6 * time.Minute)
	p.lastOut.Store(int64(time.Minute)) // 5m quiet
	p.mu.Unlock()
	c.mu.Lock()
	c.threadID = p.id
	c.turnID = "turn-1"
	c.mu.Unlock()
	n.mu.Lock()
	n.procs[p.id] = p
	n.mu.Unlock()

	server.mu.Lock()
	server.results["thread/read"] = map[string]any{
		"thread": map[string]any{
			"turns": []map[string]any{{"id": "turn-1", "status": "completed"}},
		},
	}
	server.mu.Unlock()

	beforeOut := p.lastOut.Load()
	n.reconcileStaleTurn(p)

	waitFor(t, "pipe codex stale turn cleared after thread/read reply", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.busy
	})
	if got := len(server.sent("thread/read")); got != 1 {
		t.Fatalf("expected 1 thread/read RPC over pipe, got %d", got)
	}
	if got := p.lastOut.Load(); got != beforeOut {
		t.Fatalf("thread/read RPC reply must not advance p.lastOut: before=%d after=%d", beforeOut, got)
	}
	if got := c.turn(); got != "" {
		t.Fatalf("expected c.turnID cleared, got %q", got)
	}
}

// End-to-end pipe test (without stubbing codexRuntimeTurn): verifies that recurring thread/read
// replies reporting inProgress do NOT reset p.lastOut, and once quiet() crosses codexStaleTurnTimeout
// the watchdog sends turn/interrupt over the pipe, tolerates the turn/interrupt RPC reply without
// resetting lastOut, clears p.busy, and recycles the stuck process.
func TestCodexStaleTurnPipeInProgressProbesDoNotResetQuietAndReachTimeout(t *testing.T) {
	prevTurn, prevRecheck, prevTimeout, prevProbe := assistantStaleTurn, assistantStaleRecheck, codexStaleTurnTimeout, codexStaleProbeTimeout
	assistantStaleTurn = time.Minute
	assistantStaleRecheck = 10 * time.Millisecond
	codexStaleTurnTimeout = 10 * time.Minute
	codexStaleProbeTimeout = 150 * time.Millisecond
	t.Cleanup(func() {
		assistantStaleTurn, assistantStaleRecheck, codexStaleTurnTimeout, codexStaleProbeTimeout = prevTurn, prevRecheck, prevTimeout, prevProbe
	})

	n := assistantNode(t)
	p, c, server := newFakeCodex(t, n, t.TempDir())
	p.id = "codex-pipe-wedged"
	p.mu.Lock()
	p.busy = true
	p.born = time.Now().Add(-4 * time.Minute)
	p.lastOut.Store(int64(time.Minute)) // 3m quiet (> 1m stale probe, < 10m timeout)
	p.mu.Unlock()
	c.mu.Lock()
	c.threadID = p.id
	c.turnID = "turn-wedged"
	c.mu.Unlock()
	n.mu.Lock()
	n.procs[p.id] = p
	n.mu.Unlock()

	server.mu.Lock()
	server.results["thread/read"] = map[string]any{
		"thread": map[string]any{
			"turns": []map[string]any{{"id": "turn-wedged", "status": "inProgress"}},
		},
	}
	// turn/interrupt succeeds with an RPC reply but the wedged app-server never emits turn/completed.
	server.results["turn/interrupt"] = map[string]any{}
	server.mu.Unlock()

	beforeOut := p.lastOut.Load()
	n.reconcileStaleTurn(p)

	waitFor(t, "first inProgress thread/read probe finishes", func() bool {
		if len(server.sent("thread/read")) < 1 {
			return false
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.staleProbing
	})
	if got := p.lastOut.Load(); got != beforeOut {
		t.Fatalf("inProgress thread/read RPC reply reset p.lastOut: before=%d after=%d", beforeOut, got)
	}
	p.mu.Lock()
	stillBusy := p.busy
	p.mu.Unlock()
	if !stillBusy {
		t.Fatal("inProgress turn below codexStaleTurnTimeout must remain busy")
	}

	// Now cross the hard inactivity ceiling and run the next watchdog cycle.
	codexStaleTurnTimeout = 2 * time.Minute
	p.mu.Lock()
	p.staleLooked = time.Time{}
	p.mu.Unlock()
	n.reconcileStaleTurn(p)

	waitFor(t, "wedged pipe turn interrupted, cleared, and recycled", func() bool {
		p.mu.Lock()
		busy := p.busy
		p.mu.Unlock()
		n.mu.Lock()
		_, registered := n.procs[p.id]
		n.mu.Unlock()
		return !busy && !registered
	})
	if got := len(server.sent("turn/interrupt")); got != 1 {
		t.Fatalf("expected 1 turn/interrupt RPC over pipe, got %d", got)
	}
	if got := p.lastOut.Load(); got != beforeOut {
		t.Fatalf("thread/read and turn/interrupt RPC replies must not advance p.lastOut: before=%d after=%d", beforeOut, got)
	}
	p.mu.Lock()
	turnErr, kind := p.turnError, p.turnErrorKind
	p.mu.Unlock()
	if turnErr == "" || kind != proto.TurnErrorTransient {
		t.Fatalf("expected transient timeout turnError, got err=%q kind=%q", turnErr, kind)
	}
}

func TestCodexReceiveUpdatesLastOutOnlyForServerFrames(t *testing.T) {
	_, p, c := staleCodexNode(t, 20*time.Minute)
	beforeOut := p.lastOut.Load()

	// Pure JSON-RPC reply frame (Method == "") must NOT advance p.lastOut.
	ch := make(chan codexReply, 1)
	c.mu.Lock()
	c.pending[42] = ch
	c.mu.Unlock()
	c.receive(codexMessage{ID: json.RawMessage(`42`), Result: json.RawMessage(`{}`)})
	select {
	case <-ch:
	default:
		t.Fatal("expected pending reply channel to receive RPC response")
	}
	if got := p.lastOut.Load(); got != beforeOut {
		t.Fatalf("JSON-RPC reply frame must not advance p.lastOut: before=%d after=%d", beforeOut, got)
	}
	if p.quiet() < 10*time.Minute {
		t.Fatalf("expected quiet >= 10m after reply frame, got %s", p.quiet())
	}

	// Server-initiated notification frame (Method != "") MUST advance p.lastOut.
	c.receive(codexMessage{Method: "item/reasoning/textDelta", Params: []byte(`{"delta":"thinking"}`)})
	if p.quiet() > time.Second {
		t.Fatalf("expected notification frame to refresh p.lastOut, quiet=%s", p.quiet())
	}

	// Reset to stale and verify server-initiated request frame (Method != "" && ID != nil) also refreshes p.lastOut.
	p.lastOut.Store(beforeOut)
	handled := make(chan struct{}, 1)
	c.onMessage = func(codexMessage) { handled <- struct{}{} }
	c.receive(codexMessage{ID: json.RawMessage(`7`), Method: "item/commandExecution/requestApproval", Params: []byte(`{}`)})
	<-handled
	if p.quiet() > time.Second {
		t.Fatalf("expected server request frame to refresh p.lastOut, quiet=%s", p.quiet())
	}
}
