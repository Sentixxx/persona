package projects_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type stubHost struct {
	*platformtest.FakeBase
}

func (stubHost) HasHub() bool                                                   { return false }
func (stubHost) RunningContext() (context.Context, bool)                        { return nil, false }
func (stubHost) FallbackTree() projects.FallbackTree                            { return nil }
func (stubHost) FallbackSessionTreeNodes() ([]proto.SessionTreeNode, bool)      { return nil, false }
func (stubHost) SessionTreeStore() projects.SessionTreeStore                    { return stubTreeStore{} }
func (stubHost) WithSessionTreeLifecycle(fn func() error) error                 { return fn() }
func (stubHost) BroadcastSessionTreeChanged(context.Context)                    {}
func (stubHost) RegisterSessionTreeRows(context.Context, []proto.Session) error { return nil }
func (stubHost) ResolveSessionTreeNode(context.Context, string, ...string) (*proto.SessionTreeNode, error) {
	return nil, nil
}
func (stubHost) SessionTreeResume(context.Context, proto.SessionTreeResumeRequest) (proto.SessionTreeNode, error) {
	return proto.SessionTreeNode{}, nil
}
func (stubHost) SessionTreeRuntimeConfig(context.Context) proto.SessionTreeRuntimeConfig {
	return proto.SessionTreeRuntimeConfig{}
}
func (stubHost) SessionTreeDevice(context.Context, string) (assistantwire.Device, bool) {
	return assistantwire.Device{}, false
}
func (stubHost) SessionTreeLiveSession(context.Context, string, string) (proto.Session, bool) {
	return proto.Session{}, false
}
func (stubHost) SyncSessionTreeFoldLink(proto.SessionTreeNode) {}
func (stubHost) RecordSessionTreeEvent(_ context.Context, ev proto.SessionTreeEvent) proto.SessionTreeEvent {
	return ev
}
func (stubHost) CheckToolSessionReference(context.Context, string, string, sessiontree.ReferenceAction) error {
	return nil
}
func (stubHost) CheckTreeReportParent(context.Context, sessiontree.NodeKey, sessiontree.NodeKey) error {
	return nil
}
func (stubHost) ReferenceKey(m, s string) sessiontree.NodeKey {
	return sessiontree.NodeKey{MachineID: m, SessionID: s}
}
func (stubHost) LeadsProjectNode(context.Context, sessiontree.NodeKey, proto.SessionTreeNode) bool {
	return false
}
func (stubHost) RecordUserSessionMentions(context.Context, assistantwire.SessionMentionSubmission) error {
	return nil
}
func (stubHost) Settings(context.Context) projects.SettingsView { return projects.SettingsView{} }
func (stubHost) SettingsLastGood(context.Context) (projects.SettingsView, error) {
	return projects.SettingsView{}, nil
}
func (stubHost) SettingsChanged(context.Context)                                        {}
func (stubHost) SnapshotStale()                                                         {}
func (stubHost) Canonical(m string) string                                              { return m }
func (stubHost) PhysicalSameMachine(a, b string) bool                                   { return a == b }
func (stubHost) ResolvePhysicalMachine(m string) (string, []string)                     { return m, nil }
func (stubHost) MachineName(id string) string                                           { return id }
func (stubHost) HiddenAgentHome(context.Context, string) string                         { return "" }
func (stubHost) ExcludedByContextDirFilter(context.Context, string, proto.Session) bool { return false }
func (stubHost) ExcludedByContextDirFilterOn(context.Context, string, string, string, proto.Session) bool {
	return false
}
func (stubHost) FleetShownSessions() map[string][]proto.Session { return nil }
func (stubHost) FleetMachines() []projects.FleetMachineView     { return nil }
func (stubHost) FleetMachine(string) (projects.FleetMachineView, bool) {
	return projects.FleetMachineView{}, false
}
func (stubHost) IsFleetAssistantSession(string, proto.Session) bool    { return false }
func (stubHost) NodeSession(string, string) (proto.Session, bool)      { return proto.Session{}, false }
func (stubHost) NodeSessions(string) []proto.Session                   { return nil }
func (stubHost) DecoratedSession(string, string) (proto.Session, bool) { return proto.Session{}, false }
func (stubHost) SessionsMuted(context.Context, string) ([]proto.Session, map[string]bool, error) {
	return nil, nil, nil
}
func (stubHost) FirstMessage(context.Context, string, string) (string, bool)         { return "", false }
func (stubHost) ConversationTitles() map[string]string                               { return nil }
func (stubHost) EffectiveExecutionPools(context.Context) []proto.ExecutionPoolConfig { return nil }
func (stubHost) LookupEffectivePool(context.Context, string) (proto.ExecutionPoolConfig, bool) {
	return proto.ExecutionPoolConfig{}, false
}
func (stubHost) ResolveProjectPlacement(context.Context, string) (*proto.ProjectRoute, []string) {
	return nil, nil
}
func (stubHost) ResolveModel(context.Context, string) (assistantwire.ModelBinding, error) {
	return assistantwire.ModelBinding{}, nil
}
func (stubHost) ModelUsable(context.Context, assistantwire.ModelBinding) bool { return false }
func (stubHost) APIPoolClient(context.Context, string, string, string) (*ai.Client, ai.Config, string, bool) {
	return nil, ai.Config{}, "", false
}
func (stubHost) PurposeModelFor(string, string) *ai.Client { return nil }
func (stubHost) KBGet(context.Context) (*kb.Engine, error) { return nil, nil }
func (stubHost) DirectionSnapshot(context.Context, string) (projects.DirectionView, bool, error) {
	return projects.DirectionView{}, false, nil
}
func (stubHost) UniqueProjectLeaders(context.Context, map[string]bool) map[string]string { return nil }
func (stubHost) LeaderDirections(context.Context, []string) map[string]projects.LeaderDirectionView {
	return nil
}
func (stubHost) RegisterLeaderWithStore(ctx context.Context, _, _, _, _ string, persist func(context.Context, platform.Store, map[string]any) error) error {
	return persist(ctx, nil, nil)
}
func (stubHost) DirectionSessionFilings(context.Context) (map[[2]string]projects.DirectionFilingView, error) {
	return nil, nil
}
func (stubHost) WithLegacyDirectionFilingsLock(fn func() error) error { return fn() }
func (stubHost) ReadLegacyDirectionFilings(context.Context) (map[string]projects.LegacyDirectionFiling, error) {
	return nil, nil
}
func (stubHost) DirectionOriginRecords(context.Context) (map[string]projects.OriginRecord, error) {
	return nil, nil
}
func (stubHost) SessionInboxOrigin(context.Context, string, string, []string) (string, error) {
	return "", nil
}
func (stubHost) DirectionsSoon()                                                        {}
func (stubHost) LeaderNames(context.Context, []string) map[string]string                { return nil }
func (stubHost) LeaderPoolMachine(context.Context, assistantwire.LeaderSettings) string { return "" }
func (stubHost) LeaderSessionBacked(context.Context, string, string) bool               { return false }
func (stubHost) LeaderSessionGone(context.Context, string, string) bool                 { return false }
func (stubHost) ConfirmLeaderStart(context.Context, string, string) error               { return nil }
func (stubHost) StartLeaderConversation(context.Context, string, assistantwire.LeaderSettings, string, string, string, string, string) (proto.Session, any, error) {
	return proto.Session{}, nil, nil
}
func (stubHost) RecordLeaderSession(context.Context, string, proto.Session, any) error { return nil }
func (stubHost) MakeDirection(context.Context, string, string, string, string) (any, string, string, error) {
	return nil, "", "", nil
}
func (stubHost) SetCurrentDirectionNotes(context.Context, string, string) error { return nil }
func (stubHost) SetDirectionName(context.Context, string, string) error         { return nil }
func (stubHost) SaveLeaderSettings(context.Context, string, *assistantwire.LeaderSettings) error {
	return nil
}
func (stubHost) UnpinDirection(context.Context, string) (bool, error)    { return false, nil }
func (stubHost) HandBackSupervision(context.Context, string, string) int { return 0 }
func (stubHost) UnsortedLeader(context.Context) (*assistantwire.ProjectManager, *assistantwire.LeaderSettings, error) {
	return nil, nil, nil
}
func (stubHost) UpdateUnsortedLeader(http.ResponseWriter, *http.Request, *assistantwire.LeaderSettings) {
}
func (stubHost) OpenUnsortedLeader(http.ResponseWriter, *http.Request) {}
func (stubHost) NewLeaderStartFailedErr(string, string) error          { return nil }
func (stubHost) ClassifyLeaderOpenError(error) (int, assistantwire.ProjectManagerState, error, bool) {
	return 0, "", nil, false
}
func (stubHost) StartTimeout() time.Duration   { return time.Second }
func (stubHost) StartResultUnknown(error) bool { return false }
func (stubHost) SendUnknown(error) bool        { return false }
func (stubHost) TodosLoaded() bool             { return false }
func (stubHost) ProjectSessionTodos(context.Context, map[[2]string][]string) (map[sessiontree.NodeKey]string, error) {
	return nil, nil
}
func (stubHost) ProjectInboxTodo(context.Context, string, string) (string, error) { return "", nil }
func (stubHost) TodoSummary(context.Context, string, bool) (projects.TodoView, bool, error) {
	return projects.TodoView{}, false, nil
}
func (stubHost) MemoryTodoTexts() map[string][2]string { return nil }
func (stubHost) OpenSupervisedSessionTodo(context.Context, string, string) (string, string, bool) {
	return "", "", false
}
func (stubHost) TaskLinkStore() (db.TaskLinkStore, bool)         { return db.TaskLinkStore{}, false }
func (stubHost) RoutedTasks(context.Context) []projects.TaskView { return nil }
func (stubHost) ProjectInboxIDs() []string                       { return nil }
func (stubHost) ProjectInboxItem(context.Context, string) (*projects.InboxItemView, error) {
	return nil, nil
}
func (stubHost) ResolveReportTarget(context.Context, proto.SessionTreeNode, bool) (projects.ReportTargetView, error) {
	return projects.ReportTargetView{}, nil
}
func (stubHost) DeliverChildReportEvent(context.Context, sessiontree.NodeKey, proto.SessionTreeNode, proto.SessionTreeEventKind, string, string) (bool, error) {
	return false, nil
}
func (stubHost) SendAgentEventText(context.Context, string, string, string, string) error { return nil }
func (stubHost) RecheckRoutedQuestions(context.Context, time.Time)                        {}

