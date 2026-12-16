package hierarchy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/hierarchy"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type stubHost struct {
	*platformtest.FakeBase
	graph        *nodegraph.MemGraph
	agentSurface bool
	caller       sessiontree.NodeKey
}

func (h *stubHost) Graph() nodegraph.Port {
	if h.graph == nil {
		h.graph = nodegraph.NewMemGraph()
	}
	return h.graph
}

func (stubHost) HasRuntime() bool                            { return false }
func (stubHost) BroadcastSessionTreeChanged(context.Context) {}
func (stubHost) SessionTreeRuntimeSetting(context.Context) *proto.SessionTreeRuntimeConfig {
	return nil
}
func (stubHost) SaveSessionTreeRuntimeSetting(context.Context, proto.SessionTreeRuntimeConfig) error {
	return nil
}
func (h *stubHost) ToolCaller(context.Context) (string, string) {
	return h.caller.MachineID, h.caller.SessionID
}
func (h *stubHost) IsAgentToolSurface(context.Context) bool            { return h.agentSurface }
func (stubHost) ToolClock(context.Context) time.Time                   { return time.Time{} }
func (stubHost) Canonical(m string) string                             { return m }
func (stubHost) ReferenceMachine(m string) string                      { return m }
func (stubHost) PhysicalAliases(m string) []string                     { return []string{m} }
func (stubHost) ResolvePhysicalMachine(m string) (string, []string)    { return m, []string{m} }
func (stubHost) FleetMachineIDs() []string                             { return nil }
func (stubHost) DecoratedSessions(string) []proto.Session              { return nil }
func (stubHost) DecoratedSession(string, string) (proto.Session, bool) { return proto.Session{}, false }
func (stubHost) NodeSession(string, string) (proto.Session, bool)      { return proto.Session{}, false }
func (stubHost) FleetShownSessions() map[string][]proto.Session        { return nil }
func (stubHost) SyncFoldLink(proto.SessionTreeNode)                    {}
func (stubHost) ExcludedByContextDirFilter(context.Context, string, proto.Session) bool {
	return false
}
func (stubHost) LookupEffectivePool(context.Context, string) (proto.ExecutionPoolConfig, bool) {
	return proto.ExecutionPoolConfig{}, false
}
func (stubHost) ResolveExecutionPool(context.Context, proto.ExecutionPoolResolveRequest, i18n.Lang) (proto.ExecutionPoolResolveResult, error) {
	return proto.ExecutionPoolResolveResult{}, nil
}
func (stubHost) ApplyModel(context.Context, string, map[string]any) error { return nil }
func (stubHost) AgentStartedHost(context.Context, assistantwire.Device, map[string]any) error {
	return nil
}
func (stubHost) NewWorktreeOn(context.Context, string, string, string, string, bool) (string, string, error) {
	return "", "", nil
}
func (stubHost) LauncherScopeErr(context.Context, string, string) error { return nil }
func (stubHost) StartTimeout() time.Duration                            { return time.Second }
func (stubHost) StartResultUnknown(error) bool                          { return false }
func (stubHost) SendUnknown(error) bool                                 { return false }
func (stubHost) RefusedWith(error, string) bool                         { return false }
func (stubHost) LocalTabName(string) string                             { return "" }
func (stubHost) CheckTreeSpawnGuards(context.Context, string, string, string) error {
	return nil
}
func (stubHost) AllowUpReport(string, string, time.Time) (bool, int, int) { return true, 10, 5 }
func (stubHost) RecheckRoutedQuestions(context.Context, time.Time)        {}
func (stubHost) CheckSpawnParent(context.Context, string, string, string, string) (bool, error) {
	return false, nil
}
func (stubHost) CheckTreeReportParent(context.Context, sessiontree.NodeKey, sessiontree.NodeKey) error {
	return nil
}
func (stubHost) ReferenceError(context.Context, sessiontree.ReferenceDecision) error { return nil }
func (stubHost) ComputeWorktreeDiff(context.Context, proto.SessionTreeNode) (proto.SessionTreeDiffSummary, error) {
	return proto.SessionTreeDiffSummary{}, nil
}
func (stubHost) EnsureContinuationFence(context.Context, proto.SessionTreeNode) error { return nil }
func (stubHost) IsLegacyCommittedContinuation(context.Context, proto.SessionTreeNode) bool {
	return false
}
func (stubHost) DispatchContinuation(context.Context, assistantwire.Device, proto.SessionTreeNode, assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error) {
	return proto.SessionTreeNode{}, nil
}
func (stubHost) ContinuationStartParams(context.Context, assistantwire.Device, proto.SessionTreeNode, assistantwire.SessionTreeLaunchOperation) (json.RawMessage, error) {
	return nil, nil
}
func (stubHost) RecordSessionStarted(string, string, time.Time) {}
func (stubHost) CreateTodoForNode(context.Context, string, string, string) (string, error) {
	return "", nil
}
func (stubHost) UpdateNodeTodo(_ context.Context, _ string, write func() (proto.SessionTreeNode, error)) (proto.SessionTreeNode, error) {
	return write()
}
func (stubHost) BindNodeTodo(context.Context, proto.SessionTreeNode)          {}
func (stubHost) UnbindNodeTodo(context.Context, string, string, string)       {}
func (stubHost) SyncTodoFromNodeState(context.Context, proto.SessionTreeNode) {}
func (stubHost) IsTodoActivelySupervised(string) bool                         { return false }
func (stubHost) EmitTreeSuperviseSignal(context.Context, proto.SessionTreeNode, sessiontree.NodeKey, proto.SessionTreeEvent, string, string) {
}
func (stubHost) AppendReportFeed(context.Context, string, string, string, string, []string) error {
	return nil
}
func (stubHost) WakeFailureTargets(context.Context, proto.SessionTreeNode, string) {}

