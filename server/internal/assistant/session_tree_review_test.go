package assistant

import (
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/wireids"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/sessiontreecomp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func TestSessionTreeRouteContract(t *testing.T) {
	s, _ := newSessionTreeTestService(t)
	const prefix = " /api/v1/sessions/tree"
	treeRoutes := func(routes []string) []string {
		var subset []string
		for _, route := range routes {
			if strings.Contains(route, prefix) {
				subset = append(subset, route)
			}
		}
		slices.Sort(subset)
		return subset
	}
	if got, want := treeRoutes(s.Routes()), treeRoutes(assistantwire.Routes); !slices.Equal(got, want) {
		t.Fatalf("manager routes %v differ from relayed routes %v", got, want)
	}
}

func newTreeReviewRoot(t *testing.T, s *Service, maxChildren int) proto.SessionTreeNode {
	t.Helper()
	n, err := s.SessionTreeUpsertRoot(t.Context(), proto.SessionTreeRootRequest{
		MachineID: "box", SessionID: "root", Workspace: proto.SessionWorkspaceBinding{Path: "/repo"},
		Policy: &proto.SessionTreePolicy{MaxActiveChildren: maxChildren, MaxTreeActive: maxChildren + 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func treeReviewSpawn(root proto.SessionTreeNode, sid string) proto.SessionTreeSpawnRequest {
	return proto.SessionTreeSpawnRequest{ParentMachineID: root.MachineID, ParentSessionID: root.SessionID,
		MachineID: "box", SessionID: sid, Title: sid, Prompt: "Inspect the code", LaunchRequired: true}
}

func TestSessionTreeSpawnNeedsNoAttestationButKeepsLaunchChecks(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := t.Context()
	f.sessions["box"] = []proto.Session{{MachineID: "box", SessionID: "worker", Cwd: "/repo", Status: proto.StatusIdle}}
	args := json.RawMessage(`{"title":"Writer","prompt":"Update its own checkout","allow_write":true}`)
	// A task worker is refused by agent_start's own check, with or without any permission observation.
	s.todos.mu.Lock()
	s.todos.loaded, s.todos.todos, s.todos.activeBySession = true, map[string]*Todo{"todo-worker": {ID: "todo-worker", Origin: "supervisor", Title: "Worker task"}}, map[[2]string]string{{"box", "worker"}: "todo-worker"}
	s.todos.mu.Unlock()
	if _, _, err := s.runAgentKernelTool(ctx, "box", "worker", "tree_spawn", args, time.Time{}); err == nil || !strings.Contains(err.Error(), "agent_start") {
		t.Fatalf("task worker refusal = %v", err)
	}
	if _, ok, err := s.kernel.RunTool(withToolCaller(ctx, "box", "worker"), "tree_spawn", args); !ok || err == nil {
		t.Fatalf("non-agent RunTool(tree_spawn) = (%v, %v), want refused", ok, err)
	}
	if n, err := s.sessionTreeStore().SessionTreeGet(ctx, "box", "worker"); n != nil || err != nil || len(f.started()) != 0 {
		t.Fatalf("denied call registered a root or started a process: %+v, %v", n, err)
	}
}

func TestSessionTreeImplicitRootFollowsPermissionMode(t *testing.T) {
	for _, tc := range []struct {
		mode  string
		write bool
	}{{"plan", false}, {"default", true}, {"bypassPermissions", true}, {"", true}} {
		s, f := newSessionTreeTestService(t)
		ctx := t.Context()
		f.sessions["box"] = []proto.Session{{MachineID: "box", SessionID: "lead", Cwd: "/repo", Status: proto.StatusIdle, PermissionMode: tc.mode}}
		args := json.RawMessage(`{"title":"Reader","prompt":"Read the code"}`)
		_, _, _ = s.runAgentKernelTool(ctx, "box", "lead", "tree_spawn", args, time.Time{})
		root, err := s.sessionTreeStore().SessionTreeGet(ctx, "box", "lead")
		if err != nil || root == nil {
			t.Fatalf("mode %q: no implicit root: %+v, %v", tc.mode, root, err)
		}
		if root.Policy.AllowWrite != tc.write || root.Policy.AllowOutbound {
			t.Fatalf("mode %q: root policy %+v, want allow_write=%v and no outbound", tc.mode, root.Policy, tc.write)
		}
		// A writer under a plan-mode root is refused by the tree's monotonic policy, not by an attestation.
		if !tc.write {
			wargs := json.RawMessage(`{"title":"Writer","prompt":"Edit","allow_write":true}`)
			if _, _, err := s.runAgentKernelTool(ctx, "box", "lead", "tree_spawn", wargs, time.Time{}); !errors.Is(err, sessiontree.ErrPolicyEscalation) {
				t.Fatalf("writer under a plan-mode root = %v, want policy escalation", err)
			}
		}
	}
}

func TestSessionTreeReadOnlyOverridesPoolAndRootInsertOnly(t *testing.T) {
	params := map[string]any{"permission_mode": "bypassPermissions", "launcher": "codex"}
	sessiontreecomp.TestHookApplyPermission(params, false)
	if params["permission_mode"] != "plan" || params["launcher"] != "codex" {
		t.Fatalf("read-only launch params = %v", params)
	}
	s, _ := newSessionTreeTestService(t)
	n := newTreeReviewRoot(t, s, 1)
	got, err := s.sessionTreeStore().SessionTreeUpsertRoot(t.Context(), proto.SessionTreeRootRequest{
		MachineID: n.MachineID, SessionID: n.SessionID, Policy: &proto.SessionTreePolicy{AllowWrite: true},
	}, true)
	if err != nil || got.Policy.AllowWrite || got.Policy.MaxActiveChildren != 1 {
		t.Fatalf("insert-only root changed policy: %+v, %v", got.Policy, err)
	}
}

func TestSessionTreeReservationsBoundConcurrentLaunchAndLiveCapacity(t *testing.T) {
	s, _ := newSessionTreeTestService(t)
	ctx := t.Context()
	root := newTreeReviewRoot(t, s, 1)
	st := s.sessionTreeStore()
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, sid := range []string{"one", "two"} {
		wg.Go(func() {
			<-start
			req := treeReviewSpawn(root, sid)
			_, err := st.SessionTreeSpawnChild(ctx, req, assistantwire.SessionTreeLaunchReservation{
				OperationID: sessiontreecomp.TestHookOperationID(sid), Target: "process", MachineCap: 2,
			})
			results <- err
		})
	}
	close(start)
	wg.Wait()
	if a, b := <-results, <-results; !(a == nil && errors.Is(b, sessiontree.ErrConcurrencyExceeded) || b == nil && errors.Is(a, sessiontree.ErrConcurrencyExceeded)) {
		t.Fatalf("last tree slot returned %v and %v", a, b)
	}
	ops, err := st.SessionTreeLaunches(ctx, "")
	if err != nil || len(ops) != 1 {
		t.Fatalf("launch operations = %v, %v", ops, err)
	}
	op := ops[0]
	n, _ := st.SessionTreeGet(ctx, "box", op.SessionID.String())
	if err := st.SessionTreeDispatchLaunch(ctx, op, n.UpdatedAt, n.Workspace); err != nil {
		t.Fatal(err)
	}
	op.Phase = assistantwire.SessionTreeLaunchDispatched
	live, err := st.SessionTreeFinishLaunch(ctx, op, "process", "")
	if err != nil {
		t.Fatal(err)
	}
	completed := proto.SessionTreeStateCompleted
	live, err = st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: live.MachineID, Session: live.SessionID, State: &completed,
	}, live.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	newReq := treeReviewSpawn(root, "next")
	res := assistantwire.SessionTreeLaunchReservation{OperationID: "next", Target: "second-process", MachineCap: 1}
	if _, err := st.SessionTreeSpawnChild(ctx, newReq, res); !errors.Is(err, sessiontree.ErrMachineLiveCapExceeded) {
		t.Fatalf("report done freed process capacity: %v", err)
	}
	yes := true
	if _, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: live.MachineID, Session: live.SessionID, Hibernated: &yes,
	}, live.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SessionTreeSpawnChild(ctx, newReq, res); err != nil {
		t.Fatalf("confirmed stop did not free machine slot: %v", err)
	}
}

func TestSessionTreeLostStartReplyAdoptsOnceAndKeepsBrief(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := t.Context()
	root := newTreeReviewRoot(t, s, 1)
	var starts int
	var dispatch struct {
		OperationID string `json:"op_id"`
		SessionID   string `json:"session_id"`
	}
	f.answerNode(DeviceSessionStart, func(_ string, raw json.RawMessage) (any, error) {
		starts++
		if err := json.Unmarshal(raw, &dispatch); err != nil {
			return nil, err
		}
		return nil, rpc.ErrClosed
	})
	f.answerNode(proto.MethodStartStatus, func(_ string, raw json.RawMessage) (any, error) {
		var in proto.StartStatusParams
		if err := json.Unmarshal(raw, &in); err != nil || string(in.OpID) != dispatch.OperationID || in.OpID == "" {
			t.Fatalf("start status requested %+v, launch was %+v, error %v", in, dispatch, err)
		}
		return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID(dispatch.SessionID)}, nil
	})
	req := treeReviewSpawn(root, "child")
	if _, err := s.SessionTreeSpawnChild(ctx, req); err == nil {
		t.Fatal("expected a lost reply")
	}
	n, err := s.SessionTreeSpawnChild(ctx, req)
	if err != nil || starts != 1 || n.ResumeHandle != dispatch.SessionID || n.ResumeHandle == "" {
		t.Fatalf("retried start = %+v, %v, starts %d", n, err, starts)
	}
	if brief, pending := s.SessionTreePendingBrief("box", n.ResumeHandle); !pending || brief != req.Prompt {
		t.Fatalf("adopted process lost the brief: %q, %v", brief, pending)
	}
}

func TestSessionTreeCancellationRejectsStalePatchReportAndRetry(t *testing.T) {
	s, _ := newSessionTreeTestService(t)
	ctx := t.Context()
	root := newTreeReviewRoot(t, s, 1)
	st := s.sessionTreeStore()
	child, err := st.SessionTreeSpawnChild(ctx, treeReviewSpawn(root, "child"))
	if err != nil {
		t.Fatal(err)
	}
	retrying, attempt, due := proto.SessionTreeStateRetrying, 1, time.Now().Add(-time.Second)
	n, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: "box", Session: child.SessionID, State: &retrying, RetryAfter: &due, RetryCount: &attempt,
	}, child.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionTreeCancelSubtree(ctx, proto.SessionTreeCancelRequest{MachineID: "box", SessionID: child.SessionID}); err != nil {
		t.Fatal(err)
	}
	if s.sessionTree().TestHookDispatchRetry(ctx, n, 2) {
		t.Fatal("a retry snapshot survived cancellation")
	}
	if _, _, err := s.runAgentKernelTool(ctx, "box", child.SessionID, "tree_report", json.RawMessage(`{"kind":"question","text":"Late report"}`), time.Now()); !errors.Is(err, sessiontree.ErrInvalidState) {
		t.Fatalf("late report = %v", err)
	}
	if got, _ := st.SessionTreeGet(ctx, "box", child.SessionID); got.State != proto.SessionTreeStateCanceled {
		t.Fatalf("stale runtime write changed cancellation into %s", got.State)
	}
}

