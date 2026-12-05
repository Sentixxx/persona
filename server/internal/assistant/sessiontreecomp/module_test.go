package sessiontreecomp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/sessiontreecomp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type stubHost struct {
	*platformtest.FakeBase
	hideCalls int
}

func (stubHost) HasHub() bool                                { return false }
func (stubHost) HasDevs() bool                               { return false }
func (stubHost) HasStoreFn() bool                            { return false }
func (stubHost) BroadcastSessionTreeChanged(context.Context) {}
func (stubHost) SessionTreeRuntimeSetting(context.Context) *proto.SessionTreeRuntimeConfig {
	return nil
}
func (stubHost) SaveSessionTreeRuntimeSetting(context.Context, proto.SessionTreeRuntimeConfig) error {
	return nil
}
func (stubHost) IsMainRootSession(context.Context, string, string) bool   { return false }
func (stubHost) ToolLanguage(context.Context) string                      { return "" }
func (stubHost) ToolCaller(context.Context) (string, string)              { return "", "" }
func (stubHost) Canonical(m string) string                                { return m }
func (stubHost) ReferenceMachine(m string) string                         { return m }
func (stubHost) PhysicalAliases(m string) []string                        { return []string{m} }
func (stubHost) ResolvePhysicalMachine(m string) (string, []string)       { return m, []string{m} }
func (stubHost) FleetMachineIDs() []string                                { return nil }
func (stubHost) DecoratedSessions(string) []proto.Session                 { return nil }
func (stubHost) DecoratedSession(string, string) (proto.Session, bool)    { return proto.Session{}, false }
func (stubHost) NodeSession(string, string) (proto.Session, bool)         { return proto.Session{}, false }
func (stubHost) NodeSessions(string) []proto.Session                      { return nil }
func (stubHost) FleetShownSessions() map[string][]proto.Session           { return nil }
func (stubHost) SyncFoldLink(proto.SessionTreeNode)                       {}
func (stubHost) EnsureSubagentsChecked(context.Context, string, []string) {}
func (stubHost) SubagentParentLinks([]sessiontree.NodeKey) map[sessiontree.NodeKey]sessiontree.NodeKey {
	return nil
}
func (stubHost) ExcludedByContextDirFilter(context.Context, string, proto.Session) bool { return false }
func (stubHost) ArchiveSessions(context.Context) ([]proto.Session, error)               { return nil, nil }
func (stubHost) DirectionMachines(context.Context) map[string]string                    { return nil }
func (stubHost) InitializeProjectTree(context.Context) error                            { return nil }
func (stubHost) ProjectTreeRoot(context.Context) (sessiontree.NodeKey, error) {
	return sessiontree.NodeKey{}, nil
}
func (stubHost) ProjectSessionNode(context.Context, string, string) (*proto.SessionTreeNode, error) {
	return nil, nil
}
func (stubHost) ProjectLiveSessions([]proto.Session, bool) []proto.Session     { return nil }
func (stubHost) KnownProjectSessions(context.Context) ([]proto.Session, error) { return nil, nil }
func (stubHost) RegisterObservedSession(context.Context, proto.Session, sessiontree.NodeKey) (bool, error) {
	return false, nil
}
func (stubHost) SessionWorkerSupervisors(context.Context, []sessiontree.NodeKey) (map[sessiontree.NodeKey]string, error) {
	return nil, nil
}
func (stubHost) ProjectManagerNodeKeys(context.Context) (map[string]sessiontree.NodeKey, error) {
	return nil, nil
}
func (stubHost) ReparentFiling(sessiontree.NodeKey, sessiontree.NodeKey) (proto.SessionTreeNode, error) {
	return proto.SessionTreeNode{}, nil
}
func (stubHost) ResumeProjectManager(context.Context, proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	return proto.SessionTreeNode{}, nil
}
func (stubHost) DeliverProjectReport(context.Context, proto.SessionTreeNode, proto.SessionTreeEvent, string) bool {
	return false
}
func (stubHost) RoutedPoolForWork(context.Context, string, string, string) string { return "" }
func (h *stubHost) WithHideSessionTreeProjects(ctx context.Context) context.Context {
	h.hideCalls++
	return ctx
}
func (stubHost) SessionTreeProjects(context.Context, []proto.SessionTreeNode, []proto.Session) map[sessiontree.NodeKey]proto.SessionTreeProject {
	return nil
}
func (stubHost) SessionTreeVisibleInputs(_ context.Context, nodes []proto.SessionTreeNode, live []proto.Session) ([]proto.SessionTreeNode, []proto.Session) {
	return nodes, live
}
func (stubHost) SessionTreeVisibleAncestors(ancestors []proto.SessionTreeNode, _ sessiontree.NodeKey) []proto.SessionTreeNode {
	return ancestors
}
func (stubHost) IsLeader(context.Context, string) bool { return false }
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
func (stubHost) IsNoTerminalStopError(error) bool                       { return false }
func (stubHost) LocalTabName(string) string                             { return "" }
func (stubHost) LatestTurnError(proto.Session) (string, string, string) { return "", "", "" }
func (stubHost) RuntimeSessionBusy(proto.Session) bool                  { return false }
func (stubHost) CheckTreeSpawnGuards(context.Context, string, string, string) error {
	return nil
}
func (stubHost) AllowUpReport(string, string, time.Time) (bool, int, int) { return true, 10, 5 }
func (stubHost) ResolveA2ARef(_ context.Context, m, s string) (string, string) {
	return m, s
}
func (stubHost) RecheckRoutedQuestions(context.Context, time.Time)                {}
func (stubHost) CompactRecoveryExtra(context.Context, string, string, int) string { return "" }
func (stubHost) CreateTodoForNode(context.Context, string, string, string) (string, error) {
	return "", nil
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

type seamPorts struct {
	mux    *http.ServeMux
	routes map[string]bool
	full   bool
}

func newSeamPorts(full bool) *seamPorts {
	return &seamPorts{mux: http.NewServeMux(), routes: map[string]bool{}, full: full}
}

func (p *seamPorts) Install(r seam.Route) { r.Accept(p) }
func (p *seamPorts) VisitRoute(pattern string, fn http.HandlerFunc) {
	p.routes[pattern] = true
	p.mux.HandleFunc(pattern, fn)
}
func (p *seamPorts) Full(*http.Request) bool                 { return p.full }
func (p *seamPorts) Write(w http.ResponseWriter, _, _ error) { w.WriteHeader(http.StatusBadRequest) }
func (p *seamPorts) Report(*http.Request, defect.Defect)     {}

func TestModuleRegistrationAndRoutes(t *testing.T) {
	host := &stubHost{FakeBase: platformtest.NewBase(t)}
	comp := sessiontreecomp.New(host)
	p := newSeamPorts(true)
	reg := seam.NewRegistry(p, p, p, p)
	reg.Register(sessiontreecomp.NewModule(comp))
	reg.Seal()

	wantRoutes := []string{
		"PUT /api/v1/sessions/tree/references",
		"GET /api/v1/sessions/tree",
		"PUT /api/v1/sessions/tree/config",
		"POST /api/v1/sessions/tree/reparent",
		"POST /api/v1/sessions/tree/roots",
		"POST /api/v1/sessions/tree/spawn",
		"POST /api/v1/sessions/tree/state",
		"POST /api/v1/sessions/tree/cancel",
		"POST /api/v1/sessions/tree/resume",
		"POST /api/v1/sessions/tree/handover",
		"GET /api/v1/sessions/tree/events",
		"GET /api/v1/sessions/tree/settings",
		"PUT /api/v1/sessions/tree/settings",
	}
	if len(p.routes) != len(wantRoutes) {
		t.Fatalf("registered %d routes, want %d", len(p.routes), len(wantRoutes))
	}
	for _, pat := range wantRoutes {
		if !p.routes[pat] {
			t.Errorf("missing route %q", pat)
		}
	}

	// Create a root via HTTP and list it.
	body, _ := json.Marshal(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1", Title: "Root"})
	rec := httptest.NewRecorder()
	p.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/tree/roots", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/sessions/tree/roots = %d: %s", rec.Code, rec.Body.String())
	}

	recGet := httptest.NewRecorder()
	p.mux.ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/tree?machine_id=box&session_id=root-1", nil))
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/sessions/tree = %d: %s", recGet.Code, recGet.Body.String())
	}

	// Read-only caller hides projects on GET and is denied on PUT /references.
	p.full = false
	recROGet := httptest.NewRecorder()
	p.mux.ServeHTTP(recROGet, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/tree", nil))
	if recROGet.Code != http.StatusOK || host.hideCalls != 1 {
		t.Fatalf("read-only GET /api/v1/sessions/tree = %d (hideCalls=%d)", recROGet.Code, host.hideCalls)
	}
	recRORef := httptest.NewRecorder()
	p.mux.ServeHTTP(recRORef, httptest.NewRequest(http.MethodPut, "/api/v1/sessions/tree/references", bytes.NewReader([]byte(`{}`))))
	if recRORef.Code != http.StatusForbidden {
		t.Fatalf("read-only PUT /api/v1/sessions/tree/references = %d, want 403", recRORef.Code)
	}
}

