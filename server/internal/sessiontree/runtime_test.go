package sessiontree_test

import (
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func TestResolveEffectivePoolAndHibernatedBudgetExclusion(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	root, err := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{
		MachineID:   "m1",
		SessionID:   "root",
		DefaultPool: "pool-root",
		Workspace:   proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/repo"},
		Policy: &proto.SessionTreePolicy{
			MaxDepth:          3,
			MaxActiveChildren: 1,
			MaxTreeActive:     2,
			AllowWrite:        true,
		},
	}, now)
	if err != nil {
		t.Fatalf("ValidateRoot: %v", err)
	}
	c1, err := sessiontree.ValidateSpawn([]proto.SessionTreeNode{root}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "m1",
		ParentSessionID: "root",
		SessionID:       "c1",
	}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("spawn c1: %v", err)
	}
	nodes := []proto.SessionTreeNode{root, c1}

	if got := sessiontree.ResolveEffectivePool(nodes, sessiontree.NodeKey{MachineID: "m1", SessionID: "c1"}, ""); got != "pool-root" {
		t.Fatalf("ResolveEffectivePool inherited = %q, want pool-root", got)
	}
	if got := sessiontree.ResolveEffectivePool(nodes, sessiontree.NodeKey{MachineID: "m1", SessionID: "c1"}, "pool-child"); got != "pool-child" {
		t.Fatalf("ResolveEffectivePool explicit = %q, want pool-child", got)
	}

	// Active c1 occupies the 1 direct active slot; spawning c2 is blocked.
	if _, err := sessiontree.ValidateSpawn(nodes, proto.SessionTreeSpawnRequest{
		ParentMachineID: "m1",
		ParentSessionID: "root",
		SessionID:       "c2",
	}, now.Add(2*time.Minute)); !errors.Is(err, sessiontree.ErrConcurrencyExceeded) {
		t.Fatalf("want ErrConcurrencyExceeded while c1 is live, got %v", err)
	}

	// Hibernating c1 frees both MaxActiveChildren and MaxTreeActive slots.
	nodes[1].Hibernated = true
	c2, err := sessiontree.ValidateSpawn(nodes, proto.SessionTreeSpawnRequest{
		ParentMachineID: "m1",
		ParentSessionID: "root",
		SessionID:       "c2",
	}, now.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("spawn c2 after hibernating c1 should succeed, got %v", err)
	}
	if c2.SessionID != "c2" {
		t.Fatalf("unexpected c2: %+v", c2)
	}

	// Separate per-machine live child cap applies independently.
	cfg := sessiontree.DefaultRuntimeConfig()
	if err := sessiontree.CheckMachineLiveCap("m1", 5, cfg); err != nil {
		t.Fatalf("5 < 6 should pass machine cap: %v", err)
	}
	if err := sessiontree.CheckMachineLiveCap("m1", 6, cfg); !errors.Is(err, sessiontree.ErrMachineLiveCapExceeded) {
		t.Fatalf("6 >= 6 should fail with ErrMachineLiveCapExceeded, got %v", err)
	}
}

func TestSummarizeDiffFiles(t *testing.T) {
	clean := sessiontree.SummarizeDiffFiles(nil)
	if clean.Dirty || clean.FilesChanged != 0 || !strings.Contains(clean.Summary, "clean") {
		t.Fatalf("unexpected clean diff: %+v", clean)
	}

	dirty := sessiontree.SummarizeDiffFiles([]proto.SessionTreeDiffFile{
		{Path: "a.go", Worktree: "M", Added: 25, Deleted: 4},
		{Path: "b.go", Index: "A", Added: 10, Deleted: 0},
		{Path: "img.png", Index: "?", Worktree: "?", Binary: true},
	})
	if !dirty.Dirty || dirty.FilesChanged != 3 || dirty.Added != 35 || dirty.Deleted != 4 || dirty.BinaryFiles != 1 {
		t.Fatalf("unexpected dirty diff: %+v", dirty)
	}
	want := "3 files changed (+35/-4), 1 binary file"
	if dirty.Summary != want {
		t.Fatalf("summary = %q, want %q", dirty.Summary, want)
	}
	combined := sessiontree.FormatArtifactSummaryWithDiff("Implemented handler", dirty)
	if !strings.Contains(combined, "Implemented handler") || !strings.Contains(combined, want) {
		t.Fatalf("unexpected combined artifact summary: %q", combined)
	}
	// Calling FormatArtifactSummaryWithDiff twice does not duplicate the diff text.
	if again := sessiontree.FormatArtifactSummaryWithDiff(combined, dirty); again != combined {
		t.Fatalf("duplicate diff appended: %q", again)
	}
}

