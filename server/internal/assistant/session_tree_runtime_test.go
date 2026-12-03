package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func newSessionTreeTestService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub()
	f.sessions["box"] = nil
	f.treeLifecycle = true
	f.answerNode(assistantwire.DeviceSessionTreeWriterStart, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			Session string `json:"session_id"`
			Resume  string `json:"resume_session_id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		sid := p.Session
		if p.Resume != "" {
			sid = p.Resume
		}
		return map[string]any{"session": proto.Session{SessionID: sid}}, nil
	})
	f.answerNode(assistantwire.DeviceSessionTreeStop, func(string, json.RawMessage) (any, error) {
		return map[string]bool{"stopped": false}, nil
	})
	f.answerNode("worktree.status", func(_ string, raw json.RawMessage) (any, error) {
		var req struct{ CWD string }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		linked := strings.HasPrefix(req.CWD, "/wt/")
		return proto.WorktreeStatus{Path: req.CWD, Root: "/code/app", Worktree: linked, Ours: linked}, nil
	})
	s := New(Options{Hub: f, Logf: testLogf(t)})
	installTestTrackKinds(s)
	return s, f
}

func TestSessionTreeSpawnLaunchesAgentQueuesBriefAndMCPTools(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := context.Background()

	// Seed parent session as live on "box" and mark spawned session "s1" as starting (stuck on startup prompt).
	writerStarts := 0
	f.answerNode(assistantwire.DeviceSessionTreeWriterStart, func(_ string, raw json.RawMessage) (any, error) {
		writerStarts++
		f.agents++
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil || p["tree_writer"] != true {
			t.Fatalf("writer start params = %s, %v", raw, err)
		}
		f.sessions["box"] = append(f.sessions["box"], proto.Session{
			MachineID:           "box",
			SessionID:           "s1",
			Cwd:                 p["cwd"].(string),
			Status:              proto.StatusIdle,
			State:               proto.StateNeedsYou,
			Starting:            true,
			PendingInteractions: 1,
		})
		return map[string]any{"session": proto.Session{SessionID: "s1"}}, nil
	})
	f.onStart = func(fh *fakeHub, p map[string]any) {
		fh.sessions["box"] = append(fh.sessions["box"], proto.Session{
			MachineID: "box", SessionID: "s2", Cwd: p["cwd"].(string), Status: proto.StatusIdle,
		})
	}
	f.sessions["box"] = []proto.Session{
		{
			MachineID: "box",
			SessionID: "parent-lead",
			Title:     "Parent Lead",
			Cwd:       "/code/app",
			Status:    proto.StatusIdle,
			State:     proto.StateIdle,
		},
	}

	// Register depth-0 root with policy allowing writes.
	_, err := s.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "box",
		SessionID: "parent-lead",
		Kind:      proto.SessionTreeKindProject,
		Title:     "Core Runtime",
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/code/app", BaseCWD: "/code/app"},
		Policy: &proto.SessionTreePolicy{
			MaxDepth:          2,
			MaxActiveChildren: 2,
			MaxTreeActive:     5,
			AllowWrite:        true,
		},
	})
	if err != nil {
		t.Fatalf("SessionTreeUpsertRoot: %v", err)
	}

	// 1. Agent calls MCP tool `tree_spawn` for a write-enabled child.
	spawnArgs, _ := json.Marshal(map[string]any{
		"title":       "Build feature",
		"prompt":      "Implement the runtime feature with tests.",
		"allow_write": true,
		"branch":      "feat/runtime-child",
	})
	res := s.agentTool(ctx, "box", "parent-lead", "tree_spawn", spawnArgs)
	if res.IsError {
		t.Fatalf("tree_spawn failed: %+v", res)
	}
	var spawnOut struct {
		SessionID     string `json:"session_id"`
		WorkspaceMode string `json:"workspace_mode"`
		WorkspacePath string `json:"workspace_path"`
		AutoCommit    bool   `json:"auto_commit"`
		BriefQueued   bool   `json:"brief_queued"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].Text), &spawnOut); err != nil {
		t.Fatalf("decode tree_spawn output: %v (%s)", err, res.Content[0].Text)
	}
	if launched, err := s.findSessionTreeNode(ctx, "box", "s1"); err != nil || launched == nil || launched.SessionID != spawnOut.SessionID {
		t.Fatalf("expected launched session ID s1 to resolve to %s, got %+v, %v", spawnOut.SessionID, launched, err)
	}
	if spawnOut.WorkspaceMode != string(proto.WorkspaceModeIsolatedWorktree) || spawnOut.WorkspacePath == "" || spawnOut.AutoCommit {
		t.Fatalf("expected isolated worktree with auto_commit=false, got %+v", spawnOut)
	}
	if writerStarts != 1 || len(f.started()) != 0 {
		t.Fatalf("got %d bounded writer starts and %d ordinary starts", writerStarts, len(f.started()))
	}

	// Because s1 started with Starting=true & PendingInteractions=1, brief must remain queued (not dropped or sent prematurely).
	queuedText, pending := s.SessionTreePendingBrief("box", "s1")
	if !pending || !strings.Contains(queuedText, "Implement the runtime feature") {
		t.Fatalf("expected brief to stay queued while agent is on startup prompt, pending=%v text=%q", pending, queuedText)
	}
	if len(f.agentSent) != 0 {
		t.Fatalf("expected 0 DeviceSessionSend calls while agent is starting, got %d", len(f.agentSent))
	}

	// Once startup prompt clears and SessionsChanged arrives, brief is delivered automatically.
	readySessions := []proto.Session{
		{MachineID: "box", SessionID: "s1", Status: proto.StatusIdle, State: proto.StateIdle, Starting: false, PendingInteractions: 0},
	}
	s.SessionsChanged(ctx, DeviceSessions{MachineID: "box", Sessions: readySessions})
	if _, stillPending := s.SessionTreePendingBrief("box", "s1"); stillPending {
		t.Fatal("brief should have been delivered once session became ready")
	}
	if len(f.agentSent) != 1 || f.agentSent[0]["session_id"] != "s1" {
		t.Fatalf("expected 1 brief send to s1, got %+v", f.agentSent)
	}

	// 2. Monotonic policy gate: read-only child cannot escalate allow_write via tree_spawn.
	roArgs, _ := json.Marshal(map[string]any{
		"title":       "Read-only auditor",
		"prompt":      "Inspect the code.",
		"allow_write": false,
	})
	roRes := s.agentTool(ctx, "box", "parent-lead", "tree_spawn", roArgs)
	if roRes.IsError {
		t.Fatalf("read-only tree_spawn failed: %+v", roRes)
	}
	var roOut struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal([]byte(roRes.Content[0].Text), &roOut)
	escArgs, _ := json.Marshal(map[string]any{
		"title":       "Illegal writer",
		"prompt":      "Try to escalate write.",
		"allow_write": true,
	})
	escRes := s.agentTool(ctx, "box", "s2", "tree_spawn", escArgs)
	if !escRes.IsError || !strings.Contains(escRes.Content[0].Text, "policy") && !strings.Contains(escRes.Content[0].Text, "read-only") {
		t.Fatalf("expected policy escalation rejection for read-only child, got %+v", escRes)
	}

	// 3. Child calls `tree_report(kind="done")` on isolated_worktree: computes git diff summary,
	// sets dirty=true, updates ArtifactSummary, delivers structured event to parent (NOT a fake user message!).
	var gitCommitCalls atomic.Int32
	f.answerNode("git.status", func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{
			"is_repo": true,
			"files": []map[string]any{
				{"path": "server/internal/assistant/session_tree.go", "index": ".", "worktree": "M", "added": 48, "deleted": 6},
				{"path": "server/internal/sessiontree/runtime_test.go", "index": "?", "worktree": "?", "added": 90, "deleted": 0},
			},
		}, nil
	})
	f.answerNode("git.commit", func(_ string, _ json.RawMessage) (any, error) {
		gitCommitCalls.Add(1)
		return nil, nil
	})
	sentBeforeReport := len(f.agentSent)
	reportArgs, _ := json.Marshal(map[string]any{
		"kind":     "done",
		"text":     "Implemented spawn launch and brief delivery.",
		"evidence": []string{"go test ./internal/sessiontree/..."},
	})
	repRes := s.agentTool(ctx, "box", "s1", "tree_report", reportArgs)
	if repRes.IsError {
		t.Fatalf("tree_report failed: %+v", repRes)
	}
	if gitCommitCalls.Load() != 0 {
		t.Fatal("isolated worktree must NEVER auto-commit")
	}
	// Verify parent received NO fake user message via session.send.
	if len(f.agentSent) != sentBeforeReport {
		t.Fatalf("tree_report must deliver structured event, not inject fake user message via session.send: %+v", f.agentSent[sentBeforeReport:])
	}

	// Verify node ArtifactSummary and dirty flag were updated.
	node, err := s.sessionTreeStore().SessionTreeGet(ctx, "box", spawnOut.SessionID)
	if err != nil || node == nil {
		t.Fatalf("get s1: %v", err)
	}
	if !node.Workspace.Dirty || node.State != proto.SessionTreeStateInReview {
		t.Fatalf("expected dirty=true and state=in_review, got dirty=%v state=%s", node.Workspace.Dirty, node.State)
	}
	if !strings.Contains(node.ArtifactSummary, "2 files changed (+138/-6)") {
		t.Fatalf("expected diff stats in ArtifactSummary, got %q", node.ArtifactSummary)
	}

	// Verify structured report event reached parent with diff stats.
	parentEvents := s.SessionTreeEvents(proto.SessionEntityRef("box", "parent-lead"), "")
	var foundReport *proto.SessionTreeEvent
	for i := range parentEvents {
		if parentEvents[i].Kind == proto.SessionTreeEventReport && parentEvents[i].NodeRef == node.EntityRef() {
			foundReport = &parentEvents[i]
		}
	}
	if foundReport == nil || foundReport.Diff == nil || !foundReport.Diff.Dirty || foundReport.Diff.FilesChanged != 2 || foundReport.Diff.Added != 138 || foundReport.Diff.Deleted != 6 {
		t.Fatalf("expected structured parent report event with diff, got %+v", parentEvents)
	}
}

