package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

func putTestTreeNode(s *Service, node proto.SessionTreeNode) {
	ctx := context.Background()
	g := s.nodeGraph()
	isRoot := node.Depth == 0 && node.ParentSessionID == ""
	_, _ = g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(node, isRoot))
	if node.ParentSessionID != "" {
		_, _ = g.PutConnection(ctx, nodegraphwire.Connection{
			Src:    nodegraphwire.SessionNodeID(node.MachineID, node.SessionID),
			Dst:    nodegraphwire.SessionNodeID(node.ParentMachineID, node.ParentSessionID),
			Kind:   nodegraphwire.ConnParent,
			Source: nodegraphwire.SourceRuntime,
		})
	}
}

func updateTestTreeNode(s *Service, key sessiontree.NodeKey, fn func(*proto.SessionTreeNode)) {
	ctx := context.Background()
	g := s.nodeGraph()
	gn, _ := g.GetNode(ctx, nodegraphwire.SessionNodeID(key.MachineID, key.SessionID))
	var n proto.SessionTreeNode
	if gn != nil {
		if existing, ok := nodegraph.SessionTreeNodeFromGraphNode(*gn); ok {
			n = existing
		}
	}
	if n.SessionID == "" {
		n = proto.SessionTreeNode{MachineID: key.MachineID, SessionID: key.SessionID}
	}
	fn(&n)
	isRoot := n.Depth == 0 && n.ParentSessionID == ""
	_, _ = g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, isRoot))
}

func TestSessionTreeReplaysUnsentLaunchWithSameRequest(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := t.Context()
	st := s.sessionTreeStore()
	root := newTreeReviewRoot(t, s, 1)
	req := treeReviewSpawn(root, "child")
	id := assistantwire.SessionTreeOperationID(sessiontree.OperationID(req.ParentMachineID, req.ParentSessionID, req.MachineID, req.SessionID))
	res := assistantwire.SessionTreeLaunchReservation{OperationID: id, Target: "reserved-handle", MachineCap: 1, Brief: req.Prompt}
	n, err := st.SessionTreeSpawnChild(ctx, req, res)
	if err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"session_id": res.Target.String(), "op_id": string(id), "launcher": "saved", "model": "saved-model"}
	payload, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	op := assistantwire.SessionTreeLaunchOperation{OperationID: id, MachineID: "box", SessionID: "child", Target: res.Target, StartParams: payload}
	if err := st.SessionTreeDispatchLaunch(ctx, op, n.UpdatedAt, n.Workspace, payload); err != nil {
		t.Fatal(err)
	}
	f.answerNode(proto.MethodStartStatus, func(string, json.RawMessage) (any, error) {
		return proto.StartStatus{State: assistantwire.SessionTreeStartAbsent}, nil
	})
	starts := 0
	f.answerNode(DeviceSessionStart, func(_ string, raw json.RawMessage) (any, error) {
		starts++
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		for k, want := range params {
			if got[k] != want {
				t.Fatalf("replay changed %s from %v to %v", k, want, got[k])
			}
		}
		return map[string]any{"session": proto.Session{SessionID: "actual-handle"}}, nil
	})
	s.hierarchy().ReconcileLaunches(ctx)
	got, err := s.SessionTreeSpawnChild(ctx, req)
	if err != nil || got.ResumeHandle != "actual-handle" || starts != 1 {
		t.Fatalf("reconciled launch = %+v, %v, starts=%d", got, err, starts)
	}
}

func TestSessionTreeHandoverRequiresLaunchReceipt(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := t.Context()
	root := newTreeReviewRoot(t, s, 2)
	st := s.sessionTreeStore()
	res := assistantwire.SessionTreeLaunchReservation{OperationID: "launch", Target: "worker", MachineCap: 2}
	child, err := st.SessionTreeSpawnChild(ctx, treeReviewSpawn(root, "predecessor"), res)
	if err != nil {
		t.Fatal(err)
	}
	op := assistantwire.SessionTreeLaunchOperation{OperationID: res.OperationID, MachineID: "box", SessionID: "predecessor", Target: res.Target}
	if err := st.SessionTreeDispatchLaunch(ctx, op, child.UpdatedAt, child.Workspace); err != nil {
		t.Fatal(err)
	}
	stops := 0
	f.answerNode(assistantwire.DeviceSessionTreeStop, func(string, json.RawMessage) (any, error) {
		stops++
		return map[string]bool{"stopped": false}, nil
	})
	req := proto.SessionTreeHandoverRequest{Machine: child.MachineID, Session: child.SessionID}
	if _, err := s.SessionTreeCompleteHandover(ctx, req); !errors.Is(err, sessiontree.ErrInvalidState) || stops != 0 {
		t.Fatalf("handover while launch was unconfirmed stopped %d processes, returned %v", stops, err)
	}
}