func TestSelectHibernateCandidatesPriorityAndCap(t *testing.T) {
	now := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)
	cfg := sessiontree.DefaultRuntimeConfig() // 30m no-output, 120m idle, >6 live LRU >15m, max 2/pass

	mk := func(sid string, depth int, hasOut, busy bool, startedAgo, idleAgo time.Duration) proto.SessionTreeHibernateCandidate {
		return proto.SessionTreeHibernateCandidate{
			Node: proto.SessionTreeNode{
				MachineID: "box",
				SessionID: sid,
				Depth:     depth,
				State:     proto.SessionTreeStateActive,
				CreatedAt: now.Add(-startedAgo),
			},
			Live:           true,
			Busy:           busy,
			HasOutput:      hasOut,
			StartedAt:      now.Add(-startedAgo),
			LastActivityAt: now.Add(-idleAgo),
		}
	}

	// Pass 1: priority (a) startup no-output >= 30m beats (b) idle > 120m and (c) LRU > 15m; capped at 2.
	candidates := []proto.SessionTreeHibernateCandidate{
		mk("root", 0, false, false, 300*time.Minute, 300*time.Minute), // depth 0 never reclaimed
		mk("busy", 1, false, true, 60*time.Minute, 60*time.Minute),    // busy never reclaimed
		mk("idle-old", 1, true, false, 200*time.Minute, 150*time.Minute),
		mk("no-out-newer", 1, false, false, 35*time.Minute, 35*time.Minute),
		mk("no-out-older", 1, false, false, 50*time.Minute, 50*time.Minute),
		mk("lru-1", 1, true, false, 80*time.Minute, 40*time.Minute),
	}
	got := sessiontree.SelectHibernateCandidates(candidates, cfg, now)
	if len(got) != 2 {
		t.Fatalf("want max 2 reclaimed per pass, got %d: %+v", len(got), got)
	}
	if got[0].Session != "no-out-older" || got[0].Reason != proto.HibernateReasonStartupNoOutput || got[0].Priority != 1 {
		t.Fatalf("got[0] = %+v, want no-out-older priority 1", got[0])
	}
	if got[1].Session != "no-out-newer" || got[1].Reason != proto.HibernateReasonStartupNoOutput || got[1].Priority != 1 {
		t.Fatalf("got[1] = %+v, want no-out-newer priority 1", got[1])
	}

	// Pass 2: once (a) is gone, (b) idle > 120m wins before (c) LRU > 15m.
	candidatesB := []proto.SessionTreeHibernateCandidate{
		mk("idle-130", 1, true, false, 200*time.Minute, 130*time.Minute),
		mk("idle-180", 1, true, false, 220*time.Minute, 180*time.Minute),
		mk("lru-20", 1, true, false, 40*time.Minute, 20*time.Minute),
	}
	gotB := sessiontree.SelectHibernateCandidates(candidatesB, cfg, now)
	if len(gotB) != 2 || gotB[0].Session != "idle-180" || gotB[1].Session != "idle-130" || gotB[0].Reason != proto.HibernateReasonIdleTimeout {
		t.Fatalf("pass 2 want [idle-180, idle-130] by idle_timeout, got %+v", gotB)
	}

	// Pass 3: 8 live children (> cap 6), none matching (a) or (b); LRU idle > 15m reclaims oldest 2.
	candidatesC := []proto.SessionTreeHibernateCandidate{
		mk("c1", 1, true, false, 50*time.Minute, 5*time.Minute),  // idle 5m <= 15m (protected)
		mk("c2", 1, true, false, 50*time.Minute, 10*time.Minute), // idle 10m <= 15m (protected)
		mk("c3", 1, true, false, 50*time.Minute, 20*time.Minute),
		mk("c4", 1, true, false, 60*time.Minute, 45*time.Minute), // oldest idle > 15m
		mk("c5", 1, true, false, 55*time.Minute, 30*time.Minute), // 2nd oldest idle > 15m
		mk("c6", 1, true, false, 40*time.Minute, 16*time.Minute),
		mk("c7", 1, true, true, 40*time.Minute, 25*time.Minute), // busy
		mk("c8", 1, true, false, 30*time.Minute, 18*time.Minute),
	}
	gotC := sessiontree.SelectHibernateCandidates(candidatesC, cfg, now)
	if len(gotC) != 2 {
		t.Fatalf("pass 3 want 2 LRU candidates, got %+v", gotC)
	}
	if gotC[0].Session != "c4" || gotC[1].Session != "c5" || gotC[0].Reason != proto.HibernateReasonMachineLiveLRU {
		t.Fatalf("pass 3 want [c4, c5] by machine_live_cap_lru, got %+v", gotC)
	}

	// Exactly 6 live children (not > 6) triggers zero LRU reclaims.
	gotAtCap := sessiontree.SelectHibernateCandidates(candidatesC[:6], cfg, now)
	if len(gotAtCap) != 0 {
		t.Fatalf("at cap (6 live children) want 0 LRU reclaims, got %+v", gotAtCap)
	}
}