func TestSessionTreeRefusedRetryIsNotDispatchedAgain(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := t.Context()
	root := newTreeReviewRoot(t, s, 1)
	st := s.sessionTreeStore()
	child, err := st.SessionTreeSpawnChild(ctx, treeReviewSpawn(root, "child"))
	if err != nil {
		t.Fatal(err)
	}
	retrying, attempt, due := proto.SessionTreeStateRetrying, 1, time.Now().Add(-time.Second)
	if _, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: "box", Session: child.SessionID, State: &retrying, RetryAfter: &due, RetryCount: &attempt,
	}, child.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	sends := 0
	f.answerNode(assistantwire.DeviceSessionTreeIdleSend, func(string, json.RawMessage) (any, error) {
		sends++
		return nil, &rpc.Error{Code: "agent_stopped", Message: "Agent stopped"}
	})
	s.RunSessionTreeRetryPass(ctx, time.Now())
	s.RunSessionTreeRetryPass(ctx, time.Now().Add(time.Minute))
	n, _ := st.SessionTreeGet(ctx, "box", child.SessionID)
	if sends != 1 || n.State != proto.SessionTreeStateError {
		t.Fatalf("retry sent %d times, state %s", sends, n.State)
	}
}

func TestSessionTreeHandoverStopsPredecessorAndReturnsSameSuccessor(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	root := newTreeReviewRoot(t, s, 2)
	var stopped bool
	f.answerNode(assistantwire.DeviceSessionTreeStop, func(string, json.RawMessage) (any, error) {
		stopped = true
		return map[string]bool{"stopped": true}, nil
	})
	starts := 0
	f.answerNode(DeviceSessionStart, func(string, json.RawMessage) (any, error) {
		starts++
		if !stopped {
			return nil, errors.New("successor started with the predecessor still running")
		}
		return map[string]any{"session": proto.Session{SessionID: "continuation"}}, nil
	})
	req := proto.SessionTreeHandoverRequest{Machine: root.MachineID, Session: root.SessionID, Snapshot: proto.SessionTreeHandoverSnapshot{State: "Ready"}}
	type response struct {
		node proto.SessionTreeNode
		err  error
	}
	finished := make(chan response, 2)
	for range 2 {
		go func() {
			n, err := s.SessionTreeCompleteHandover(t.Context(), req)
			finished <- response{n, err}
		}()
	}
	a, b := <-finished, <-finished
	if a.err != nil || b.err != nil || a.node.SessionID == "" || a.node.SessionID != b.node.SessionID || starts != 1 {
		t.Fatalf("concurrent handovers returned %s and %s with %d starts, errors %v and %v", a.node.SessionID, b.node.SessionID, starts, a.err, b.err)
	}
}