func TestSessionTreeRefusedHandoverPreservesPredecessorAndChildren(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := t.Context()
	root := newTreeReviewRoot(t, s, 2)
	st := s.sessionTreeStore()
	if _, err := st.SessionTreeSpawnChild(ctx, treeReviewSpawn(root, "child")); err != nil {
		t.Fatal(err)
	}
	f.answerNode(assistantwire.DeviceSessionTreeStop, func(string, json.RawMessage) (any, error) {
		return map[string]bool{"stopped": true}, nil
	})
	starts := 0
	f.answerNode(DeviceSessionStart, func(string, json.RawMessage) (any, error) {
		starts++
		if starts == 1 {
			old, _ := st.SessionTreeGet(ctx, "box", root.SessionID)
			child, _ := st.SessionTreeGet(ctx, "box", "child")
			if old.State.Terminal() || child.ParentSessionID != root.SessionID {
				t.Fatalf("handover committed before the node receipt: %+v, %+v", old, child)
			}
			return nil, &rpc.Error{Code: "launcher_unavailable", Message: "Launcher unavailable"}
		}
		return map[string]any{"session": proto.Session{SessionID: "continued"}}, nil
	})
	req := proto.SessionTreeHandoverRequest{Machine: "box", Session: root.SessionID}
	if _, err := s.SessionTreeCompleteHandover(ctx, req); err == nil {
		t.Fatal("expected the first continuation to be refused")
	}
	old, _ := st.SessionTreeGet(ctx, "box", root.SessionID)
	child, _ := st.SessionTreeGet(ctx, "box", "child")
	if old.State != root.State || !old.Hibernated || old.HandoverPending || old.SuccessorRef != "" || child.ParentSessionID != root.SessionID {
		t.Fatalf("failed handover left predecessor %+v and child %+v", old, child)
	}
	next, err := s.SessionTreeCompleteHandover(ctx, req)
	if err != nil || next.ResumeHandle != "continued" || starts != 2 {
		t.Fatalf("retry returned %+v, %v, starts=%d", next, err, starts)
	}
	child, _ = st.SessionTreeGet(ctx, "box", "child")
	if child.ParentSessionID != next.SessionID {
		t.Fatalf("confirmed continuation did not inherit its child: %+v", child)
	}
}

func sleepingTreeChild(t *testing.T, s *Service, legacy bool) proto.SessionTreeNode {
	t.Helper()
	ctx := t.Context()
	root := newTreeReviewRoot(t, s, 3)
	st := s.sessionTreeStore()
	n, err := st.SessionTreeSpawnChild(ctx, treeReviewSpawn(root, "child"))
	if err != nil {
		t.Fatal(err)
	}
	hib := true
	handle := "actual-handle"
	n, err = st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: "box", Session: n.SessionID, Hibernated: &hib, Hibernating: &legacy, ResumeHandle: &handle,
	}, n.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSessionTreePublicationCountsOrdinaryAndLegacyResume(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "legacy"}[legacy], func(t *testing.T) {
			s, f := newSessionTreeTestService(t)
			ctx := t.Context()
			n := sleepingTreeChild(t, s, legacy)
			st := s.sessionTreeStore()
			f.answerNode(assistantwire.DeviceSessionTreeProcess, func(string, json.RawMessage) (any, error) {
				return map[string]bool{"live": true}, nil
			})
			s.sessionTreeSessionsChanged(ctx, DeviceSessions{MachineID: "box", Sessions: []proto.Session{{SessionID: n.ResumeHandle, Status: proto.StatusWorking}}})
			current, _ := st.SessionTreeGet(ctx, "box", n.SessionID)
			if current.Hibernated || current.Hibernating {
				t.Fatalf("resumed child still marked asleep: %+v", current)
			}
			req := proto.SessionTreeSpawnRequest{ParentMachineID: "box", ParentSessionID: n.ParentSessionID, SessionID: "another", MachineID: "box"}
			res := assistantwire.SessionTreeLaunchReservation{OperationID: "another", Target: "another-handle", MachineCap: 1}
			if _, err := st.SessionTreeSpawnChild(ctx, req, res); !errors.Is(err, sessiontree.ErrMachineLiveCapExceeded) {
				t.Fatalf("ordinary resume escaped the machine cap: %v", err)
			}
		})
	}
}