func TestTurnErrorClassificationBackoffAndRetryAnchor(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	cfg := sessiontree.DefaultRuntimeConfig() // [15s, 45s], max 2

	retryableCases := []struct {
		err, kind, code string
	}{
		{"HTTP 429 Too Many Requests", "", ""},
		{"503 Service Unavailable", proto.TurnErrorTransient, ""},
		{"overloaded_error: upstream capacity", "", ""},
		{"502 Bad Gateway", "", ""},
	}
	for _, tc := range retryableCases {
		if got := sessiontree.ClassifyTurnError(tc.err, tc.kind, tc.code); got != proto.SessionTreeErrorRetryable {
			t.Errorf("ClassifyTurnError(%q, %q, %q) = %s, want retryable", tc.err, tc.kind, tc.code, got)
		}
	}

	nonRetryableCases := []struct {
		err, kind, code string
	}{
		{"API Error: 401 invalid_api_key", "", ""},
		{"insufficient_quota: billing limit reached", "", ""},
		{"usage limit reached", proto.TurnErrorUsageLimit, ""},
		{"404 model_not_found: invalid_model", "", ""},
		{"400 Bad Request: malformed schema", "", ""},
		{"images too large", proto.TurnErrorUser, proto.TurnErrorImagesTooLarge},
	}
	for _, tc := range nonRetryableCases {
		if got := sessiontree.ClassifyTurnError(tc.err, tc.kind, tc.code); got != proto.SessionTreeErrorNonRetryable {
			t.Errorf("ClassifyTurnError(%q, %q, %q) = %s, want non_retryable", tc.err, tc.kind, tc.code, got)
		}
	}

	// Retryable error bounded backoff: attempt 1 -> 15s, attempt 2 -> 45s, attempt 3 -> final 'error' + single parent event.
	node := proto.SessionTreeNode{
		MachineID:       "box",
		SessionID:       "child-1",
		ParentMachineID: "box",
		ParentSessionID: "parent-1",
		DefaultPool:     "pool-a",
		State:           proto.SessionTreeStateActive,
	}
	d1 := sessiontree.NextErrorTransition(node, "anchor-1", "429 Too Many Requests", proto.TurnErrorTransient, "", cfg, now)
	if d1.NoOp || d1.NextState != proto.SessionTreeStateRetrying || d1.RetryCount != 1 || d1.RetryAfter.Sub(now) != 15*time.Second || d1.EmitParentEvent {
		t.Fatalf("attempt 1 unexpected: %+v", d1)
	}
	node.State = d1.NextState
	node.RetryCount = d1.RetryCount
	node.RetryAfter = d1.RetryAfter
	node.RetryAnchor = d1.RetryAnchor

	// Same anchor must NOT re-trigger.
	dup := sessiontree.NextErrorTransition(node, "anchor-1", "429 Too Many Requests", proto.TurnErrorTransient, "", cfg, now.Add(20*time.Second))
	if !dup.NoOp {
		t.Fatalf("same retry anchor should be NoOp, got %+v", dup)
	}

	// Attempt 2 -> 45s backoff.
	t2 := now.Add(20 * time.Second)
	d2 := sessiontree.NextErrorTransition(node, "anchor-2", "503 Service Unavailable", proto.TurnErrorTransient, "", cfg, t2)
	if d2.NoOp || d2.NextState != proto.SessionTreeStateRetrying || d2.RetryCount != 2 || d2.RetryAfter.Sub(t2) != 45*time.Second || d2.EmitParentEvent {
		t.Fatalf("attempt 2 unexpected: %+v", d2)
	}
	node.State = d2.NextState
	node.RetryCount = d2.RetryCount
	node.RetryAfter = d2.RetryAfter
	node.RetryAnchor = d2.RetryAnchor

	// Attempt 3 exceeds max 2 -> terminal 'error' with one parent event suggesting another pool/runtime.
	t3 := t2.Add(50 * time.Second)
	d3 := sessiontree.NextErrorTransition(node, "anchor-3", "overloaded_error", proto.TurnErrorTransient, "", cfg, t3)
	if d3.NoOp || d3.NextState != proto.SessionTreeStateError || !d3.EmitParentEvent || !strings.Contains(d3.Suggestion, "another execution pool or runtime") {
		t.Fatalf("attempt 3 unexpected: %+v", d3)
	}
	node.State = d3.NextState
	node.RetryAnchor = d3.RetryAnchor
	node.FinalFailureNotified = true

	// Subsequent error after FinalFailureNotified must NOT emit a second parent event.
	d4 := sessiontree.NextErrorTransition(node, "anchor-4", "503 Service Unavailable", proto.TurnErrorTransient, "", cfg, t3.Add(time.Minute))
	if d4.EmitParentEvent {
		t.Fatalf("parent must receive at most one final failure event, got %+v", d4)
	}

	// Non-retryable transitions to 'error' immediately without retrying.
	fresh := proto.SessionTreeNode{MachineID: "box", SessionID: "child-2", State: proto.SessionTreeStateActive}
	dn := sessiontree.NextErrorTransition(fresh, "auth-1", "401 unauthorized invalid_api_key", "", "", cfg, now)
	if dn.NextState != proto.SessionTreeStateError || dn.RetryCount != 0 || !dn.EmitParentEvent {
		t.Fatalf("non-retryable should fail immediately to error with parent event, got %+v", dn)
	}
}