func TestModuleRegistrationRoutesAndConstraint(t *testing.T) {
	ctx := context.Background()
	g := nodegraph.NewMemGraph()
	host := &stubHost{FakeBase: platformtest.NewBase(t), graph: g}
	comp := hierarchy.New(host)
	p := platformtest.NewSeamPorts(true)
	reg := seam.NewRegistry(p, p, p, p)
	reg.Register(hierarchy.NewModule(comp))
	reg.Seal()
	reg.BindGraph(g)

	wantRoutes := []string{
		"GET /api/v1/sessions/tree",
		"PUT /api/v1/sessions/tree/config",
		"POST /api/v1/sessions/tree/reparent",
		"POST /api/v1/sessions/tree/roots",
		"POST /api/v1/sessions/tree/spawn",
		"POST /api/v1/sessions/tree/state",
		"POST /api/v1/sessions/tree/cancel",
		"GET /api/v1/sessions/tree/events",
		"GET /api/v1/sessions/tree/settings",
		"PUT /api/v1/sessions/tree/settings",
	}
	if len(p.Routes) != len(wantRoutes) {
		t.Fatalf("registered %d routes, want %d: %+v", len(p.Routes), len(wantRoutes), p.Routes)
	}
	for _, pat := range wantRoutes {
		if !p.Routes[pat] {
			t.Errorf("missing route %q", pat)
		}
	}

	body, _ := json.Marshal(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1", Title: "Root"})
	rec := httptest.NewRecorder()
	p.Mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/tree/roots", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/sessions/tree/roots = %d: %s", rec.Code, rec.Body.String())
	}

	recGet := httptest.NewRecorder()
	p.Mux.ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/tree?machine_id=box&session_id=root-1", nil))
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/sessions/tree = %d: %s", recGet.Code, recGet.Body.String())
	}

	// The sidebar's on-demand history section reads scope=dormant; an unknown scope stays a 400.
	recDormant := httptest.NewRecorder()
	p.Mux.ServeHTTP(recDormant, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/tree?scope=dormant&include_dormant=1&limit=200", nil))
	if recDormant.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/sessions/tree?scope=dormant = %d: %s", recDormant.Code, recDormant.Body.String())
	}
	var dormantList proto.SessionTreeListResponse
	if err := json.Unmarshal(recDormant.Body.Bytes(), &dormantList); err != nil || dormantList.Trees == nil {
		t.Fatalf("scope=dormant body = %s (err %v), want a trees array", recDormant.Body.String(), err)
	}
	recBad := httptest.NewRecorder()
	p.Mux.ServeHTTP(recBad, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/tree?scope=bogus", nil))
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("GET /api/v1/sessions/tree?scope=bogus = %d, want 400", recBad.Code)
	}

	// Verify agent-only tools refuse non-agent surface calls.
	for _, toolName := range []string{"tree_spawn", "tree_report"} {
		_, ok, err := reg.RunTool(ctx, toolName, json.RawMessage(`{}`))
		if !ok || err == nil {
			t.Fatalf("%s: ok=%v err=%v", toolName, ok, err)
		}
	}

	// ConnParent GraphConstraint rejects cycles and policy escalation.
	child, err := comp.SpawnChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box",
		ParentSessionID: "root-1",
		MachineID:       "box",
		SessionID:       "child-1",
		Title:           "Child",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = g.PutConnection(ctx, nodegraphwire.Connection{
		Src:    nodegraphwire.SessionNodeID("box", "root-1"),
		Dst:    nodegraphwire.SessionNodeID("box", child.SessionID),
		Kind:   nodegraphwire.ConnParent,
		Source: nodegraphwire.SourceUser,
	})
	if !errors.Is(err, sessiontree.ErrCycleDetected) {
		t.Fatalf("cycle PutConnection err = %v, want ErrCycleDetected", err)
	}

	// Policy escalation via direct PutConnection is rejected.
	escalated := child
	escalated.Policy.AllowOutbound = true
	_, _ = g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(escalated, false))
	_, err = g.PutConnection(ctx, nodegraphwire.Connection{
		Src:    nodegraphwire.SessionNodeID("box", child.SessionID),
		Dst:    nodegraphwire.SessionNodeID("box", "root-1"),
		Kind:   nodegraphwire.ConnParent,
		Source: nodegraphwire.SourceUser,
	})
	if !errors.Is(err, sessiontree.ErrPolicyEscalation) {
		t.Fatalf("policy escalation PutConnection err = %v, want ErrPolicyEscalation", err)
	}
}