func TestSessionTreeReplaysUnsentResumeAndClearsDetachedRefusal(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n := sleepingTreeChild(t, s, false)
	st := s.sessionTreeStore()
	op := assistantwire.SessionTreeLaunchOperation{
		OperationID: "tree-resume", MachineID: "box", SessionID: wireids.SessionID(n.SessionID),
		Target: wireids.SessionID(n.ResumeHandle), Resume: true, Phase: assistantwire.SessionTreeLaunchDispatched,
		StartParams: json.RawMessage(`{"resume_session_id":"actual-handle","op_id":"tree-resume"}`),
	}
	res := assistantwire.SessionTreeLaunchReservation{
		OperationID: op.OperationID, Target: op.Target, StartParams: op.StartParams, Resume: true,
	}
	if _, err := st.SessionTreeClaimResume(ctx, n, 3, res); err != nil {
		t.Fatal(err)
	}
	f.answerNode(proto.MethodStartStatus, func(string, json.RawMessage) (any, error) {
		return proto.StartStatus{State: assistantwire.SessionTreeStartAbsent}, nil
	})
	starts := 0
	f.answerNode(DeviceSessionStart, func(_ string, raw json.RawMessage) (any, error) {
		starts++
		var request map[string]any
		if err := json.Unmarshal(raw, &request); err != nil || request["op_id"] != "tree-resume" || request["resume_session_id"] != n.ResumeHandle {
			t.Fatalf("replayed resume = %s, %v", raw, err)
		}
		cancel()
		return nil, &rpc.Error{Code: "launcher_unavailable", Message: "Launcher unavailable"}
	})
	s.hierarchy().ReconcileLaunches(ctx)
	s.hierarchy().ReconcileLaunches(t.Context())
	current, _ := st.SessionTreeGet(t.Context(), "box", n.SessionID)
	if !current.Hibernated || current.Hibernating || current.ResumeHandle != n.ResumeHandle || starts != 1 {
		t.Fatalf("refused resume stranded the operation: %+v, starts=%d", current, starts)
	}
	ops, err := st.SessionTreeLaunches(t.Context(), op.OperationID)
	if err != nil || len(ops) != 1 || ops[0].Phase != assistantwire.SessionTreeLaunchFailed {
		t.Fatalf("resume refusal receipt = %+v, %v", ops, err)
	}
}

func TestSessionTreeCompletionFencesAllAutomaticPrompts(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := t.Context()
	root := newTreeReviewRoot(t, s, 2)
	st := s.sessionTreeStore()
	n, err := s.SessionTreeSpawnChild(ctx, treeReviewSpawn(root, "child"))
	if err != nil {
		t.Fatal(err)
	}
	retry, due, attempt := proto.SessionTreeStateRetrying, time.Now().Add(-time.Second), 1
	n, err = st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: "box", Session: n.SessionID, State: &retry, RetryAfter: &due, RetryCount: &attempt,
	}, n.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.runAgentKernelTool(ctx, "box", n.ResumeHandle, "tree_report", json.RawMessage(`{"kind":"done","text":"Finished"}`), time.Now()); err != nil {
		t.Fatal(err)
	}
	f.answerNode(assistantwire.DeviceSessionTreeIdleSend, func(string, json.RawMessage) (any, error) {
		t.Fatal("automatic prompt dispatched after tree_report(done)")
		return nil, nil
	})
	if sent := s.DrainSessionTreeBriefs(ctx, "box", []proto.Session{{SessionID: n.ResumeHandle, Status: proto.StatusIdle}}); sent != 0 {
		t.Fatalf("dispatched %d startup briefs", sent)
	}
	if s.treeRetry().DispatchRetry(ctx, n, 2) || s.treeHandover().DispatchHandoverPrompt(ctx, n, n.ResumeHandle, []string{"worker"}) {
		t.Fatal("a stale dispatch survived completion")
	}
}