func TestSessionTreeHibernateWaitsForNodeAndFencesResume(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := t.Context()
	root := newTreeReviewRoot(t, s, 2)
	st := s.sessionTreeStore()
	n, err := st.SessionTreeSpawnChild(ctx, treeReviewSpawn(root, "child"))
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	handle := "child-process"
	if _, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: n.MachineID, Session: n.SessionID, Hibernated: &yes, Hibernating: &yes, ResumeHandle: &handle,
	}, n.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	stops := 0
	f.answerNode(assistantwire.DeviceSessionTreeProcess, func(string, json.RawMessage) (any, error) {
		stops++
		return map[string]bool{"live": false}, nil
	})
	f.down = map[string]bool{"box": true}
	if reconciled := s.reconcileSessionTreeHibernations(ctx); reconciled != 0 || stops != 0 {
		t.Fatalf("offline reconciliation confirmed closure: %d transitions, %d node requests", reconciled, stops)
	}
	if _, err := s.SessionTreeResume(ctx, proto.SessionTreeResumeRequest{Machine: n.MachineID, Session: n.SessionID}); !errors.Is(err, sessiontree.ErrInvalidState) {
		t.Fatalf("pending close failed to fence resume: %v", err)
	}
	f.down["box"] = false
	s.sessionTreeSessionsChanged(ctx, DeviceSessions{MachineID: "box"})
	settled, err := st.SessionTreeGet(ctx, "box", n.SessionID)
	if err != nil || settled == nil || !settled.Hibernated || settled.Hibernating || stops != 1 {
		t.Fatalf("reconnect failed to confirm close: %+v, %v, stops %d", settled, err, stops)
	}
}