func TestHandoverTriggerAndBudgetEnforcement(t *testing.T) {
	cfg := sessiontree.DefaultRuntimeConfig() // 60%, 10 KB
	parent := proto.SessionTreeNode{
		MachineID: "box",
		SessionID: "parent-1",
		State:     proto.SessionTreeStateActive,
	}

	// Below 60% -> false.
	if sessiontree.ShouldHandover(parent, 59000, 100000, true, 0, true, cfg) {
		t.Fatal("59% should not trigger handover")
	}
	// At 60%, idle, 0 queued, has children -> true.
	if !sessiontree.ShouldHandover(parent, 60000, 100000, true, 0, true, cfg) {
		t.Fatal("60% idle parent with empty queue should trigger handover")
	}
	// Busy or queued or no children -> false.
	if sessiontree.ShouldHandover(parent, 80000, 100000, false, 0, true, cfg) {
		t.Fatal("busy parent must not trigger handover")
	}
	if sessiontree.ShouldHandover(parent, 80000, 100000, true, 1, true, cfg) {
		t.Fatal("parent with queued work must not trigger handover")
	}
	if sessiontree.ShouldHandover(parent, 80000, 100000, true, 0, false, cfg) {
		t.Fatal("leaf node without children must not trigger parent handover")
	}

	// Hard 10 KB budget enforcement with multi-byte UTF-8 text.
	huge := strings.Repeat("状态更新-decision-🚀 ", 1200)
	artifact := sessiontree.AssembleHandoverArtifact(proto.SessionTreeHandoverSnapshot{
		NodeRef:      parent.EntityRef(),
		State:        huge,
		Decisions:    []string{"Use isolated worktrees", "Never auto-commit"},
		OpenChildren: []string{"worker-a (active)", "worker-b (in_review)"},
		NextSteps:    []string{"Review worker diffs", "Merge approved changes"},
	}, sessiontree.DefaultHandoverBudgetBytes)
	if len(artifact) > sessiontree.DefaultHandoverBudgetBytes {
		t.Fatalf("artifact bytes = %d, exceeds 10 KB budget %d", len(artifact), sessiontree.DefaultHandoverBudgetBytes)
	}
	if !utf8.ValidString(artifact) {
		t.Fatal("truncated handover artifact is not valid UTF-8")
	}
	if !strings.HasSuffix(artifact, "...[truncated]") {
		t.Fatalf("expected truncation marker on oversized snapshot, got suffix %q", artifact[len(artifact)-32:])
	}
}