func TestSessionTreeCompletionWaitsForAnInFlightRetry(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := t.Context()
	root := newTreeReviewRoot(t, s, 2)
	st := s.sessionTreeStore()
	n, err := st.SessionTreeSpawnChild(ctx, treeReviewSpawn(root, "child"))
	if err != nil {
		t.Fatal(err)
	}
	retry, due, attempt := proto.SessionTreeStateRetrying, time.Now().Add(-time.Second), 1
	n, err = st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: "box", Session: n.SessionID, State: &retry, RetryAfter: &due, RetryCount: &attempt,
	}, n.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	f.answerNode(assistantwire.DeviceSessionTreeIdleSend, func(string, json.RawMessage) (any, error) {
		close(entered)
		<-release
		return map[string]bool{"ok": true}, nil
	})
	retried := make(chan bool, 1)
	go func() { retried <- s.treeRetry().DispatchRetry(ctx, n, 2) }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("retry did not reach the node")
	}
	reported := make(chan error, 1)
	ready := make(chan struct{})
	go func() {
		close(ready)
		_, _, err := s.runAgentKernelTool(ctx, "box", n.SessionID, "tree_report", json.RawMessage(`{"kind":"done","text":"Finished"}`), time.Now())
		reported <- err
	}()
	<-ready
	timer := time.NewTimer(50 * time.Millisecond)
	defer timer.Stop()
	select {
	case err := <-reported:
		t.Fatalf("completion ran through the in-flight retry: %v", err)
	case <-timer.C:
	}
	during, err := st.SessionTreeGet(ctx, "box", n.SessionID)
	if err != nil || during == nil || during.State != proto.SessionTreeStateRetrying {
		t.Fatalf("completion changed the retry claim at dispatch: %+v, %v", during, err)
	}
	close(release)
	if !<-retried {
		t.Fatal("retry did not finish")
	}
	if err := <-reported; err != nil {
		t.Fatalf("completion was lost after dispatch: %v", err)
	}
	after, err := st.SessionTreeGet(ctx, "box", n.SessionID)
	if err != nil || after == nil || after.State != proto.SessionTreeStateCompleted {
		t.Fatalf("completion did not settle after dispatch: %+v, %v", after, err)
	}
}

func TestSessionTreeOlderNodeRecoversLegacyStopAndResumeClaim(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := t.Context()
	n := sleepingTreeChild(t, s, true)
	f.treeLifecycle = false
	f.sessions["box"] = []proto.Session{{MachineID: "box", SessionID: n.ResumeHandle, Status: proto.StatusOffline}}
	f.answerNode(assistantwire.DeviceSessionTreeProcess, func(string, json.RawMessage) (any, error) {
		t.Fatal("older node received a lifecycle probe")
		return nil, nil
	})
	f.answerNode(DeviceSessionStart, func(string, json.RawMessage) (any, error) {
		return map[string]any{"session": proto.Session{SessionID: n.ResumeHandle}}, nil
	})
	current, err := s.SessionTreeResume(ctx, proto.SessionTreeResumeRequest{Machine: "box", Session: n.SessionID})
	if err != nil || current.Hibernating || current.Hibernated || current.ResumeHandle != n.ResumeHandle {
		t.Fatalf("older node could not resume its confirmed sleeper: %+v, %v", current, err)
	}

	yes := true
	current, err = s.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: "box", Session: n.SessionID, Hibernated: &yes,
	}, current.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	op := assistantwire.SessionTreeLaunchOperation{
		OperationID: "tree-old-resume", MachineID: "box", SessionID: wireids.SessionID(n.SessionID),
		Target: wireids.SessionID(n.ResumeHandle), Resume: true, Phase: assistantwire.SessionTreeLaunchDispatched,
	}
	res := assistantwire.SessionTreeLaunchReservation{
		OperationID: op.OperationID, Target: op.Target, Resume: true,
	}
	if _, err := s.sessionTreeStore().SessionTreeClaimResume(ctx, current, 3, res); err != nil {
		t.Fatal(err)
	}
	f.answerNode(proto.MethodStartStatus, func(string, json.RawMessage) (any, error) {
		return proto.StartStatus{State: proto.StartStatusUnknown}, nil
	})
	op.CreatedAt = time.Now().Add(-3 * agentStartTimeout)
	s.hierarchy().ReconcileLaunch(ctx, op)
	currentRow, _ := s.sessionTreeStore().SessionTreeGet(ctx, "box", n.SessionID)
	if currentRow == nil || !currentRow.Hibernated || currentRow.Hibernating {
		t.Fatalf("older node left a confirmed stopped session fenced: %+v", currentRow)
	}
}

func TestSessionTreeCodexAttachmentMovesStoredHandleAndBrief(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := t.Context()
	root := newTreeReviewRoot(t, s, 2)
	waiting := "codex-wait-child"
	f.answerNode(DeviceSessionStart, func(string, json.RawMessage) (any, error) {
		return map[string]any{"session": proto.Session{SessionID: waiting}}, nil
	})
	n, err := s.SessionTreeSpawnChild(ctx, treeReviewSpawn(root, "child"))
	if err != nil {
		t.Fatal(err)
	}
	live := proto.Session{SessionID: "actual-thread", Status: proto.StatusWorking}
	live.SetAliases([]string{waiting})
	s.treeHibernate().ReconcilePublications(ctx, DeviceSessions{MachineID: "box", Sessions: []proto.Session{live}})
	current, err := s.sessionTreeStore().SessionTreeGet(ctx, "box", n.SessionID)
	if err != nil || current == nil || current.ResumeHandle != live.SessionID {
		t.Fatalf("attached thread was not persisted: %+v, %v", current, err)
	}
	if _, ok := s.SessionTreePendingBrief("box", waiting); ok {
		t.Fatal("brief still targets the waiting row")
	}
	if brief, ok := s.SessionTreePendingBrief("box", live.SessionID); !ok || brief == "" {
		t.Fatal("brief was lost during attachment")
	}
	resolved, err := s.hierarchy().FindNode(ctx, "box", live.SessionID)
	if err != nil || resolved == nil || resolved.SessionID != n.SessionID {
		t.Fatalf("new thread does not resolve for a report: %+v, %v", resolved, err)
	}
}