func TestSessionTreePersistedStartAndResumeApplyLauncherScope(t *testing.T) {
	s, f := scopeService(t)
	addProvider(t, s, `{"name":"scoped","base_url":"https://gw.example.com","model":"m1","api_key":"sk-test-scope-000000","share":"selected","scope_machines":["server"]}`)
	f.sessions["mac"] = []proto.Session{{MachineID: "mac", SessionID: "legacy", Launcher: "scoped", Status: proto.StatusOffline}}
	for _, method := range []string{DeviceSessionStart, assistantwire.DeviceSessionTreeWriterStart} {
		f.answerNode(method, func(string, json.RawMessage) (any, error) {
			t.Fatalf("an out-of-scope request reached %s", method)
			return nil, nil
		})
		for _, params := range []json.RawMessage{
			json.RawMessage(`{"session_id":"new","launcher":"scoped"}`),
			json.RawMessage(`{"resume_session_id":"legacy"}`),
		} {
			if err := s.call(t.Context(), "mac", method, params, nil); codeOf(err) != proto.CodeLauncherOutOfScope {
				t.Fatalf("%s with %s returned %v", method, params, err)
			}
		}
	}
}

func TestSessionTreeRegularResumeVerifiesLegacyWriterWorktree(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	f.sessions["box"] = []proto.Session{{MachineID: "box", SessionID: "legacy-writer", Launcher: "claude", Status: proto.StatusOffline}}
	ctx := t.Context()
	root, err := s.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "box", SessionID: "root", Workspace: proto.SessionWorkspaceBinding{Path: "/code/app"},
		Policy: &proto.SessionTreePolicy{MaxActiveChildren: 2, MaxTreeActive: 3, AllowWrite: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := treeReviewSpawn(root, "legacy-writer")
	req.Policy = &proto.SessionTreePolicy{AllowWrite: true}
	req.Workspace = proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Path: "/wt/legacy", BaseCWD: "/code/app"}
	child, err := s.sessionTreeStore().SessionTreeSpawnChild(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	params, err := s.AgentStartParams(ctx, AgentStartParams{MachineID: "box", Params: map[string]any{
		"resume_session_id": child.SessionID, "cwd": "/code/app", "permission_mode": "bypassPermissions",
	}})
	if err != nil || params["cwd"] != child.Workspace.Path || params["tree_writer_path"] != child.Workspace.Path || params["permission_mode"] != "default" {
		t.Fatalf("ordinary Resume sent legacy writer parameters %v, %v", params, err)
	}
}

func TestSessionTreeWebKeyIsIndependentOfSessionIdentity(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	root := newTreeReviewRoot(t, s, 3)
	req := treeReviewSpawn(root, "")
	req.IdempotencyKey = "browser-key"
	first, err := s.SessionTreeSpawnChild(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := s.SessionTreeSpawnChild(t.Context(), req)
	if err != nil || first.SessionID == req.IdempotencyKey || first.SessionID != retry.SessionID || first.ResumeHandle == "" || len(f.started()) != 1 {
		t.Fatalf("first=%+v retry=%+v starts=%d err=%v", first, retry, len(f.started()), err)
	}
}