func TestFallbackTreeAndSettingsStandalone(t *testing.T) {
	host := &stubHost{FakeBase: platformtest.NewBase(t)}
	comp := sessiontreecomp.New(host)

	// FallbackTree mutates the same in-memory book seen by Store() and FallbackNodes().
	key := sessiontree.NodeKey{MachineID: "box", SessionID: "filed-1"}
	if err := comp.FallbackTree().WithLock(func(tx sessiontreecomp.FallbackTreeTx) error {
		tx.Ensure()
		tx.RegisterFilingNode(key, false)
		return nil
	}); err != nil {
		t.Fatalf("FallbackTree.WithLock: %v", err)
	}
	nodes, ok := comp.FallbackNodes()
	if !ok || len(nodes) != 1 || nodes[0].SessionID != "filed-1" {
		t.Fatalf("FallbackNodes = (%+v, %v), want 1 node filed-1", nodes, ok)
	}
	got, err := comp.Store().SessionTreeGet(context.Background(), "box", "filed-1")
	if err != nil || got == nil || got.SessionID != "filed-1" {
		t.Fatalf("Store().SessionTreeGet = (%+v, %v)", got, err)
	}

	// Runtime settings round-trip in standalone mode without hub/store.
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
	assertDefect("New(nil)", func() { sessiontreecomp.New(nil) })
	assertDefect("NewModule(nil)", func() { sessiontreecomp.NewModule(nil) })
	assertDefect("zero Module.Register", func() {
		p := newSeamPorts(true)
		seam.NewRegistry(p, p, p, p).Register(sessiontreecomp.Module{})
	})
}