func TestSessionTreeHandoverFencesReparentAndRegularResume(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := t.Context()
	root := newTreeReviewRoot(t, s, 3)
	other, err := s.sessionTreeStore().SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "box", SessionID: "other"})
	if err != nil {
		t.Fatal(err)
	}
	var successor string
	f.answerNode(assistantwire.DeviceSessionTreeStop, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			Fence string `json:"tree_handover_fence"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || p.Fence == "" {
			t.Fatalf("missing node resume fence: %s, %v", raw, err)
		}
		return map[string]bool{"stopped": false}, nil
	})
	f.answerNode(DeviceSessionStart, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			Session string `json:"session_id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		successor = p.Session
		return nil, context.DeadlineExceeded
	})
	_, _ = s.SessionTreeCompleteHandover(ctx, proto.SessionTreeHandoverRequest{Machine: "box", Session: root.SessionID})
	if successor == "" {
		t.Fatal("handover never dispatched")
	}
	for _, id := range []string{root.SessionID, successor} {
		if _, err := s.SessionTreeReparent(ctx, proto.SessionTreeReparentRequest{
			MachineID: "box", SessionID: id, NewParentMachineID: "box", NewParentSessionID: other.SessionID,
		}); !errors.Is(err, sessiontree.ErrInvalidState) {
			t.Fatalf("reparenting pending endpoint %s returned %v", id, err)
		}
	}
	if _, err := s.AgentStartParams(ctx, AgentStartParams{
		MachineID: "box", Params: map[string]any{"resume_session_id": root.SessionID},
	}); err == nil {
		t.Fatal("ordinary Resume admitted the pending predecessor")
	}
}

func TestSessionTreeOlderNodeKeepsBriefOutOfRuntimeQueue(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	f.treeLifecycle = false
	root := newTreeReviewRoot(t, s, 2)
	n, err := s.SessionTreeSpawnChild(t.Context(), treeReviewSpawn(root, "desktop-child"))
	if err != nil {
		t.Fatal(err)
	}
	want := []proto.Session{{SessionID: n.ResumeHandle, Agent: "codex", Status: proto.StatusIdle}}
	if sent := s.DrainSessionTreeBriefs(t.Context(), "box", want); sent != 0 {
		t.Fatalf("queued %d startup briefs on an older desktop route", sent)
	}
	if _, found := s.SessionTreePendingBrief("box", n.ResumeHandle); !found {
		t.Fatal("startup brief was discarded")
	}
}