func TestGraphStoreAndSettingsStandalone(t *testing.T) {
	g := nodegraph.NewMemGraph()
	base := platformtest.NewBase(t)
	base.SetStore(nil)
	host := &stubHost{FakeBase: base, graph: g}
	comp := hierarchy.New(host)

	node, err := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "filed-1"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.UpsertNode(context.Background(), nodegraph.GraphNodeFromSessionTreeNode(node, false)); err != nil {
		t.Fatal(err)
	}
	got, err := comp.Store().SessionTreeGet(context.Background(), "box", "filed-1")
	if err != nil || got == nil || got.SessionID != "filed-1" {
		t.Fatalf("Store().SessionTreeGet = (%+v, %v)", got, err)
	}

	updated, err := comp.UpdateRuntimeConfig(context.Background(), proto.SessionTreeRuntimeConfig{
		MaxLiveChildrenPerMachine: 4,
	})
	if err != nil || updated.MaxLiveChildrenPerMachine != 4 {
		t.Fatalf("UpdateRuntimeConfig = (%+v, %v)", updated, err)
	}
	if cfg := comp.RuntimeConfig(context.Background()); cfg.MaxLiveChildrenPerMachine != 4 {
		t.Fatalf("RuntimeConfig = %+v, want MaxLiveChildrenPerMachine=4", cfg)
	}
}

func TestWorkspaceEdgeMaterializationAndCanAuthorization(t *testing.T) {
	ctx := t.Context()
	g := nodegraph.NewMemGraph()
	host := &stubHost{FakeBase: platformtest.NewBase(t), graph: g}
	comp := hierarchy.New(host)

	root, err := comp.UpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "box",
		SessionID: "root-ws",
		Title:     "Root",
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/repo", BaseCWD: "/repo"},
		Policy:    &proto.SessionTreePolicy{AllowWrite: true, MaxDepth: 3},
	})
	if err != nil {
		t.Fatal(err)
	}
	childRW, err := comp.SpawnChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: root.MachineID,
		ParentSessionID: root.SessionID,
		MachineID:       "box",
		SessionID:       "child-rw",
		Title:           "Writer",
		Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Path: "/repo/.wt/child-rw", BaseCWD: "/repo"},
		Policy:          &proto.SessionTreePolicy{AllowWrite: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	childRO, err := comp.SpawnChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: root.MachineID,
		ParentSessionID: root.SessionID,
		MachineID:       "box",
		SessionID:       "child-ro",
		Title:           "Reader",
		Policy:          &proto.SessionTreePolicy{AllowWrite: false},
	})
	if err != nil {
		t.Fatal(err)
	}

	wsConns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnWorkspace})
	if err != nil || len(wsConns) != 3 {
		t.Fatalf("ConnWorkspace count = %d, err = %v", len(wsConns), err)
	}
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", childRW.SessionID), nodegraphwire.WorktreeNodeID("box", "/repo/.wt/child-rw"), nodegraphwire.ActionWorkspaceWrite); err != nil || !dec.Allowed {
		t.Fatalf("Can(child-rw ActionWorkspaceWrite) = (%+v, %v), want Allowed=true", dec, err)
	}
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", childRO.SessionID), nodegraphwire.WorktreeNodeID("box", "/repo"), nodegraphwire.ActionWorkspaceWrite); err != nil || dec.Allowed {
		t.Fatalf("Can(child-ro ActionWorkspaceWrite) = (%+v, %v), want Allowed=false", dec, err)
	}

	// VerifiedWorktree refuses forged child whose ancestor revoked AllowWrite.
	rootNoWrite := root
	rootNoWrite.Policy.AllowWrite = false
	_, _ = g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(rootNoWrite, false))
	forged := childRO
	forged.Policy.AllowWrite = true
	forged.Workspace = proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Path: "/repo/.wt/forged", BaseCWD: "/repo"}
	_, _ = g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(forged, false))
	if _, err := comp.VerifiedWorktree(ctx, forged); !errors.Is(err, sessiontree.ErrPolicyEscalation) {
		t.Fatalf("VerifiedWorktree(forged) = %v, want ErrPolicyEscalation", err)
	}
}

func TestModuleDefectsOnZeroOrNil(t *testing.T) {
	assertDefect := func(name string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Errorf("%s: expected defect panic", name)
				return
			}
			if _, ok := r.(defect.Defect); !ok {
				t.Errorf("%s: panic was %T, want defect.Defect", name, r)
			}
		}()
		fn()
	}
	assertDefect("New(nil)", func() { hierarchy.New(nil) })
	assertDefect("NewModule(nil)", func() { hierarchy.NewModule(nil) })
	assertDefect("zero Module.Register", func() {
		p := platformtest.NewSeamPorts(true)
		seam.NewRegistry(p, p, p, p).Register(hierarchy.Module{})
	})
}