func TestSessionTreeHibernateResampleTwoPhaseReconcileAndResume(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC)

	// Verify configurable settings HTTP round-trip.
	customCfg := sessiontree.DefaultRuntimeConfig()
	customCfg.StartupNoOutputMinutes = 25
	customCfg.IdleHibernateMinutes = 100
	customCfg.MaxLiveChildrenPerMachine = 6
	customCfg.MaxReclaimPerPass = 2
	body, _ := json.Marshal(customCfg)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/sessions/tree/settings", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT settings status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := s.sessionTreeRuntimeConfig(ctx); got.StartupNoOutputMinutes != 25 || got.IdleHibernateMinutes != 100 {
		t.Fatalf("settings not applied: %+v", got)
	}

	// Register root + 3 children on "box":
	// - c-active-screen: qualifies for (a) startup no-output, but re-sample detects active screen -> SKIPPED
	// - c-noout: qualifies for (a) startup no-output -> RECLAIMED (priority 1)
	// - c-idle: qualifies for (b) idle > 100m -> RECLAIMED (priority 2)
	_, err := s.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "box",
		SessionID: "root-h",
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/code/app"},
		Policy:    &proto.SessionTreePolicy{MaxDepth: 2, MaxActiveChildren: 4, MaxTreeActive: 10, AllowWrite: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	spawnDirect := func(sid string) {
		t.Helper()
		child, err := s.sessionTreeStore().SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
			ParentMachineID: "box",
			ParentSessionID: "root-h",
			MachineID:       "box",
			SessionID:       sid,
			Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Path: "/wt/" + sid, Branch: "wt/" + sid},
			Policy:          &proto.SessionTreePolicy{AllowWrite: true},
		})
		if err != nil {
			t.Fatalf("spawn %s: %v", sid, err)
		}
		handle := "rt-" + sid
		_, _ = s.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
			Machine:      "box",
			Session:      sid,
			ResumeHandle: &handle,
		}, child.UpdatedAt)
	}
	spawnDirect("c-active-screen")
	spawnDirect("c-noout")
	spawnDirect("c-idle")

	s.sessionTreeRT.mu.Lock()
	s.sessionTreeRT.ensureLocked()
	s.sessionTreeRT.sessionStarted[sessiontree.NodeKey{MachineID: "box", SessionID: "rt-c-active-screen"}] = now.Add(-45 * time.Minute)
	s.sessionTreeRT.sessionStarted[sessiontree.NodeKey{MachineID: "box", SessionID: "rt-c-noout"}] = now.Add(-40 * time.Minute)
	s.sessionTreeRT.sessionStarted[sessiontree.NodeKey{MachineID: "box", SessionID: "rt-c-idle"}] = now.Add(-150 * time.Minute)
	s.sessionTreeRT.mu.Unlock()

	s.fleet.shownMu.Lock()
	s.fleet.shown = map[string][]proto.Session{
		"box": {
			{MachineID: "box", SessionID: "rt-c-active-screen", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now.Add(-45 * time.Minute)},
			{MachineID: "box", SessionID: "rt-c-noout", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now.Add(-40 * time.Minute)},
			{MachineID: "box", SessionID: "rt-c-idle", Status: proto.StatusIdle, State: proto.StateIdle, LastText: "done step 1", UpdatedAt: now.Add(-110 * time.Minute)},
		},
	}
	s.fleet.shownMu.Unlock()

	// Re-sampling: rt-c-active-screen reports status=working on session.screen -> must be skipped!
	f.answerNode("session.screen", func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		if p["session_id"] == "rt-c-active-screen" {
			return map[string]any{"text": "compiling...", "status": proto.StatusWorking}, nil
		}
		return map[string]any{"text": "$ ", "status": proto.StatusIdle}, nil
	})
	f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{"items": []any{}, "to_seq": 0}, nil
	})

	// Track two-phase invariant: when StopIfIdle runs, Hibernated=true MUST already be persisted in the store!
	var stopped []string
	var persistedBeforeClose bool
	f.answerNode(assistantwire.DeviceSessionTreeStop, func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		sid, _ := p["session_id"].(string)
		stopped = append(stopped, sid)
		if sid == "rt-c-noout" {
			n, _ := s.sessionTreeStore().SessionTreeGet(ctx, "box", "c-noout")
			if n != nil && n.Hibernated && n.Hibernating {
				persistedBeforeClose = true
			}
		}
		return map[string]any{"stopped": true}, nil
	})

	reclaimed := s.RunSessionTreeHibernatePass(ctx, now)
	if len(reclaimed) != 1 || reclaimed[0].Session != "c-noout" {
		// Note: c-active-screen and c-noout were the 2 selected candidates; c-active-screen was skipped by re-sample,
		// so only c-noout closed on pass 1!
		t.Fatalf("pass 1 expected only c-noout reclaimed (c-active-screen skipped on re-sample), got %+v", reclaimed)
	}
	if !persistedBeforeClose {
		t.Fatal("two-phase violation: hibernated=true, hibernating=true was NOT persisted before StopIfIdle")
	}
	nNoOut, _ := s.sessionTreeStore().SessionTreeGet(ctx, "box", "c-noout")
	if !nNoOut.Hibernated || nNoOut.Hibernating || nNoOut.Workspace.Path != "/wt/c-noout" {
		t.Fatalf("expected c-noout hibernated with worktree preserved, got %+v", nNoOut)
	}
	nActiveScreen, _ := s.sessionTreeStore().SessionTreeGet(ctx, "box", "c-active-screen")
	if nActiveScreen.Hibernated {
		t.Fatal("c-active-screen had live screen activity and must NOT be hibernated")
	}

	// Mark rt-c-noout offline after Phase 2 close, then simulate crash mid-hibernation on c-idle
	// (Hibernated=true, Hibernating=true) and verify startup reconciliation confirms its process is gone.
	s.fleet.shownMu.Lock()
	for i := range s.fleet.shown["box"] {
		if s.fleet.shown["box"][i].SessionID == "rt-c-noout" {
			s.fleet.shown["box"][i].Status = proto.StatusOffline
		}
	}
	s.fleet.shownMu.Unlock()
	hibTrue := true
	beforeCrash, _ := s.sessionTreeStore().SessionTreeGet(ctx, "box", "c-idle")
	_, _ = s.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine:     "box",
		Session:     "c-idle",
		Hibernated:  &hibTrue,
		Hibernating: &hibTrue,
	}, beforeCrash.UpdatedAt)
	f.answerNode(assistantwire.DeviceSessionTreeProcess, func(string, json.RawMessage) (any, error) {
		return map[string]bool{"live": false}, nil
	})
	reconciled := s.reconcileSessionTreeHibernations(ctx)
	if reconciled != 1 {
		t.Fatalf("expected 1 half-done hibernation reconciled, got %d", reconciled)
	}
	nIdle, _ := s.sessionTreeStore().SessionTreeGet(ctx, "box", "c-idle")
	if !nIdle.Hibernated || nIdle.Hibernating {
		t.Fatalf("expected c-idle Hibernated=true, Hibernating=false after reconcile, got %+v", nIdle)
	}

	// Resume the writer in its original worktree through the bounded start path.
	var resumeParams map[string]any
	f.answerNode(assistantwire.DeviceSessionTreeWriterStart, func(_ string, raw json.RawMessage) (any, error) {
		if err := json.Unmarshal(raw, &resumeParams); err != nil {
			return nil, err
		}
		return map[string]any{"session": proto.Session{SessionID: "rt-c-noout"}}, nil
	})
	resumed, err := s.SessionTreeResume(ctx, proto.SessionTreeResumeRequest{Machine: "box", Session: "c-noout"})
	if err != nil {
		t.Fatalf("SessionTreeResume: %v", err)
	}
	if resumed.Hibernated || resumed.State != proto.SessionTreeStateActive || resumed.Workspace.Path != "/wt/c-noout" {
		t.Fatalf("unexpected resumed node: %+v", resumed)
	}
	if resumeParams["resume_session_id"] != "rt-c-noout" || resumeParams["cwd"] != "/wt/c-noout" || resumeParams["tree_writer"] != true {
		t.Fatalf("expected a bounded resume in the saved worktree, got %+v", resumeParams)
	}
}