func TestSessionTreeEventsEndpointPaginatesWithCursor(t *testing.T) {
	s, _ := newSessionTreeTestService(t)
	ctx := t.Context()
	parentRef := proto.SessionEntityRef("box", "parent")
	childRef := proto.SessionEntityRef("box", "child")
	total := assistantwire.DefaultSessionTreeEventLimit + 5
	for i := range total {
		if err := s.sessionTreeStore().SessionTreeAddEvent(ctx, proto.SessionTreeEvent{
			EventKey:  fmt.Sprintf("ev-%d", i),
			Kind:      proto.SessionTreeEventReport,
			ParentRef: parentRef,
			NodeRef:   childRef,
			Text:      fmt.Sprintf("report %d", i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	type pageResp struct {
		Events      []proto.SessionTreeEvent `json:"events"`
		HasMore     bool                     `json:"has_more"`
		NextAfterID int64                    `json:"next_after_id"`
	}
	get := func(query string, wantStatus int) pageResp {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/tree/events"+query, nil)
		req.Header.Set(RoleHeader, roleFull)
		s.ServeHTTP(rec, req)
		if rec.Code != wantStatus {
			t.Fatalf("GET %s = %d (%s), want %d", query, rec.Code, rec.Body.String(), wantStatus)
		}
		var out pageResp
		if wantStatus == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}

	first := get("?parent_ref="+string(parentRef), http.StatusOK)
	if len(first.Events) != assistantwire.DefaultSessionTreeEventLimit || !first.HasMore || first.NextAfterID != int64(assistantwire.DefaultSessionTreeEventLimit) {
		t.Fatalf("default page = len %d has_more=%v next=%d", len(first.Events), first.HasMore, first.NextAfterID)
	}
	second := get(fmt.Sprintf("?parent_ref=%s&after_id=%d&limit=3", parentRef, first.NextAfterID), http.StatusOK)
	if len(second.Events) != 3 || !second.HasMore || second.Events[0].EventKey != fmt.Sprintf("ev-%d", assistantwire.DefaultSessionTreeEventLimit) {
		t.Fatalf("second page = %+v", second)
	}
	last := get(fmt.Sprintf("?parent_ref=%s&after_id=%d&limit=10", parentRef, second.NextAfterID), http.StatusOK)
	if len(last.Events) != 2 || last.HasMore || last.Events[1].EventKey != fmt.Sprintf("ev-%d", total-1) {
		t.Fatalf("last page = %+v", last)
	}
	get("?limit=0", http.StatusBadRequest)
	get("?after_id=-1", http.StatusBadRequest)
}

func TestSessionTreeRelocatedContinuationCancelsSuccessor(t *testing.T) {
	s, _ := newSessionTreeTestService(t)
	ctx := t.Context()
	st := s.sessionTreeStore()
	root := newTreeReviewRoot(t, s, 2)
	other, err := st.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "box", SessionID: "other"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := st.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: root.SessionID, MachineID: "box", SessionID: "child",
	})
	if err != nil {
		t.Fatal(err)
	}
	yes, artifact := true, "Handover notes"
	root, err = st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: "box", Session: root.SessionID, Hibernated: &yes, HandoverPending: &yes, HandoverArtifact: &artifact,
	}, root.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	res := assistantwire.SessionTreeLaunchReservation{OperationID: "handover-relocated", Target: "continuation", MachineCap: 3}
	next, err := st.SessionTreeContinueNode(ctx, "box", root.SessionID, root.UpdatedAt, res)
	if err != nil {
		t.Fatal(err)
	}
	op := assistantwire.SessionTreeLaunchOperation{
		OperationID: res.OperationID, MachineID: "box", SessionID: wireids.SessionID(next.SessionID), Target: res.Target,
	}
	if err := st.SessionTreeDispatchLaunch(ctx, op, next.UpdatedAt, next.Workspace); err != nil {
		t.Fatal(err)
	}
	// Simulate a provisional successor already moved by an older manager before the reparent fence existed.
	updateTestTreeNode(s, sessiontree.KeyOf(next), func(moved *proto.SessionTreeNode) {
		moved.ParentMachineID, moved.ParentSessionID = other.MachineID, other.SessionID
		moved.RootMachineID, moved.RootSessionID, moved.Depth = other.MachineID, other.SessionID, 1
	})

	op.Phase = assistantwire.SessionTreeLaunchDispatched
	final, err := st.SessionTreeFinishLaunch(ctx, op, "thread", "")
	if err != nil || final.State != proto.SessionTreeStateCanceled || final.RootSessionID != other.SessionID || final.PredecessorRef != "" {
		t.Fatalf("relocated successor = %+v, %v", final, err)
	}
	gotChild, err := st.SessionTreeGet(ctx, "box", child.SessionID)
	if err != nil || gotChild == nil || gotChild.ParentSessionID != root.SessionID || gotChild.RootSessionID != root.SessionID {
		t.Fatalf("handover corrupted predecessor child: %+v, %v", gotChild, err)
	}
	gotRoot, err := st.SessionTreeGet(ctx, "box", root.SessionID)
	if err != nil || gotRoot == nil || gotRoot.HandoverPending || gotRoot.SuccessorRef != "" || gotRoot.State.Terminal() {
		t.Fatalf("predecessor was not restored: %+v, %v", gotRoot, err)
	}
}

func TestSessionTreeLegacyCommittedHandoverRecoversReservedAndDispatched(t *testing.T) {
	setupLegacy := func(t *testing.T, dispatch bool) (*Service, *fakeHub, proto.SessionTreeNode, proto.SessionTreeNode, proto.SessionTreeNode, assistantwire.SessionTreeLaunchOperation) {
		t.Helper()
		s, f := newSessionTreeTestService(t)
		ctx := t.Context()
		st := s.sessionTreeStore()
		root := newTreeReviewRoot(t, s, 2)
		child, err := st.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
			ParentMachineID: "box", ParentSessionID: root.SessionID, MachineID: "box", SessionID: "child",
		})
		if err != nil {
			t.Fatal(err)
		}
		yes, artifact := true, "Legacy handover snapshot"
		root, err = st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
			Machine: "box", Session: root.SessionID, Hibernated: &yes, HandoverPending: &yes, HandoverArtifact: &artifact,
		}, root.UpdatedAt)
		if err != nil {
			t.Fatal(err)
		}
		res := assistantwire.SessionTreeLaunchReservation{
			OperationID: assistantwire.SessionTreeOperationID(sessiontree.OperationID("handover", "box", root.SessionID)),
			Target:      "legacy-cont", Brief: artifact, MachineCap: 3,
		}
		next, err := st.SessionTreeContinueNode(ctx, "box", root.SessionID, root.UpdatedAt, res)
		if err != nil {
			t.Fatal(err)
		}
		op := assistantwire.SessionTreeLaunchOperation{
			OperationID: res.OperationID, MachineID: "box", SessionID: wireids.SessionID(next.SessionID),
			Target: res.Target, Phase: assistantwire.SessionTreeLaunchReserved,
		}
		if dispatch {
			if err := st.SessionTreeDispatchLaunch(ctx, op, next.UpdatedAt, next.Workspace); err != nil {
				t.Fatal(err)
			}
			op.Phase = assistantwire.SessionTreeLaunchDispatched
		}
		// Convert to origin/core's pre-upgrade committed topology: old completed, HandoverPending cleared, children moved.
		updateTestTreeNode(s, sessiontree.KeyOf(root), func(oldRow *proto.SessionTreeNode) {
			oldRow.State, oldRow.Hibernated, oldRow.Hibernating, oldRow.HandoverPending = proto.SessionTreeStateCompleted, true, false, false
		})
		updateTestTreeNode(s, sessiontree.KeyOf(next), func(nextRow *proto.SessionTreeNode) {
			nextRow.RootSessionID = next.SessionID
		})
		updateTestTreeNode(s, sessiontree.KeyOf(child), func(childRow *proto.SessionTreeNode) {
			childRow.ParentSessionID, childRow.RootSessionID = next.SessionID, next.SessionID
		})
		return s, f, root, next, child, op
	}

	t.Run("reserved", func(t *testing.T) {
		s, f, root, next, child, _ := setupLegacy(t, false)
		f.answerNode(assistantwire.DeviceSessionTreeStop, func(string, json.RawMessage) (any, error) {
			return map[string]bool{"stopped": false}, nil
		})
		f.answerNode(DeviceSessionStart, func(string, json.RawMessage) (any, error) {
			return map[string]any{"session": proto.Session{SessionID: "cont-live"}}, nil
		})
		s.hierarchy().ReconcileLaunches(t.Context())
		got, err := s.sessionTreeStore().SessionTreeGet(t.Context(), "box", next.SessionID)
		if err != nil || got == nil || got.State != proto.SessionTreeStateActive || got.ResumeHandle != "cont-live" || got.PredecessorRef != root.EntityRef() {
			t.Fatalf("reserved legacy handover failed: %+v, %v", got, err)
		}
		if brief, ok := s.SessionTreePendingBrief("box", "cont-live"); !ok || brief != "Legacy handover snapshot" {
			t.Fatalf("handover brief missing: %q, ok=%v", brief, ok)
		}
		gotChild, _ := s.sessionTreeStore().SessionTreeGet(t.Context(), "box", child.SessionID)
		if gotChild == nil || gotChild.ParentSessionID != next.SessionID {
			t.Fatalf("child edge lost: %+v", gotChild)
		}
	})

	t.Run("dispatched_started", func(t *testing.T) {
		s, f, root, next, _, _ := setupLegacy(t, true)
		f.answerNode(proto.MethodStartStatus, func(string, json.RawMessage) (any, error) {
			return proto.StartStatus{State: proto.StartStatusStarted, SessionID: "cont-confirmed"}, nil
		})
		s.hierarchy().ReconcileLaunches(t.Context())
		got, err := s.sessionTreeStore().SessionTreeGet(t.Context(), "box", next.SessionID)
		if err != nil || got == nil || got.State != proto.SessionTreeStateActive || got.ResumeHandle != "cont-confirmed" || got.PredecessorRef != root.EntityRef() {
			t.Fatalf("dispatched confirmed legacy handover failed: %+v, %v", got, err)
		}
		if brief, ok := s.SessionTreePendingBrief("box", "cont-confirmed"); !ok || brief != "Legacy handover snapshot" {
			t.Fatalf("handover brief missing: %q, ok=%v", brief, ok)
		}
	})

	t.Run("dispatched_absent_replays", func(t *testing.T) {
		s, f, root, next, _, _ := setupLegacy(t, true)
		f.answerNode(assistantwire.DeviceSessionTreeStop, func(string, json.RawMessage) (any, error) {
			return map[string]bool{"stopped": false}, nil
		})
		f.answerNode(proto.MethodStartStatus, func(string, json.RawMessage) (any, error) {
			return proto.StartStatus{State: assistantwire.SessionTreeStartAbsent}, nil
		})
		starts := 0
		f.answerNode(DeviceSessionStart, func(string, json.RawMessage) (any, error) {
			starts++
			return map[string]any{"session": proto.Session{SessionID: "cont-replayed"}}, nil
		})
		s.hierarchy().ReconcileLaunches(t.Context())
		got, err := s.sessionTreeStore().SessionTreeGet(t.Context(), "box", next.SessionID)
		if err != nil || got == nil || starts != 1 || got.State != proto.SessionTreeStateActive || got.ResumeHandle != "cont-replayed" || got.PredecessorRef != root.EntityRef() {
			t.Fatalf("dispatched absent legacy handover failed: starts=%d got=%+v err=%v", starts, got, err)
		}
		if brief, ok := s.SessionTreePendingBrief("box", "cont-replayed"); !ok || brief != "Legacy handover snapshot" {
			t.Fatalf("handover brief missing after replay: %q, ok=%v", brief, ok)
		}
	})
}