func TestUntrackedDiffStatsAndReplaceOldSummary(t *testing.T) {
	patch := "diff --git a/new.txt b/new.txt\n--- /dev/null\n+++ b/new.txt\n@@ -0,0 +1,2 @@\n+one\n+++two\n"
	if added, binary := sessiontree.UntrackedDiffStats(patch); added != 2 || binary {
		t.Fatalf("untracked diff = %d lines, binary=%v", added, binary)
	}
	if added, binary := sessiontree.UntrackedDiffStats("Binary files /dev/null and new.png differ\n"); added != 0 || !binary {
		t.Fatalf("untracked binary = %d lines, binary=%v", added, binary)
	}
	old := "Implemented updates | 1 file changed (+1/-0) | 2 files changed (+2/-1), 1 binary file"
	if got := sessiontree.FormatArtifactSummaryWithDiff(old, proto.SessionTreeDiffSummary{Summary: "3 files changed (+8/-2)"}); got != "Implemented updates | 3 files changed (+8/-2)" {
		t.Fatalf("diff summary = %q", got)
	}
}

func TestSelectHibernateCandidatesExemptsProjectManagers(t *testing.T) {
	now := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	old := now.Add(-5 * time.Hour)
	candidates := []proto.SessionTreeHibernateCandidate{
		{
			Node: proto.SessionTreeNode{
				MachineID: "mac",
				SessionID: "project:alpha",
				Kind:      proto.SessionTreeKindProject,
				Depth:     1,
				CreatedAt: old,
				UpdatedAt: old,
			},
			Live:           true,
			HasOutput:      false,
			StartedAt:      old,
			LastActivityAt: old,
		},
		{
			Node: proto.SessionTreeNode{
				MachineID: "mac",
				SessionID: "worker-1",
				Kind:      proto.SessionTreeKindSession,
				Depth:     2,
				CreatedAt: old,
				UpdatedAt: old,
			},
			Live:           true,
			HasOutput:      true,
			StartedAt:      old,
			LastActivityAt: old,
		},
	}
	got := sessiontree.SelectHibernateCandidates(candidates, sessiontree.DefaultRuntimeConfig(), now)
	if len(got) != 1 || got[0].Session != "worker-1" {
		t.Fatalf("SelectHibernateCandidates = %+v, want only worker-1 (project manager must be exempt)", got)
	}
}

func TestSelectHibernateCandidatesExemptsResidentSession(t *testing.T) {
	now := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	old := now.Add(-5 * time.Hour)
	candidate := proto.SessionTreeHibernateCandidate{
		Node: proto.SessionTreeNode{
			MachineID: "mac",
			SessionID: "resident-worker",
			Kind:      proto.SessionTreeKindSession,
			Depth:     1,
			Resident:  true,
			CreatedAt: old,
			UpdatedAt: old,
		},
		Live:           true,
		HasOutput:      true,
		StartedAt:      old,
		LastActivityAt: old,
	}
	got := sessiontree.SelectHibernateCandidates([]proto.SessionTreeHibernateCandidate{candidate}, sessiontree.DefaultRuntimeConfig(), now)
	if len(got) != 0 {
		t.Fatalf("SelectHibernateCandidates = %+v, want no resident session candidates", got)
	}
}