type stubTreeStore struct{}

func (stubTreeStore) SessionTreeGet(context.Context, string, string) (*proto.SessionTreeNode, error) {
	return nil, nil
}
func (stubTreeStore) SessionTreeListAll(context.Context, int) ([]proto.SessionTreeNode, error) {
	return nil, nil
}
func (stubTreeStore) SessionTreeAddEvent(context.Context, proto.SessionTreeEvent) error { return nil }
func (stubTreeStore) SessionTreeObserveRegisteredSessions(context.Context, string, []string) error {
	return nil
}
func (stubTreeStore) SessionTreePatchRuntime(context.Context, proto.SessionTreeRuntimePatch, time.Time, ...proto.SessionTreeEvent) (proto.SessionTreeNode, error) {
	return proto.SessionTreeNode{}, nil
}
func (stubTreeStore) SessionTreeClaimResume(context.Context, proto.SessionTreeNode, int, ...assistantwire.SessionTreeLaunchReservation) (proto.SessionTreeNode, error) {
	return proto.SessionTreeNode{}, nil
}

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
	host := stubHost{FakeBase: platformtest.NewBase(t)}
	comp := projects.New(host)
	p := newSeamPorts(true)
	reg := seam.NewRegistry(p, p, p, p)
	reg.Register(projects.NewModule(comp))
	reg.Seal()

	wantRoutes := []string{
		assistantwire.RouteProjectList,
		assistantwire.RouteProjectCreate,
		assistantwire.RouteProjectGet,
		assistantwire.RouteProjectUpdate,
		assistantwire.RouteProjectArchive,
		assistantwire.RouteProjectMembers,
		assistantwire.RouteProjectUnsorted,
		assistantwire.RouteProjectAssignmentGet,
		assistantwire.RouteProjectAssign,
		assistantwire.RouteProjectMessage,
		assistantwire.RouteProjectManagerOpen,
		assistantwire.RouteProjectSortAll,
		assistantwire.RouteProjectSuggestionConfirm,
		assistantwire.RouteProjectSuggestionDismiss,
		assistantwire.RouteProjectRulesList,
		assistantwire.RouteProjectRulesCreate,
		assistantwire.RouteProjectRulesUpdate,
		assistantwire.RouteProjectRulesDelete,
		assistantwire.RouteProjectRulesOrder,
		assistantwire.RouteProjectRulesTest,
		assistantwire.RouteProjectRulesConflicts,
		"GET /api/v1/assistant/routing",
		"PUT /api/v1/assistant/routing",
		"POST /api/v1/assistant/routing/masters",
		"GET /api/v1/assistant/routing/sessions",
		"POST /api/v1/assistant/routing/triage",
	}
	if len(p.routes) != len(wantRoutes) {
		t.Fatalf("registered %d routes, want %d", len(p.routes), len(wantRoutes))
	}
	for _, pat := range wantRoutes {
		if !p.routes[pat] {
			t.Errorf("missing route %q", pat)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
	rec := httptest.NewRecorder()
	p.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/projects = %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Projects []assistantwire.ProjectRecord `json:"projects"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode projects list: %v", err)
	}
	if len(body.Projects) != 0 {
		t.Fatalf("expected empty project list, got %d", len(body.Projects))
	}

	p.full = false
	recRO := httptest.NewRecorder()
	p.mux.ServeHTTP(recRO, httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil))
	if recRO.Code != http.StatusForbidden {
		t.Fatalf("read-only GET /api/v1/projects = %d, want 403", recRO.Code)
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
	assertDefect("New(nil)", func() { projects.New(nil) })
	assertDefect("NewModule(nil)", func() { projects.NewModule(nil) })
	assertDefect("zero Module.Register", func() {
		p := newSeamPorts(true)
		seam.NewRegistry(p, p, p, p).Register(projects.Module{})
	})
}