func TestSessionTreeErrorsBeforeDoneBackoffAndSingleParentEvent(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := context.Background()

	_, _ = s.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "box",
		SessionID: "parent-err",
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/code/app"},
		Policy:    &proto.SessionTreePolicy{MaxDepth: 2, MaxActiveChildren: 4, MaxTreeActive: 8, AllowWrite: true},
	})
	_, _ = s.sessionTreeStore().SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box",
		ParentSessionID: "parent-err",
		MachineID:       "box",
		SessionID:       "child-retry",
		DefaultPool:     "pool-alpha",
		Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Path: "/wt/child-retry", Branch: "wt/retry"},
		Policy:          &proto.SessionTreePolicy{AllowWrite: true},
	})
	_, _ = s.sessionTreeStore().SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box",
		ParentSessionID: "parent-err",
		MachineID:       "box",
		SessionID:       "child-auth",
		DefaultPool:     "pool-alpha",
		Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/code/app"},
	})

	var gitStatusCalls atomic.Int32
	f.answerNode("git.status", func(_ string, _ json.RawMessage) (any, error) {
		gitStatusCalls.Add(1)
		return map[string]any{"is_repo": true, "files": []any{}}, nil
	})

	setSession := func(sess proto.Session) {
		s.fleet.shownMu.Lock()
		if s.fleet.shown == nil {
			s.fleet.shown = map[string][]proto.Session{}
		}
		updated := false
		for i := range s.fleet.shown[sess.MachineID] {
			if s.fleet.shown[sess.MachineID][i].SessionID == sess.SessionID {
				s.fleet.shown[sess.MachineID][i] = sess
				updated = true
			}
		}
		if !updated {
			s.fleet.shown[sess.MachineID] = append(s.fleet.shown[sess.MachineID], sess)
		}
		s.fleet.shownMu.Unlock()
	}

	// Attempt 1: 429 retryable -> state='retrying', retry_count=1, never flashes done/in_review, never runs git.status.
	t0 := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	setSession(proto.Session{
		MachineID: "box", SessionID: "child-retry", Status: proto.StatusIdle, State: proto.StateIdle,
		Rev: 1, UpdatedAt: t0, TurnError: "429 Too Many Requests", TurnErrorKind: proto.TurnErrorTransient,
	})
	s.sessionTreeTurnSettled(ctx, "box", "child-retry")
	n, _ := s.sessionTreeStore().SessionTreeGet(ctx, "box", "child-retry")
	if n.State != proto.SessionTreeStateRetrying || n.RetryCount != 1 || gitStatusCalls.Load() != 0 {
		t.Fatalf("attempt 1 want retrying count=1 gitStatus=0, got state=%s count=%d git=%d", n.State, n.RetryCount, gitStatusCalls.Load())
	}

	// Re-settling with the exact same transcript rev/error (same retry anchor) must NOT re-trigger!
	s.sessionTreeTurnSettled(ctx, "box", "child-retry")
	n, _ = s.sessionTreeStore().SessionTreeGet(ctx, "box", "child-retry")
	if n.RetryCount != 1 {
		t.Fatalf("same retry anchor should not increment retry count, got %d", n.RetryCount)
	}

	// Trigger due retry pass once RetryAfter elapses.
	retried := s.RunSessionTreeRetryPass(ctx, n.RetryAfter.Add(time.Second))
	if retried != 1 {
		t.Fatalf("expected 1 due retry dispatched, got %d", retried)
	}

	// Attempt 2: 503 retryable -> state='retrying', retry_count=2.
	setSession(proto.Session{
		MachineID: "box", SessionID: "child-retry", Status: proto.StatusIdle, State: proto.StateIdle,
		Rev: 2, UpdatedAt: t0.Add(time.Minute), TurnError: "503 Service Unavailable", TurnErrorKind: proto.TurnErrorTransient,
	})
	s.sessionTreeTurnSettled(ctx, "box", "child-retry")
	n, _ = s.sessionTreeStore().SessionTreeGet(ctx, "box", "child-retry")
	if n.State != proto.SessionTreeStateRetrying || n.RetryCount != 2 {
		t.Fatalf("attempt 2 want retrying count=2, got state=%s count=%d", n.State, n.RetryCount)
	}

	// Attempt 3 (exceeds max 2): state='error', emits ONE final parent event suggesting another pool/runtime.
	setSession(proto.Session{
		MachineID: "box", SessionID: "child-retry", Status: proto.StatusIdle, State: proto.StateIdle,
		Rev: 3, UpdatedAt: t0.Add(2 * time.Minute), TurnError: "overloaded_error", TurnErrorKind: proto.TurnErrorTransient,
	})
	s.sessionTreeTurnSettled(ctx, "box", "child-retry")
	n, _ = s.sessionTreeStore().SessionTreeGet(ctx, "box", "child-retry")
	if n.State != proto.SessionTreeStateError || !n.FinalFailureNotified {
		t.Fatalf("attempt 3 want terminal error + FinalFailureNotified, got %+v", n)
	}

	// Non-retryable 401 auth error on child-auth transitions immediately to 'error' with 1 parent event.
	setSession(proto.Session{
		MachineID: "box", SessionID: "child-auth", Status: proto.StatusIdle, State: proto.StateIdle,
		Rev: 1, UpdatedAt: t0, TurnError: "API Error: 401 invalid_api_key",
	})
	s.sessionTreeTurnSettled(ctx, "box", "child-auth")
	na, _ := s.sessionTreeStore().SessionTreeGet(ctx, "box", "child-auth")
	if na.State != proto.SessionTreeStateError || na.RetryCount != 0 || !na.FinalFailureNotified {
		t.Fatalf("non-retryable want immediate error count=0, got %+v", na)
	}

	// Verify each failed child emitted exactly ONE error_final event to parent suggesting another pool or runtime.
	evs := s.SessionTreeEvents(proto.SessionEntityRef("box", "parent-err"), "")
	retryFinalCount, authFinalCount := 0, 0
	for _, ev := range evs {
		if ev.Kind != proto.SessionTreeEventErrorFinal {
			continue
		}
		if !strings.Contains(ev.Suggestion, "another execution pool or runtime") {
			t.Fatalf("expected suggestion for another pool/runtime, got %q", ev.Suggestion)
		}
		if ev.NodeRef == n.EntityRef() {
			retryFinalCount++
		}
		if ev.NodeRef == na.EntityRef() {
			authFinalCount++
		}
	}
	if retryFinalCount != 1 || authFinalCount != 1 {
		t.Fatalf("expected exactly 1 error_final event per child, got retry=%d auth=%d", retryFinalCount, authFinalCount)
	}
}