func TestSessionTreeRetryAgentBusyPreservesRetryAndUsesRuntimeMachine(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := t.Context()
	st := s.sessionTreeStore()
	root := newTreeReviewRoot(t, s, 2)
	n, err := st.SessionTreeSpawnChild(ctx, treeReviewSpawn(root, "child"))
	if err != nil {
		t.Fatal(err)
	}
	// Put node on a different logical MachineID vs RuntimeMachine ("box") to verify RuntimeMachine is used.
	updateTestTreeNode(s, sessiontree.KeyOf(n), func(row *proto.SessionTreeNode) {
		row.RuntimeMachine = "box"
	})

	retry, due, attempt := proto.SessionTreeStateRetrying, time.Now().Add(-time.Second), 1
	n, err = st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: "box", Session: n.SessionID, State: &retry, RetryAfter: &due, RetryCount: &attempt,
	}, n.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	busyCalls := 0
	var dispatchedDevice string
	f.answerNode(assistantwire.DeviceSessionTreeIdleSend, func(dev string, _ json.RawMessage) (any, error) {
		dispatchedDevice = dev
		busyCalls++
		if busyCalls == 1 {
			return nil, &rpc.Error{Code: "agent_busy", Message: "session is busy"}
		}
		return map[string]bool{"ok": true}, nil
	})
	if s.treeRetry().DispatchRetry(ctx, n, 2) {
		t.Fatal("agent_busy unexpectedly reported retry dispatched")
	}
	if dispatchedDevice != "box" {
		t.Fatalf("retry dispatched to %q, want runtime machine box", dispatchedDevice)
	}
	afterBusy, _ := st.SessionTreeGet(ctx, "box", n.SessionID)
	if afterBusy == nil || afterBusy.State != proto.SessionTreeStateRetrying || afterBusy.RetryAfter.IsZero() || afterBusy.FinalFailureNotified {
		t.Fatalf("agent_busy finalized retry instead of deferring: %+v", afterBusy)
	}
	if evs := s.SessionTreeEvents(root.EntityRef(), n.EntityRef()); len(evs) != 0 {
		t.Fatalf("agent_busy emitted unexpected parent events: %+v", evs)
	}
	// Once idle, the preserved retry succeeds.
	if !s.treeRetry().DispatchRetry(ctx, *afterBusy, 2) {
		t.Fatal("preserved retry did not dispatch once idle")
	}
	afterOK, _ := st.SessionTreeGet(ctx, "box", n.SessionID)
	if afterOK == nil || afterOK.State != proto.SessionTreeStateActive || !afterOK.RetryAfter.IsZero() {
		t.Fatalf("retry did not transition to active: %+v", afterOK)
	}

	// Verify a logical node whose MachineID != RuntimeMachine dispatches retry to RuntimeMachine.
	projNode := proto.SessionTreeNode{
		MachineID: "logical", SessionID: "pn_retry_test", RootMachineID: "box", RootSessionID: root.SessionID,
		ParentMachineID: "box", ParentSessionID: root.SessionID, Depth: 1, Kind: proto.SessionTreeKindProject,
		State: proto.SessionTreeStateRetrying, ResumeHandle: "proj-handle", RuntimeMachine: "box",
		RetryCount: 1, RetryAfter: time.Now().Add(-time.Second), UpdatedAt: time.Now().UTC(),
	}
	putTestTreeNode(s, projNode)
	dispatchedDevice = ""
	if !s.treeRetry().DispatchRetry(ctx, projNode, 2) || dispatchedDevice != "box" {
		t.Fatalf("project node retry dispatched to %q, want runtime machine box", dispatchedDevice)
	}
}