func TestSessionTreeParentHandoverTriggerBudgetAndLineage(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := context.Background()

	_, _ = s.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "box",
		SessionID: "parent-old",
		Kind:      proto.SessionTreeKindProject,
		Title:     "Long-lived Parent",
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/code/app"},
		Policy:    &proto.SessionTreePolicy{MaxDepth: 3, MaxActiveChildren: 4, MaxTreeActive: 12, AllowWrite: true},
	})
	_, _ = s.sessionTreeStore().SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box",
		ParentSessionID: "parent-old",
		MachineID:       "box",
		SessionID:       "child-keep",
		Title:           "Open Worker",
		Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/code/app"},
	})

	// Put parent-old at 65% context usage, idle, nothing queued -> RunSessionTreeHandoverPass requests snapshot.
	s.fleet.shownMu.Lock()
	s.fleet.shown = map[string][]proto.Session{
		"box": {
			{
				MachineID:     "box",
				SessionID:     "parent-old",
				Status:        proto.StatusIdle,
				State:         proto.StateIdle,
				ContextTokens: 130000,
				ContextWindow: 200000,
			},
		},
	}
	s.fleet.shownMu.Unlock()

	if n := s.RunSessionTreeHandoverPass(ctx); n != 1 {
		t.Fatalf("expected 1 handover prompt sent at 65%% context idle, got %d", n)
	}
	if len(f.agentSent) != 1 || f.agentSent[0]["session_id"] != "parent-old" || !strings.Contains(f.agentSent[0]["text"].(string), "handover snapshot") {
		t.Fatalf("expected handover prompt sent to parent-old, got %+v", f.agentSent)
	}
	// Second pass while HandoverPending=true must not double-prompt.
	if n := s.RunSessionTreeHandoverPass(ctx); n != 0 {
		t.Fatalf("expected 0 duplicate handover prompts while pending, got %d", n)
	}

	// Complete handover with an oversized snapshot (> 10 KB): must truncate within 10 KB budget,
	// launch continuation session with snapshot as first context, link old -> new, and keep children attached!
	continued, err := s.SessionTreeCompleteHandover(ctx, proto.SessionTreeHandoverRequest{
		Machine: "box",
		Session: "parent-old",
		Snapshot: proto.SessionTreeHandoverSnapshot{
			State:     strings.Repeat("Detailed architectural progress and context. ", 400),
			Decisions: []string{"Keep hub communication-only", "Use 10 KB startup handover budget"},
			NextSteps: []string{"Verify open child worker", "Summarize final release notes"},
		},
	})
	if err != nil {
		t.Fatalf("SessionTreeCompleteHandover: %v", err)
	}
	if continued.SessionID == "" || continued.SessionID == "parent-old" {
		t.Fatalf("expected new continuation session ID, got %+v", continued)
	}
	if len(continued.HandoverArtifact) == 0 || len(continued.HandoverArtifact) > sessiontree.DefaultHandoverBudgetBytes {
		t.Fatalf("handover artifact bytes = %d, must be within (0, %d]", len(continued.HandoverArtifact), sessiontree.DefaultHandoverBudgetBytes)
	}
	if continued.PredecessorRef != proto.SessionEntityRef("box", "parent-old") || continued.HandoverCount != 1 {
		t.Fatalf("expected predecessor link to parent-old and handover_count=1, got %+v", continued)
	}

	// Verify old node is marked completed with SuccessorRef -> new.
	oldNode, err := s.sessionTreeStore().SessionTreeGet(ctx, "box", "parent-old")
	if err != nil || oldNode == nil {
		t.Fatalf("get parent-old: %v", err)
	}
	if oldNode.State != proto.SessionTreeStateCompleted || oldNode.SuccessorRef != continued.EntityRef() {
		t.Fatalf("expected old -> new link on completed parent-old, got %+v", oldNode)
	}

	// Verify existing child was re-linked onto the continuation parent node!
	child, err := s.sessionTreeStore().SessionTreeGet(ctx, "box", "child-keep")
	if err != nil || child == nil {
		t.Fatalf("get child-keep: %v", err)
	}
	if child.ParentSessionID != continued.SessionID || child.RootSessionID != continued.SessionID {
		t.Fatalf("expected child-keep attached to continuation %s, got parent=%s root=%s", continued.SessionID, child.ParentSessionID, child.RootSessionID)
	}

	// A node publication makes the newly started continuation ready for its first message.
	s.DrainSessionTreeBriefs(ctx, "box", []proto.Session{{SessionID: continued.ResumeHandle, Status: proto.StatusIdle}})
	// Verify continuation session received the bounded handover snapshot as its first context.
	foundContextSend := false
	for _, sent := range f.agentSent {
		if sent["session_id"] == continued.ResumeHandle && strings.Contains(sent["text"].(string), "# Session Handover Snapshot") {
			if len(sent["text"].(string)) > sessiontree.DefaultHandoverBudgetBytes {
				t.Fatalf("continuation startup context exceeded 10 KB budget: %d bytes", len(sent["text"].(string)))
			}
			foundContextSend = true
		}
	}
	if !foundContextSend {
		t.Fatalf("expected continuation session %s to receive handover snapshot as first context; sends=%+v", continued.SessionID, f.agentSent)
	}
}
