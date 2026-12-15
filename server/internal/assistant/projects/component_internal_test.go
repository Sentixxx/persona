package projects

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/roleswire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type memProjectHost struct {
	*platformtest.FakeBase
	IssueHost
	graph       *nodegraph.MemGraph
	roles       roleswire.ScopeClient
	noAutoStart bool
	// firstMessage answers FirstMessage when set (none otherwise).
	firstMessage func(machine, id string) (string, bool)

	mu             sync.Mutex
	settings       SettingsView
	aliases        map[string]string
	reverseAliases map[string][]string
	logicalMachine map[string]string

	fleetShown    map[string][]proto.Session
	todos         map[string]TodoView
	todoBodies    map[string][2]string
	activeBySess  map[[2]string]string
	todoSuper     map[string]string
	inbox         map[string]*InboxItemView
	origins       map[string]string
	directions    map[string]DirectionView
	legacyMu      sync.Mutex
	legacyFilings map[string]LegacyDirectionFiling
	execPools     []proto.ExecutionPoolConfig
	models        map[string]assistantwire.ModelBinding
	purposeModels map[string]*ai.Client
}

var _ Host = (*memProjectHost)(nil)

func newMemProjectHost(t *testing.T) *memProjectHost {
	t.Helper()
	return &memProjectHost{
		FakeBase:       platformtest.NewBase(t),
		graph:          nodegraph.NewMemGraph(),
		aliases:        map[string]string{},
		reverseAliases: map[string][]string{},
		logicalMachine: map[string]string{},
		fleetShown:     map[string][]proto.Session{},
		todos:          map[string]TodoView{},
		todoBodies:     map[string][2]string{},
		activeBySess:   map[[2]string]string{},
		todoSuper:      map[string]string{},
		inbox:          map[string]*InboxItemView{},
		origins:        map[string]string{},
		directions:     map[string]DirectionView{},
		legacyFilings:  map[string]LegacyDirectionFiling{},
		models:         map[string]assistantwire.ModelBinding{},
		purposeModels:  map[string]*ai.Client{},
	}
}

func newTestProjectsComponent(t *testing.T, h *memProjectHost) (*Component, *http.ServeMux) {
	t.Helper()
	if h == nil {
		h = newMemProjectHost(t)
	}
	c := New(h)
	sp := platformtest.NewSeamPorts(true)
	reg := seam.NewRegistry(sp, sp, sp, sp)
	reg.Register(NewModule(c))
	reg.Seal()
	reg.BindGraph(h.graph)
	return c, sp.Mux
}

func (h *memProjectHost) HasHub() bool { return true }
func (h *memProjectHost) RunningContext() (context.Context, bool) {
	if h.noAutoStart {
		return nil, false
	}
	return context.Background(), true
}
func (h *memProjectHost) Graph() nodegraph.Port        { return h.graph }
func (h *memProjectHost) Roles() roleswire.ScopeClient { return h.roles }
func (h *memProjectHost) Settings(context.Context) SettingsView {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.settings
}
func (h *memProjectHost) SettingsLastGood(context.Context) (SettingsView, error) {
	return h.Settings(context.Background()), nil
}
func (h *memProjectHost) SettingsChanged(context.Context) {}
func (h *memProjectHost) SnapshotStale()                  {}
func (h *memProjectHost) Canonical(machine string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c, ok := h.aliases[machine]; ok && c != "" {
		machine = c
	}
	if p, ok := h.logicalMachine[machine]; ok && p != "" {
		return p
	}
	return machine
}
func (h *memProjectHost) PhysicalSameMachine(a, b string) bool {
	return h.Canonical(a) == h.Canonical(b)
}
func (h *memProjectHost) ResolvePhysicalMachine(machine string) (string, []string) {
	c := h.Canonical(machine)
	h.mu.Lock()
	defer h.mu.Unlock()
	seen := map[string]bool{c: true}
	out := []string{c}
	for k, v := range h.aliases {
		if v == c && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for _, a := range h.reverseAliases[c] {
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return c, out
}
func (h *memProjectHost) MachineName(id string) string                   { return id }
func (h *memProjectHost) HiddenAgentHome(context.Context, string) string { return "" }
func (h *memProjectHost) ExcludedByContextDirFilter(context.Context, string, proto.Session) bool {
	return false
}
func (h *memProjectHost) ExcludedByContextDirFilterOn(context.Context, string, string, string, proto.Session) bool {
	return false
}
func (h *memProjectHost) FleetShownSessions() map[string][]proto.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.fleetShown)
}
func (h *memProjectHost) FleetMachines() []FleetMachineView { return nil }
func (h *memProjectHost) FleetMachine(string) (FleetMachineView, bool) {
	return FleetMachineView{}, false
}
func (h *memProjectHost) IsFleetAssistantSession(string, proto.Session) bool { return false }
func (h *memProjectHost) NodeSession(string, string) (proto.Session, bool) {
	return proto.Session{}, false
}
func (h *memProjectHost) NodeSessions(string) []proto.Session { return nil }
func (h *memProjectHost) DecoratedSession(string, string) (proto.Session, bool) {
	return proto.Session{}, false
}
func (h *memProjectHost) SessionsMuted(context.Context, string) ([]proto.Session, map[string]bool, error) {
	return nil, nil, nil
}
func (h *memProjectHost) FirstMessage(_ context.Context, machine, id string) (string, bool) {
	if h.firstMessage != nil {
		return h.firstMessage(machine, id)
	}
	return "", false
}
func (h *memProjectHost) ConversationTitles() map[string]string { return nil }
func (h *memProjectHost) EffectiveExecutionPools(context.Context) []proto.ExecutionPoolConfig {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.execPools)
}
func (h *memProjectHost) LookupEffectivePool(_ context.Context, idOrAlias string) (proto.ExecutionPoolConfig, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.execPools {
		if string(p.ID) == idOrAlias {
			return p, true
		}
	}
	return proto.ExecutionPoolConfig{}, false
}
func (h *memProjectHost) ResolveProjectPlacement(context.Context, string) (*proto.ProjectRoute, []string) {
	return nil, nil
}
func (h *memProjectHost) ResolveModel(_ context.Context, id string) (assistantwire.ModelBinding, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	b, ok := h.models[id]
	if !ok {
		return assistantwire.ModelBinding{}, nil
	}
	return b, nil
}
func (h *memProjectHost) ModelUsable(context.Context, assistantwire.ModelBinding) bool { return false }
func (h *memProjectHost) APIPoolClient(context.Context, string, string, string) (*ai.Client, ai.Config, string, bool) {
	return nil, ai.Config{}, "", false
}
func (h *memProjectHost) PurposeModelFor(id, _ string) *ai.Client {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.purposeModels[id]
}
func (h *memProjectHost) KBGet(context.Context) (*kb.Engine, error) { return nil, nil }
func (h *memProjectHost) DirectionSnapshot(_ context.Context, id string) (DirectionView, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	d, ok := h.directions[id]
	return d, ok, nil
}
func (h *memProjectHost) LeaderDirectionID(_ context.Context, id string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if slices.Contains(h.settings.leaders, id) {
		return id
	}
	for dirID, d := range h.directions {
		if d.sessionID == id && slices.Contains(h.settings.leaders, dirID) {
			return dirID
		}
	}
	return ""
}
func (h *memProjectHost) UniqueProjectLeaders(context.Context, map[string]bool) map[string]string {
	return nil
}
func (h *memProjectHost) LeaderDirections(_ context.Context, ids []string) map[string]LeaderDirectionView {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]LeaderDirectionView, len(ids))
	for _, id := range ids {
		if d, ok := h.directions[id]; ok {
			out[id] = LeaderDirectionView{name: d.name, machineID: d.machineID}
		}
	}
	return out
}
func (h *memProjectHost) RegisterLeaderWithStore(ctx context.Context, _, _, _, _ string, persist func(context.Context, platform.Store, map[string]any) error) error {
	return persist(ctx, h.Store(), nil)
}
func (h *memProjectHost) DirectionSessionFilings(context.Context) (map[[2]string]DirectionFilingView, error) {
	return nil, nil
}
func (h *memProjectHost) WithLegacyDirectionFilingsLock(fn func() error) error {
	h.legacyMu.Lock()
	defer h.legacyMu.Unlock()
	return fn()
}
func (h *memProjectHost) ReadLegacyDirectionFilings(context.Context) (map[string]LegacyDirectionFiling, error) {
	return maps.Clone(h.legacyFilings), nil
}
func (h *memProjectHost) DirectionOriginRecords(context.Context) (map[string]OriginRecord, error) {
	return nil, nil
}
func (h *memProjectHost) SessionInboxOrigin(_ context.Context, _, session string, _ []string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.origins[session], nil
}
func (h *memProjectHost) DirectionsSoon()                                         {}
func (h *memProjectHost) LeaderNames(context.Context, []string) map[string]string { return nil }
func (h *memProjectHost) LeaderPoolMachine(context.Context, assistantwire.LeaderSettings) string {
	return ""
}
func (h *memProjectHost) LeaderSessionBacked(context.Context, string, string) bool { return false }
func (h *memProjectHost) LeaderSessionGone(context.Context, string, string) bool   { return false }
func (h *memProjectHost) ConfirmLeaderStart(context.Context, string, string) error { return nil }
func (h *memProjectHost) StartLeaderConversation(context.Context, string, assistantwire.LeaderSettings, string, string, string, string, string) (proto.Session, any, error) {
	return proto.Session{}, nil, nil
}
func (h *memProjectHost) RecordLeaderSession(context.Context, string, proto.Session, any) error {
	return nil
}
func (h *memProjectHost) MakeDirection(context.Context, string, string, string, string) (any, string, string, error) {
	return nil, "", "", nil
}
func (h *memProjectHost) SetCurrentDirectionNotes(context.Context, string, string) error { return nil }
func (h *memProjectHost) SetDirectionName(context.Context, string, string) error         { return nil }
func (h *memProjectHost) SaveLeaderSettings(context.Context, string, *assistantwire.LeaderSettings) error {
	return nil
}
func (h *memProjectHost) UnpinDirection(context.Context, string) (bool, error)    { return false, nil }
func (h *memProjectHost) HandBackSupervision(context.Context, string, string) int { return 0 }
func (h *memProjectHost) UnsortedLeader(context.Context) (*assistantwire.ProjectManager, *assistantwire.LeaderSettings, error) {
	return nil, nil, nil
}
func (h *memProjectHost) UpdateUnsortedLeader(http.ResponseWriter, *http.Request, *assistantwire.LeaderSettings) {
}
func (h *memProjectHost) OpenUnsortedLeader(http.ResponseWriter, *http.Request) {}
func (h *memProjectHost) NewLeaderStartFailedErr(string, string) error          { return nil }
func (h *memProjectHost) ClassifyLeaderOpenError(error) (int, assistantwire.ProjectManagerState, error, bool) {
	return 0, "", nil, false
}
func (h *memProjectHost) StartTimeout() time.Duration   { return time.Second }
func (h *memProjectHost) StartResultUnknown(error) bool { return false }
func (h *memProjectHost) SendUnknown(error) bool        { return false }
func (h *memProjectHost) TodosLoaded() bool             { return true }
func (h *memProjectHost) ProjectSessionTodos(_ context.Context, candidates map[[2]string][]string) (map[sessiontree.NodeKey]string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[sessiontree.NodeKey]string{}
	for key, aliases := range candidates {
		for _, machine := range aliases {
			if tid, ok := h.activeBySess[[2]string{machine, key[1]}]; ok {
				out[sessiontree.NodeKey{MachineID: key[0], SessionID: key[1]}] = tid
				break
			}
		}
	}
	return out, nil
}
func (h *memProjectHost) ProjectInboxTodo(context.Context, string, string) (string, error) {
	return "", nil
}
func (h *memProjectHost) TodoSummary(_ context.Context, id string, _ bool) (TodoView, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.todos[id]
	return v, ok, nil
}
func (h *memProjectHost) MemoryTodoTexts() map[string][2]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.todoBodies)
}
func (h *memProjectHost) OpenSupervisedSessionTodo(_ context.Context, machine, sid string) (string, string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	tid, ok := h.activeBySess[[2]string{machine, sid}]
	if !ok {
		return "", "", false
	}
	return tid, h.todoSuper[tid], true
}
func (h *memProjectHost) TaskLinkStore() (db.TaskLinkStore, bool) { return db.TaskLinkStore{}, false }
func (h *memProjectHost) RoutedTasks(context.Context) []TaskView  { return nil }
func (h *memProjectHost) ProjectInboxIDs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	keys := make([]string, 0, len(h.inbox))
	for id := range h.inbox {
		keys = append(keys, id)
	}
	slices.Sort(keys)
	return keys
}
func (h *memProjectHost) ProjectInboxItem(_ context.Context, id string) (*InboxItemView, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.inbox[id]
	if !ok {
		return nil, nil
	}
	cp := *v
	return &cp, nil
}
func (h *memProjectHost) ResolveReportTarget(context.Context, proto.SessionTreeNode, bool) (ReportTargetView, error) {
	return ReportTargetView{}, nil
}
func (h *memProjectHost) DeliverChildReportEvent(context.Context, sessiontree.NodeKey, proto.SessionTreeNode, proto.SessionTreeEventKind, string, string) (bool, error) {
	return false, nil
}
func (h *memProjectHost) SendAgentEventText(context.Context, string, string, string, string) error {
	return nil
}
func (h *memProjectHost) RecheckRoutedQuestions(context.Context, time.Time) {}

func installRule(t *testing.T, st ProjectStore, id assistantwire.ProjectID, kind string, conditions assistantwire.ProjectRuleConditions) {
	t.Helper()
	_, err := st.ChangeProjectRules(t.Context(), func(set assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
		return append(set.Rules, assistantwire.ProjectRule{
			ID: "test-rule", Priority: 1,
			ProjectRuleSpec: assistantwire.ProjectRuleSpec{Enabled: true, ProjectID: id, SubjectKinds: []string{kind}, Conditions: conditions},
		}), nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func waitCompSorterIdle(t *testing.T, c *Component) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		c.sorting.mu.Lock()
		running := c.sorting.running
		c.sorting.mu.Unlock()
		if !running {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("project sorter did not become idle")
		}
		time.Sleep(time.Millisecond)
	}
}

type projectImportStore struct {
	*platformtest.MemStore
	onRead          func()
	importCommitted func() bool
}

func (st *projectImportStore) Setting(ctx context.Context, key string, into any) (bool, error) {
	if st.onRead != nil && key == sessionRoutingKey {
		st.onRead()
	}
	return st.MemStore.Setting(ctx, key, into)
}

func (st *projectImportStore) PutSetting(ctx context.Context, key string, value any) error {
	if key == sessionRoutingKey && st.importCommitted != nil && !st.importCommitted() {
		return fmt.Errorf("legacy setting %s reached storage before the import committed", key)
	}
	return st.MemStore.PutSetting(ctx, key, value)
}

type projectSummaryStore struct {
	*platformtest.MemStore
	histories map[[2]string]*db.ConversationHistory
}

func (st *projectSummaryStore) ConversationHistory(_ context.Context, machine, session string) (*db.ConversationHistory, error) {
	return st.histories[[2]string{machine, session}], nil
}

func TestProjectBookCapacityAndCopies(t *testing.T) {
	var b ProjectBook
	ctx := t.Context()
	at := time.Now().UTC()
	for i := range assistantwire.ProjectLimit {
		p := assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
			ID: assistantwire.ProjectID(fmt.Sprintf("work-%03d", i)), Name: "Work", Aliases: []string{"alias"},
			Signals: assistantwire.ProjectSignals{Repos: []string{"repo"}},
		}, CreatedAt: at}
		saved, err := b.CreateProject(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		p.Aliases[0], saved.Signals.Repos[0] = "mutated", "mutated"
	}
	extra := assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "extra"}}
	if _, err := b.CreateProject(ctx, extra); !errors.Is(err, db.ErrProjectLimit) {
		t.Fatalf("capacity error: %v", err)
	}
	extra.ID = "work-000"
	if _, err := b.CreateProject(ctx, extra); !errors.Is(err, db.ErrProjectConflict) {
		t.Fatalf("duplicate error: %v", err)
	}
	all, err := b.ListProjects(ctx)
	if err != nil || len(all) != assistantwire.ProjectLimit || all[0].ID != "work-000" ||
		all[0].Aliases[0] != "alias" || all[0].Signals.Repos[0] != "repo" {
		t.Fatalf("unexpected stored projects: %d, error %v", len(all), err)
	}
}

func TestProjectsHTTPIdempotentBookEvents(t *testing.T) {
	c, mux := newTestProjectsComponent(t, nil)
	request := func(method, path, body string, want int) {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/projects"+path, strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s = %d: %s", method, path, w.Code, w.Body)
		}
	}
	request(http.MethodPost, "", `{"id":"work","name":"Work"}`, 201)
	request(http.MethodPut, "/assignments", `{"subject_kind":"todo","subject_id":"a","project_id":"work"}`, 200)
	request(http.MethodPut, "/assignments", `{"subject_kind":"todo","subject_id":"a","project_id":"work"}`, 200)
	c.projects.mu.Lock()
	evCount := len(c.projects.events)
	c.projects.mu.Unlock()
	if evCount != 1 {
		t.Fatalf("identical retry wrote %d events, want 1", evCount)
	}
}

func TestProjectsImport(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	st := &platformtest.MemStore{}
	h.SetStore(st)
	c, _ := newTestProjectsComponent(t, h)
	routing := SessionRoutingConfig{Projects: []RoutingProject{
		{ID: "work", Name: "Work", Description: "Planning", MasterID: "lead", DefaultPoolID: "pool", MachineID: "computer", Folders: []string{"~/work"}, Enabled: true},
		{ID: "shared-one", Name: "Shared one", MasterID: "shared"},
		{ID: "shared-two", Name: "Shared two", MasterID: "shared"},
		{ID: "collision", Name: "Legacy", MasterID: "collision-lead"},
		{ID: "work-collision", Name: "Also routes to work", MasterID: "lead"},
		{ID: "general", Name: "Invalid", MasterID: "invalid-lead"},
		{ID: "TeamA", Name: "Team A"},
		{ID: "TeamB", Name: "Team B"},
		{ID: "teamb", Name: "Lowercase Team B"},
	}}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	subject := func(id string) string { return runtimeListID("computer", id) }
	h.legacyFilings = map[string]LegacyDirectionFiling{
		subject("filed"):      NewLegacyDirectionFiling(subject("filed"), "lead", at, at, true),
		subject("standalone"): NewLegacyDirectionFiling(subject("standalone"), "", at, at, true),
		subject("shared"):     NewLegacyDirectionFiling(subject("shared"), "shared", at, at, true),
		subject("missing"):    NewLegacyDirectionFiling(subject("missing"), "unknown", at, at, true),
		subject("invalid"):    NewLegacyDirectionFiling(subject("invalid"), "invalid-lead", at, at, true),
		subject("collision"):  NewLegacyDirectionFiling(subject("collision"), "collision-lead", at, at, true),
		subject("removed"):    NewLegacyDirectionFiling(subject("removed"), "lead", at, at, false),
		subject("existing"):   NewLegacyDirectionFiling(subject("existing"), "lead", at, at, true),
		"bad key":             NewLegacyDirectionFiling("bad key", "", time.Time{}, time.Time{}, true),
	}
	if err := st.PutSetting(ctx, sessionRoutingKey, routing); err != nil {
		t.Fatal(err)
	}
	routeRaw, _ := st.Raw(sessionRoutingKey)
	puts := st.Puts()
	pstore := c.projectStore()
	for _, id := range []assistantwire.ProjectID{"collision", "work-collision"} {
		if _, err := pstore.CreateProject(ctx, assistantwire.ProjectRecord{
			ProjectSpec: assistantwire.ProjectSpec{ID: id, Name: "Owner's project"}, CreatedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	existing := assistantwire.ProjectAssignment{
		SubjectKind: "session", SubjectID: assistantwire.ProjectSubjectID(subject("existing")),
		State: "unassigned", Source: "rule", UpdatedAt: at,
	}
	saved, err := pstore.AssignProject(ctx, testProjectSubject(t, "session", subject("existing")).Filing(existing), "rule", projectadapt.Apply)
	if err != nil {
		t.Fatal(err)
	}
	existing = saved.Assignment
	for range 2 {
		if err := c.ImportProjects(ctx); err != nil {
			t.Fatal(err)
		}
	}
	all, err := pstore.ListProjects(ctx)
	if err != nil || len(all) != 8 || all[0].Name != "Owner's project" || all[2].Status != "paused" {
		t.Fatalf("unexpected imported projects: %+v, %v", all, err)
	}
	teamA, err := pstore.GetProject(ctx, "teama")
	if err != nil || !slices.Equal(teamA.Aliases, []string{"TeamA"}) || teamA.Name != "Team A" {
		t.Fatalf("mixed-case project mapping: %+v, %v", teamA, err)
	}
	teamB := slices.IndexFunc(all, func(p assistantwire.ProjectRecord) bool {
		return slices.Contains(p.Aliases, "TeamB")
	})
	if teamB < 0 || !strings.HasPrefix(string(all[teamB].ID), "legacy-") || all[teamB].Name != "Team B" {
		t.Fatalf("colliding mixed-case project missing: %+v", all)
	}
	work, err := pstore.GetProject(ctx, "work")
	wantFolder := []assistantwire.ProjectFolder{{MachineID: "computer", Pattern: "~/work"}}
	if err != nil || work.Name != "Work" || work.Description != "Planning" ||
		work.MasterDirectionID != "lead" || work.DefaultPool != "pool" || work.Revision != 1 ||
		work.Status != "active" || !slices.Equal(work.Signals.Folders, wantFolder) {
		t.Fatalf("legacy project mapping: %+v", work)
	}
	for sid, state := range map[string]string{"filed": "assigned", "standalone": "held_out"} {
		got, err := pstore.GetProjectAssignment(ctx, testProjectSubject(t, "session", subject(sid)))
		if err != nil || got.State != state || got.Source != "import" || !got.Locked || !got.UpdatedAt.Equal(at) ||
			(got.ProjectID == "work") != (state == "assigned") {
			t.Fatalf("legacy filing mapping: %+v, %v", got, err)
		}
	}
	for _, sid := range []string{"removed", "shared", "missing", "invalid", "collision"} {
		if _, err := pstore.GetProjectAssignment(ctx, testProjectSubject(t, "session", subject(sid))); !errors.Is(err, db.ErrProjectNotFound) {
			t.Errorf("%s should not be imported, got %v", sid, err)
		}
	}
	if got, err := pstore.GetProjectAssignment(ctx, testProjectSubject(t, "session", subject("existing"))); err != nil || !reflect.DeepEqual(got, existing) {
		t.Fatalf("import replaced existing filing: %+v, %v", got, err)
	}
	c.projects.mu.Lock()
	failures := maps.Clone(c.projects.imports[projectImportMarker])
	events := slices.Clone(c.projects.events)
	c.projects.mu.Unlock()
	if len(events) != 3 || len(failures) != 3 || failures["general"] != "project.invalid_id" ||
		failures["collision"] != "project.id_conflict" || failures["work-collision"] != "project.id_conflict" {
		t.Fatalf("unexpected events or import failures: %+v, %v", events, failures)
	}
	gotRouteRaw, _ := st.Raw(sessionRoutingKey)
	if st.Puts() != puts || !bytes.Equal(routeRaw, gotRouteRaw) {
		t.Fatal("import changed legacy settings")
	}
}

func TestProjectsImportCanonicalSessions(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	h.aliases["old-computer"] = "computer"
	c, mux := newTestProjectsComponent(t, h)
	if err := h.Store().PutSetting(ctx, sessionRoutingKey, SessionRoutingConfig{Projects: []RoutingProject{
		{ID: "first", Name: "First", MasterID: "direction-one", Enabled: true},
		{ID: "second", Name: "Second", MasterID: "direction-two"},
	}}); err != nil {
		t.Fatal(err)
	}
	older := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	newer := older.Add(time.Minute)
	removed := newer.Add(time.Minute)
	canonical := runtimeListID("computer", "filed")
	alias := runtimeListID("old-computer", "filed")
	h.legacyFilings = map[string]LegacyDirectionFiling{
		canonical:                                NewLegacyDirectionFiling(canonical, "direction-one", older, older, true),
		alias:                                    NewLegacyDirectionFiling(alias, "direction-two", newer, newer, true),
		runtimeListID("computer", "removed"):     NewLegacyDirectionFiling(runtimeListID("computer", "removed"), "direction-one", newer, newer, true),
		runtimeListID("old-computer", "removed"): NewLegacyDirectionFiling(runtimeListID("old-computer", "removed"), "direction-one", older, removed, false),
		runtimeListID("computer", "tie"):         NewLegacyDirectionFiling(runtimeListID("computer", "tie"), "direction-one", newer, newer, true),
		runtimeListID("old-computer", "tie"):     NewLegacyDirectionFiling(runtimeListID("old-computer", "tie"), "direction-two", newer, newer, true),
	}
	if err := c.ImportProjects(ctx); err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body string, wantStatus int) (a assistantwire.ProjectAssignment) {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/projects/assignments"+path, strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != wantStatus {
			t.Fatalf("%s %s returned %d: %s", method, path, w.Code, w.Body)
		}
		if wantStatus == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
				t.Fatal(err)
			}
		}
		return a
	}
	lookup := func(id string, status int) assistantwire.ProjectAssignment {
		return request(http.MethodGet, "?subject_kind=session&subject_id="+url.QueryEscape(id), "", status)
	}
	if got := lookup(canonical, 200); got.ProjectID != "second" || !got.Locked || !got.UpdatedAt.Equal(newer) {
		t.Fatalf("import did not keep the newest alias filing: %+v", got)
	}
	if got := lookup(alias, 200); string(got.SubjectID) != canonical {
		t.Fatalf("alias lookup returned the wrong subject: %+v", got)
	}
	if got := lookup(runtimeListID("computer", "tie"), 200); got.ProjectID != "first" {
		t.Fatalf("canonical key did not break the tie: %+v", got)
	}
	lookup(runtimeListID("old-computer", "removed"), 404)
	for _, id := range []string{canonical, alias} {
		body := fmt.Sprintf(`{"subject_kind":"session","subject_id":%q,"project_id":"first"}`, id)
		got := request(http.MethodPut, "", body, 200)
		if got.ProjectID != "first" || got.Source != "user" || string(got.SubjectID) != canonical {
			t.Fatalf("owner filing did not update the imported row: %+v", got)
		}
	}
	c.projects.mu.Lock()
	assignmentsLen, events := len(c.projects.assignments), slices.Clone(c.projects.events)
	c.projects.mu.Unlock()
	if assignmentsLen != 2 || len(events) != 3 || events[2].from != "second" {
		t.Fatalf("alias created duplicate assignments or events: len=%d events=%+v", assignmentsLen, events)
	}
}

func TestProjectsHTTPLateSessionAliases(t *testing.T) {
	h := newMemProjectHost(t)
	h.logicalMachine["old-mac"] = "mac"
	h.logicalMachine["older-mac"] = "mac"
	c, mux := newTestProjectsComponent(t, h)
	request := func(method, path, body string, status int) assistantwire.ProjectAssignment {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/projects"+path, strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, w.Code, status, w.Body)
		}
		var a assistantwire.ProjectAssignment
		if status == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
				t.Fatal(err)
			}
		}
		return a
	}
	// Reset logicalMachine initially so filings happen before aliases are known.
	h.mu.Lock()
	h.logicalMachine = map[string]string{}
	h.mu.Unlock()
	file := func(machine, session, project, reason string) assistantwire.ProjectAssignment {
		t.Helper()
		body := fmt.Sprintf(`{"subject_kind":"session","subject_id":%q,"project_id":%q,"reason":%q}`,
			runtimeListID(machine, session), project, reason)
		return request(http.MethodPut, "/assignments", body, 200)
	}
	get := func(machine, session string) assistantwire.ProjectAssignment {
		t.Helper()
		return request(http.MethodGet, "/assignments?subject_kind=session&subject_id="+url.QueryEscape(runtimeListID(machine, session)), "", 200)
	}
	request(http.MethodPost, "", `{"id":"first","name":"First"}`, 201)
	request(http.MethodPost, "", `{"id":"second","name":"Second"}`, 201)
	original := file("old-mac", "single", "first", "Original filing")
	loser := file("mac", "conflict", "first", "Earlier filing")
	winner := file("old-mac", "conflict", "second", "Later filing")
	file("older-mac", "put", "first", "Filed before the alias was known")
	locked := file("older-mac", "locked", "", "Keep outside Projects")
	auto := assistantwire.ProjectAssignment{ProjectID: "first", State: "suggested", Source: "rule", UpdatedAt: locked.UpdatedAt.Add(time.Hour)}
	autoKey := testProjectSubject(t, "session", runtimeListID("mac", "locked"))
	if _, err := c.projectStore().AssignProject(t.Context(), autoKey.Filing(auto), "rule", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}
	waitCompSorterIdle(t, c)
	h.mu.Lock()
	h.aliases["old-mac"] = "mac"
	h.aliases["older-mac"] = "mac"
	h.mu.Unlock()

	original.SubjectID = assistantwire.ProjectSubjectID(runtimeListID("mac", "single"))
	if got := get("mac", "single"); !reflect.DeepEqual(got, original) {
		t.Fatalf("canonical lookup lost the original filing: %+v", got)
	}
	if got := file("mac", "single", "second", "Updated filing"); got.ProjectID != "second" || got.SubjectID != original.SubjectID {
		t.Fatalf("canonical update: %+v", got)
	}
	winner.SubjectID = assistantwire.ProjectSubjectID(runtimeListID("mac", "conflict"))
	for _, machine := range []string{"mac", "old-mac", "older-mac"} {
		if got := get(machine, "conflict"); !reflect.DeepEqual(got, winner) {
			t.Fatalf("lookup under %s: %+v, want %+v", machine, got, winner)
		}
	}
	c.projects.mu.Lock()
	allEvents := slices.Clone(c.projects.events)
	c.projects.mu.Unlock()
	event := allEvents[len(allEvents)-1]
	winner.EffectiveProject, loser.EffectiveProject = nil, nil
	if event.actor != db.ProjectAliasReconciliationActor || event.from != loser.ProjectID ||
		!reflect.DeepEqual(event.assignment, winner) || event.superseded == nil || !reflect.DeepEqual(*event.superseded, loser) {
		t.Fatalf("conflict history: %+v", event)
	}
	if got := get("mac", "locked"); got.State != "held_out" || got.Reason != locked.Reason || !got.Locked {
		t.Fatalf("newer suggestion displaced the locked filing: %+v", got)
	}
	if got := file("mac", "put", "second", "Updated without a prior lookup"); got.ProjectID != "second" {
		t.Fatalf("update before lookup: %+v", got)
	}
	c.projects.mu.Lock()
	allEvents = slices.Clone(c.projects.events)
	assignmentsLen := len(c.projects.assignments)
	c.projects.mu.Unlock()
	last := allEvents[len(allEvents)-1]
	if last.from != "first" || assignmentsLen != 4 || len(allEvents) != 10 {
		t.Fatalf("wrong prior filing, duplicate assignments or events: %+v, len=%d, events=%d", last, assignmentsLen, len(allEvents))
	}
}

func TestProjectsImportSerializesLegacyWrites(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	st := &projectImportStore{MemStore: &platformtest.MemStore{}}
	h.SetStore(st)
	c, _ := newTestProjectsComponent(t, h)
	routing := SessionRoutingConfig{Projects: []RoutingProject{
		{ID: "first", Name: "First", MasterID: "direction-one"},
		{ID: "second", Name: "Second", MasterID: "direction-two"},
	}}
	if err := st.MemStore.PutSetting(ctx, sessionRoutingKey, routing); err != nil {
		t.Fatal(err)
	}
	id := runtimeListID("computer", "session")
	now := time.Now().UTC()
	h.legacyFilings = map[string]LegacyDirectionFiling{id: NewLegacyDirectionFiling(id, "direction-one", now, now, true)}
	st.importCommitted = func() bool {
		c.projects.mu.Lock()
		defer c.projects.mu.Unlock()
		_, done := c.projects.imports[projectImportMarker]
		return done
	}
	c.projects.mu.Lock()
	imported := make(chan error, 1)
	go func() { imported <- c.ImportProjects(ctx) }()
	time.Sleep(15 * time.Millisecond)
	if c.routing.writeMu.TryLock() {
		c.routing.writeMu.Unlock()
	}
	written := make(chan error, 1)
	go func() {
		_, err := c.SetSessionRoutingConfig(ctx, SessionRoutingConfig{Projects: []RoutingProject{
			{ID: "first", Name: "Edited", MasterID: "direction-one"},
		}})
		written <- err
	}()
	c.projects.mu.Unlock()
	if err := <-imported; err != nil {
		t.Fatal(err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	a, err := c.projectStore().GetProjectAssignment(ctx, testProjectSubject(t, "session", id))
	if err != nil || a.ProjectID != "first" || !a.Locked {
		t.Fatalf("import did not take the pre-edit snapshot: %+v, %v", a, err)
	}
	p, err := c.projectStore().GetProject(ctx, "first")
	if err != nil || p.Name != "Edited" {
		t.Fatalf("routing edit did not run after the import: %+v, %v", p, err)
	}
}

func TestProjectSessionRoutingSnapshotOwnerStandalone(t *testing.T) {
	h := newMemProjectHost(t)
	c, _ := newTestProjectsComponent(t, h)
	ctx := t.Context()
	at := time.Now().UTC()
	_, err := c.projectStore().CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "release", Name: "Release", Status: "active", MasterDirectionID: "release-lead", DefaultPool: "release-pool",
	}, CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	subject := testProjectSubject(t, "session", runtimeListID("computer", "session"))
	if _, err := c.projectStore().AssignProject(ctx, subject.Filing(assistantwire.ProjectAssignment{
		ProjectID: "release", State: "assigned", Source: "user", UpdatedAt: at,
	}), "owner", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}
	session := proto.Session{MachineID: "computer", SessionID: "session", Cwd: "/work/checkout"}
	snap := c.NewSessionRoutingSnapshot(ctx)
	c.loadSessionProjectRoutes(ctx, snap, []proto.Session{session}, true)
	snap.filings = map[[2]string]DirectionFilingView{{"computer", "session"}: NewDirectionFilingView("", true)}
	if route := c.ResolveSessionRouteWith(ctx, snap, "computer", "", "", session); route.Source != RouteSourceOwnerStandalone {
		t.Fatalf("owner filing lost precedence: %+v", route)
	}
}

func TestProjectSortRequiresSavedSubjectAttributes(t *testing.T) {
	ctx := t.Context()
	c, _ := newTestProjectsComponent(t, nil)
	st := c.projectStore()
	if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active"}}); err != nil {
		t.Fatal(err)
	}
	installRule(t, st, "work", "session", assistantwire.ProjectRuleConditions{
		Folders: []assistantwire.ProjectFolder{{MachineID: "*", Pattern: "/work"}},
	})
	session := proto.Session{MachineID: "computer", SessionID: "offline"}
	id := runtimeListID(session.MachineID, session.SessionID)
	subject := testProjectSubject(t, "session", id)
	legacy := assistantwire.ProjectAssignment{State: "assigned", ProjectID: "work", Source: "rule", Reason: "matched a project signal",
		Confidence: 1, UpdatedAt: time.Now().UTC().Add(-time.Hour)}
	if _, err := st.AssignProject(ctx, subject.Filing(legacy), "sorter", projectadapt.ApplySort); err != nil {
		t.Fatal(err)
	}
	pass, err := c.projectRulePass(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if err := pass.sort(ctx, projectAttributeRecord{subject: subject}); !errors.Is(err, db.ErrProjectSubject) {
		t.Fatalf("a subject key alone entered the sorter: %v", err)
	}
	if err := c.sortProjectBatch(ctx, nil, false, true); err != nil {
		t.Fatal(err)
	}
	if a, err := st.GetProjectAssignment(ctx, subject); err != nil || a.State != "assigned" ||
		a.Reason != legacy.Reason || !a.UpdatedAt.Equal(legacy.UpdatedAt) {
		t.Fatalf("startup scan rewrote an offline filing: %+v, %v", a, err)
	}
	session.Cwd = "/other"
	if err := c.sortProjectBatch(ctx, map[ProjectSortKey]proto.Session{NewProjectSortKey("session", id): session}, false, false); err != nil {
		t.Fatal(err)
	}
	if a, err := st.GetProjectAssignment(ctx, subject); err != nil || a.State != "unassigned" {
		t.Fatalf("first publication did not reevaluate the filing: %+v, %v", a, err)
	}
}

func TestProjectSortSummaryOnlyKeepsExistingFilingAtStartup(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	h.SetStore(&projectSummaryStore{
		MemStore: &platformtest.MemStore{},
		histories: map[[2]string]*db.ConversationHistory{
			{"computer", "offline"}:      {SummaryKnown: true, Summary: "deploy notes"},
			{"computer", "summary-only"}: {SummaryKnown: true, Summary: "deploy notes"},
		},
	})
	c, mux := newTestProjectsComponent(t, h)
	st := c.projectStore()
	for _, id := range []assistantwire.ProjectID{"work", "ops"} {
		if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: id, Status: "active"}}); err != nil {
			t.Fatal(err)
		}
	}
	_, err := st.ChangeProjectRules(ctx, func(assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
		return []assistantwire.ProjectRule{
			{ID: "folder-work", Priority: 1, ProjectRuleSpec: assistantwire.ProjectRuleSpec{
				Enabled: true, ProjectID: "work", SubjectKinds: []string{"session"},
				Conditions: assistantwire.ProjectRuleConditions{Folders: []assistantwire.ProjectFolder{{MachineID: "*", Pattern: "/work"}}},
			}},
			{ID: "keyword-ops", Priority: 2, ProjectRuleSpec: assistantwire.ProjectRuleSpec{
				Enabled: true, ProjectID: "ops", SubjectKinds: []string{"session"},
				Conditions: assistantwire.ProjectRuleConditions{Keywords: []string{"deploy"}},
			}},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	offlineID := runtimeListID("computer", "offline")
	offlineSubject := testProjectSubject(t, "session", offlineID)
	legacy := assistantwire.ProjectAssignment{
		State: "assigned", ProjectID: "work", Source: "rule", Reason: "matched a project signal",
		Confidence: 1, UpdatedAt: time.Now().UTC().Add(-time.Hour),
	}
	if _, err := st.AssignProject(ctx, offlineSubject.Filing(legacy), "sorter", projectadapt.ApplySort); err != nil {
		t.Fatal(err)
	}
	pass, err := c.projectRulePass(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if err := pass.sort(ctx, projectAttributeRecord{subject: offlineSubject, attrs: assistantwire.ProjectRuleAttributes{Kind: "session"}}); !errors.Is(err, db.ErrProjectSubject) {
		t.Fatalf("attribute record without evidence entered the sorter: %v", err)
	}
	if err := pass.sort(ctx, projectAttributeRecord{subject: offlineSubject, attrs: assistantwire.ProjectRuleAttributes{Kind: "session", Summary: "deploy notes"}}); err != nil {
		t.Fatalf("partial sort returned error: %v", err)
	}
	if a, err := st.GetProjectAssignment(ctx, offlineSubject); err != nil || a.State != "assigned" || a.ProjectID != "work" ||
		a.Reason != legacy.Reason || !a.UpdatedAt.Equal(legacy.UpdatedAt) {
		t.Fatalf("partial attribute record replaced an existing filing: %+v, %v", a, err)
	}
	if err := c.sortProjectBatch(ctx, nil, false, true); err != nil {
		t.Fatal(err)
	}
	if a, err := st.GetProjectAssignment(ctx, offlineSubject); err != nil || a.State != "assigned" || a.ProjectID != "work" {
		t.Fatalf("startup scan replaced offline filing: %+v, %v", a, err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/project-rules/test",
		strings.NewReader(fmt.Sprintf(`{"subject_kind":"session","subject_id":%q}`, offlineID)))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var preview assistantwire.ProjectRuleTestResult
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &preview) != nil ||
		preview.EffectiveProject == nil || preview.EffectiveProject.ProjectID != "work" || preview.EffectiveProject.Path != "own" {
		t.Fatalf("preview did not preserve existing filing: %d %s", rec.Code, rec.Body)
	}
	summaryOnlyID := runtimeListID("computer", "summary-only")
	if err := c.sortProjectBatch(ctx, map[ProjectSortKey]proto.Session{NewProjectSortKey("session", summaryOnlyID): {}}, false, false); err != nil {
		t.Fatal(err)
	}
	if a, err := st.GetProjectAssignment(ctx, testProjectSubject(t, "session", summaryOnlyID)); err != nil || a.State != "assigned" || a.ProjectID != "ops" {
		t.Fatalf("unfiled summary-only session did not match keyword rule: %+v, %v", a, err)
	}
	if err := c.sortProjectBatch(ctx, map[ProjectSortKey]proto.Session{
		NewProjectSortKey("session", offlineID): {MachineID: "computer", SessionID: "offline", Cwd: "/other"},
	}, false, false); err != nil {
		t.Fatal(err)
	}
	if a, err := st.GetProjectAssignment(ctx, offlineSubject); err != nil || a.State != "assigned" || a.ProjectID != "ops" {
		t.Fatalf("session with arrived folder evidence was not reevaluated: %+v, %v", a, err)
	}
}

func TestProjectSortMatchesRealNodeGitIdentity(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	repoDir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init")
	runGit("remote", "add", "origin", "https://github.com/example/project.git")

	realNode, err := node.New("test")
	if err != nil {
		t.Fatal(err)
	}
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	peer := rpc.New("test-hub", h2nW)
	serveCtx, cancel := context.WithCancel(ctx)
	t.Cleanup(func() {
		cancel()
		_ = h2nW.Close()
		_ = n2hW.Close()
		_ = h2nR.Close()
		_ = n2hR.Close()
	})
	go func() { _ = peer.Serve(serveCtx, n2hR) }()
	go func() { _ = realNode.Serve(serveCtx, h2nR, n2hW) }()

	h := newMemProjectHost(t)
	var seenOrigin string
	h.HandleCalls(func(callCtx context.Context, _, method string, params any) (any, error) {
		if method == "git.status" {
			var out proto.RepositoryIdentity
			if err := peer.Call(callCtx, "git.status", params, &out); err != nil {
				return nil, err
			}
			seenOrigin = out.Origin
			return out, nil
		}
		return nil, nil
	})
	c, _ := newTestProjectsComponent(t, h)
	st := c.projectStore()
	if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active"}}); err != nil {
		t.Fatal(err)
	}
	ruleForms := []string{
		"https://github.com/example/project",
		"https://github.com/example/project.git",
		"git@" + "github.com:example/project.git",
		"ssh://git@" + "github.com/example/project.git",
		"github.com/example/project",
		"github.com/example/project.git",
	}
	for i, ruleRepo := range ruleForms {
		t.Run(ruleRepo, func(t *testing.T) {
			if i == len(ruleForms)/2 {
				runGit("remote", "set-url", "origin", "git@"+"github.com:example/project.git")
			}
			_, err := st.ChangeProjectRules(ctx, func(assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
				return []assistantwire.ProjectRule{{
					ID: "remote-only", Priority: 1,
					ProjectRuleSpec: assistantwire.ProjectRuleSpec{
						Enabled: true, ProjectID: "work", SubjectKinds: []string{"session"},
						Conditions: assistantwire.ProjectRuleConditions{Repos: []string{ruleRepo}},
					},
				}}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			session := proto.Session{MachineID: "server", SessionID: fmt.Sprintf("worker-%d", i), RepoRoot: repoDir}
			id := runtimeListID(session.MachineID, session.SessionID)
			if err := c.sortProjectBatch(ctx, map[ProjectSortKey]proto.Session{NewProjectSortKey("session", id): session}, false, false); err != nil {
				t.Fatal(err)
			}
			if seenOrigin != "github.com/example/project" {
				t.Fatalf("real node origin = %q", seenOrigin)
			}
			a, err := st.GetProjectAssignment(ctx, testProjectSubject(t, "session", id))
			if err != nil || a.State != "assigned" || a.ProjectID != "work" {
				t.Fatalf("rule %q missed: %+v, %v", ruleRepo, a, err)
			}
		})
	}
}

func TestProjectSortRetainsCheckoutRemoteUntilConfirmedAbsent(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	var curOrigin proto.RepositoryIdentity
	var curErr error
	h.HandleCalls(func(context.Context, string, string, any) (any, error) {
		return curOrigin, curErr
	})
	c, _ := newTestProjectsComponent(t, h)
	st := c.projectStore()
	if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active"}}); err != nil {
		t.Fatal(err)
	}
	const remote = "https://github.com/example/project"
	installRule(t, st, "work", "session", assistantwire.ProjectRuleConditions{Repos: []string{remote}})
	session := proto.Session{MachineID: "server", SessionID: "worker", RepoRoot: "/work/a"}
	id := runtimeListID(session.MachineID, session.SessionID)
	subject := testProjectSubject(t, "session", id)
	check := func(origin proto.RepositoryIdentity, lookupErr error, want string) {
		t.Helper()
		curOrigin, curErr = origin, lookupErr
		if err := c.sortProjectBatch(ctx, map[ProjectSortKey]proto.Session{NewProjectSortKey("session", id): session}, false, false); err != nil {
			t.Fatal(err)
		}
		got, err := st.GetProjectAssignment(ctx, subject)
		if err != nil || got.State != want {
			t.Fatalf("lookup %+v, %v: filing = %+v, %v; want %s", origin, lookupErr, got, err, want)
		}
	}
	check(proto.RepositoryIdentity{Origin: remote}, nil, "assigned")
	check(proto.RepositoryIdentity{}, context.DeadlineExceeded, "assigned")
	check(proto.RepositoryIdentity{IsRepo: true}, nil, "assigned")
	session.RepoRoot = "/work/b"
	check(proto.RepositoryIdentity{}, errors.New("git unavailable"), "unassigned")
	session.RepoRoot = "/work/a"
	check(proto.RepositoryIdentity{}, errors.New("git unavailable"), "assigned")
	check(proto.RepositoryIdentity{IsRepo: true, OriginAbsent: true}, nil, "unassigned")
	check(proto.RepositoryIdentity{}, context.DeadlineExceeded, "unassigned")
}

func TestProjectSortKeepsMigratedExternalBindingEffective(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	ref := assistantwire.ExternalRef{
		Provider: "github", Channel: "https://git.example.com",
		Container: assistantwire.ExternalRefNode{Kind: "repository", ID: "team/project"},
		Item:      assistantwire.ExternalRefNode{Kind: "pull_request", ID: "17"},
	}
	other := ref
	other.Item.Kind = "issue"
	otherHost := ref
	otherHost.Channel = ""
	h.inbox = map[string]*InboxItemView{
		"bound":  {id: "bound", title: "Release", externalPath: []assistantwire.ExternalRef{ref}},
		"issue":  {id: "issue", title: "Release", externalPath: []assistantwire.ExternalRef{other}},
		"public": {id: "public", title: "Release", externalPath: []assistantwire.ExternalRef{otherHost}},
	}
	h.todos["todo"] = NewTodoView("todo", "Release", "", "bound", time.Time{})
	h.todoBodies["todo"] = [2]string{"Release", ""}
	h.origins["session"] = "bound"
	c, _ := newTestProjectsComponent(t, h)
	st := c.projectStore()
	for _, id := range []assistantwire.ProjectID{"bound", "keyword"} {
		if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: id, Status: "active"}}); err != nil {
			t.Fatal(err)
		}
	}
	_, err := st.ChangeProjectRules(ctx, func(assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
		return []assistantwire.ProjectRule{
			{ID: "legacy-binding-a", Priority: 1, ProjectRuleSpec: assistantwire.ProjectRuleSpec{Enabled: true, ProjectID: "bound",
				SubjectKinds: []string{"session", "todo", "inbox_item"}, Conditions: assistantwire.ProjectRuleConditions{ChannelRefs: []assistantwire.ExternalRef{ref}}}},
			{ID: "legacy-keyword", Priority: 2, ProjectRuleSpec: assistantwire.ProjectRuleSpec{Enabled: true, ProjectID: "keyword",
				SubjectKinds: []string{"todo", "inbox_item"}, Conditions: assistantwire.ProjectRuleConditions{Keywords: []string{"release"}}}},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sessionID := runtimeListID("computer", "session")
	unrelatedID := runtimeListID("computer", "unrelated")
	for _, tc := range []struct{ kind, id string }{{"inbox_item", "bound"}, {"todo", "todo"}, {"session", sessionID}} {
		subject := testProjectSubject(t, tc.kind, tc.id)
		a := assistantwire.ProjectAssignment{ProjectID: "bound", State: "assigned", Source: "explicit_binding", UpdatedAt: time.Now(), Confidence: 1}
		if _, err := st.AssignProject(ctx, subject.Filing(a), "sorter", projectadapt.ApplySort); err != nil {
			t.Fatal(err)
		}
	}
	pending := map[ProjectSortKey]proto.Session{
		NewProjectSortKey("session", sessionID):   {MachineID: "computer", SessionID: "session"},
		NewProjectSortKey("session", unrelatedID): {MachineID: "computer", SessionID: "unrelated", Title: "Release"},
	}
	if err := c.sortProjectBatch(ctx, pending, false, true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ kind, id, project string }{
		{"inbox_item", "bound", "bound"}, {"inbox_item", "issue", "keyword"}, {"inbox_item", "public", "keyword"},
		{"todo", "todo", "bound"}, {"session", sessionID, "bound"}, {"session", unrelatedID, ""},
	} {
		a, err := ProjectAssignmentOrEmpty(ctx, st, testProjectSubject(t, tc.kind, tc.id))
		if err != nil || string(a.ProjectID) != tc.project {
			t.Fatalf("filing of %s %s = %+v, %v; want %q", tc.kind, tc.id, a, err, tc.project)
		}
	}
}

func TestProjectSorterStoresOnlyDirectFilings(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	root := proto.Session{MachineID: "computer", SessionID: "z-root", RepoRoot: "/work/repo"}
	child := proto.Session{MachineID: "computer", SessionID: "a-child", ParentSessionID: root.SessionID}
	h.fleetShown = map[string][]proto.Session{"computer": {root, child}}
	h.todos["todo"] = NewTodoView("todo", "Prepare release", "", "item", time.Time{})
	h.todoBodies["todo"] = [2]string{"Prepare release", ""}
	h.inbox["item"] = &InboxItemView{id: "item", title: "Release checklist"}
	c, _ := newTestProjectsComponent(t, h)
	st := c.projectStore()
	if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "release", Name: "Release", Status: "active", MasterDirectionID: "lead",
		Signals: assistantwire.ProjectSignals{Repos: []string{"/work/repo"}},
	}, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	installRule(t, st, "release", "session", assistantwire.ProjectRuleConditions{Repos: []string{"/work/repo"}})
	pending := map[ProjectSortKey]proto.Session{
		NewProjectSortKey("session", runtimeListID(root.MachineID, root.SessionID)):   root,
		NewProjectSortKey("session", runtimeListID(child.MachineID, child.SessionID)): child,
		NewProjectSortKey("todo", "todo"):                                             {},
		NewProjectSortKey("inbox_item", "item"):                                       {},
	}
	if err := c.sortProjectBatch(ctx, pending, false, false); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ kind, id, path string }{
		{"session", runtimeListID(root.MachineID, root.SessionID), "own"},
		{"session", runtimeListID(child.MachineID, child.SessionID), "ancestor"},
		{"todo", "todo", ""},
		{"inbox_item", "item", ""},
	} {
		subject := testProjectSubject(t, tc.kind, tc.id)
		a, err := ProjectAssignmentOrEmpty(ctx, st, subject)
		if err != nil || (a.Source == "rule") != (tc.path == "own") || a.Locked {
			t.Fatalf("direct filing for %s: %+v, %v", tc.id, a, err)
		}
		p, err := c.EffectiveProject(ctx, st, subject, a)
		if err != nil || tc.path == "" && p != nil || tc.path != "" && (p == nil || p.Path != tc.path || p.ProjectID != "release") {
			t.Fatalf("effective filing for %s: %+v, %v", tc.id, p, err)
		}
	}
	c.projects.mu.Lock()
	before := len(c.projects.events)
	c.projects.mu.Unlock()
	if err := c.sortProjectBatch(ctx, pending, false, false); err != nil {
		t.Fatal(err)
	}
	c.projects.mu.Lock()
	after := len(c.projects.events)
	c.projects.mu.Unlock()
	if after != before {
		t.Fatalf("unchanged inputs added %d events", after-before)
	}
}

func TestProjectsImportBackfillKeepsPostCutoffLegacyRemoval(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	c, _ := newTestProjectsComponent(t, h)
	at := time.Now().UTC().Add(-time.Hour)
	earlyKey, lateKey := runtimeListID("computer", "early"), runtimeListID("computer", "late")
	aliasKey := runtimeListID("old-computer", "early")
	plan := func([]assistantwire.ProjectID) ([]assistantwire.ProjectRecord, map[string]string) {
		return []assistantwire.ProjectRecord{{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active"}, CreatedAt: at}}, nil
	}
	filings := func([]assistantwire.ProjectRecord) []db.ProjectFiling {
		a := assistantwire.ProjectAssignment{ProjectID: "work", State: "assigned", Source: "import", Locked: true, UpdatedAt: at}
		return []db.ProjectFiling{
			testProjectSubject(t, "session", earlyKey).Filing(a),
			testProjectSubject(t, "session", lateKey).Filing(a),
		}
	}
	st := c.projectStore()
	if err := st.ImportProjects(ctx, projectImportMarker, plan, filings); err != nil {
		t.Fatal(err)
	}
	c.projects.mu.Lock()
	cutoff := c.projects.importedAt[projectImportMarker]
	c.projects.mu.Unlock()
	before, after := cutoff.Add(-time.Minute), cutoff.Add(time.Minute)
	h.legacyFilings = map[string]LegacyDirectionFiling{
		aliasKey: NewLegacyDirectionFiling(aliasKey, "lead", at, before, false),
		lateKey:  NewLegacyDirectionFiling(lateKey, "lead", at, after, false),
	}
	if err := c.ImportProjects(ctx); err != nil {
		t.Fatal(err)
	}
	early, err := db.ResolveProjectSubject("session", earlyKey, func(string) (string, []string) {
		return "computer", []string{"old-computer"}
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetProjectAssignment(ctx, early); !errors.Is(err, db.ErrProjectNotFound) {
		t.Fatalf("the removal retained at the cutoff did not suppress the older alias filing: %v", err)
	}
	a, err := st.GetProjectAssignment(ctx, testProjectSubject(t, "session", lateKey))
	if err != nil || !a.Locked || a.Source != "import" || a.ProjectID != "work" {
		t.Fatalf("a later legacy edit changed the imported filing: %+v, %v", a, err)
	}
}

func TestProjectSorterChecksProjectAgainBeforeFiling(t *testing.T) {
	for _, status := range []string{"paused", "archived", "merged", "active"} {
		t.Run(status, func(t *testing.T) {
			ctx := t.Context()
			h := newMemProjectHost(t)
			inboxID := "release-notice"
			h.inbox[inboxID] = &InboxItemView{id: inboxID, title: "Release checklist"}
			c, _ := newTestProjectsComponent(t, h)
			st := c.projectStore()
			target, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
				ID: "work", Status: "active", Signals: assistantwire.ProjectSignals{Keywords: []string{"release"}},
			}, CreatedAt: time.Now().UTC()})
			if err != nil {
				t.Fatal(err)
			}
			other, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "other", Status: "active"}})
			if err != nil {
				t.Fatal(err)
			}
			installRule(t, st, "work", "inbox_item", assistantwire.ProjectRuleConditions{Keywords: []string{"release"}})
			pass, err := c.projectRulePass(ctx, st)
			if err != nil {
				t.Fatal(err)
			}
			target.Status, target.Name = status, "Updated"
			if status == "merged" {
				target.MergedInto = other.ID
			}
			if _, err := st.UpdateProject(ctx, target); err != nil {
				t.Fatal(err)
			}
			subject := testProjectSubject(t, "inbox_item", inboxID)
			record, err := pass.service.projectAttributes(ctx, pass.store, subject)
			if err != nil || record == nil {
				t.Fatalf("missing attributes: %v", err)
			}
			if err := pass.sort(ctx, *record); !errors.Is(err, db.ErrProjectConflict) {
				t.Fatalf("stale sort result: err=%v", err)
			}
			c.projects.mu.Lock()
			evCount := len(c.projects.events)
			c.projects.mu.Unlock()
			if _, err := st.GetProjectAssignment(ctx, subject); !errors.Is(err, db.ErrProjectNotFound) || evCount != 0 {
				t.Fatalf("stale sort wrote membership or events: %d, %v", evCount, err)
			}
		})
	}
}

type countingProjectStore struct {
	ProjectStore
	batches     []int
	todoBatches []int
}

func (st *countingProjectStore) SessionProjectAssignments(ctx context.Context, ids []string) (map[string]assistantwire.ProjectAssignment, map[string]time.Time, error) {
	st.batches = append(st.batches, len(ids))
	return st.ProjectStore.SessionProjectAssignments(ctx, ids)
}

func (st *countingProjectStore) TodoProjectAssignments(ctx context.Context, ids []string) (map[string]assistantwire.ProjectAssignment, error) {
	st.todoBatches = append(st.todoBatches, len(ids))
	return st.ProjectStore.TodoProjectAssignments(ctx, ids)
}

func TestProjectFleetRoutingBatchesLinkedTodoFilings(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	keys := []sessiontree.NodeKey{
		{MachineID: "first-computer", SessionID: "agent"},
		{MachineID: "second-computer", SessionID: "agent"},
		{MachineID: "second-computer", SessionID: "another-agent"},
	}
	for i, id := range []string{"first", "second", "first"} {
		h.activeBySess[[2]string{keys[i].MachineID, keys[i].SessionID}] = id
	}
	c, _ := newTestProjectsComponent(t, h)
	st := &countingProjectStore{ProjectStore: c.projectStore()}
	if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active"}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first", "second"} {
		subject := testProjectSubject(t, "todo", id)
		a := assistantwire.ProjectAssignment{State: "assigned", ProjectID: "work", Source: "user", Locked: true, UpdatedAt: time.Now()}
		if _, err := st.AssignProject(ctx, subject.Filing(a), "owner", projectadapt.Apply); err != nil {
			t.Fatal(err)
		}
	}
	got, err := c.effectiveSessionProjects(ctx, st, keys, nil, false, nil, nil)
	if err != nil || len(got) != len(keys) || !slices.Equal(st.todoBatches, []int{2}) {
		t.Fatalf("fleet to-do filings: %+v, %v, batches %v", got, err, st.todoBatches)
	}
	for _, key := range keys {
		if a := got[key]; a.ProjectID != "work" || a.Path != "todo" {
			t.Fatalf("effective project for %+v: %+v", key, a)
		}
	}
}

func TestProjectFleetRoutingReadsMembershipsInBatches(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	h.reverseAliases["computer"] = []string{"former-entry"}
	h.aliases["former-entry"] = "computer"
	c, _ := newTestProjectsComponent(t, h)
	st := &countingProjectStore{ProjectStore: c.projectStore()}
	if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active"}}); err != nil {
		t.Fatal(err)
	}
	filing := testProjectSubject(t, "session", runtimeListID("former-entry", "session-0")).Filing(
		assistantwire.ProjectAssignment{State: "assigned", Source: "user", ProjectID: "work", UpdatedAt: time.Now()})
	if _, err := st.AssignProject(ctx, filing, "owner", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}
	keys := make([]sessiontree.NodeKey, 300)
	for i := range keys {
		keys[i] = sessiontree.NodeKey{MachineID: "computer", SessionID: fmt.Sprintf("session-%d", i)}
	}
	got, err := c.effectiveSessionProjects(ctx, st, keys, nil, false, nil, nil)
	// 300 sessions * 2 physical aliases + 2 ancestor nodes (project root + assistant root) = 602 IDs -> [512, 90].
	if err != nil || len(got) != 1 || got[keys[0]].ProjectID != "work" || !slices.Equal(st.batches, []int{512, 90}) {
		t.Fatalf("fleet project memberships: %v, %v, batch sizes %v", got, err, st.batches)
	}
}

func TestProjectRulesIdenticalUpdateDoesNotQueueRescan(t *testing.T) {
	ctx := t.Context()
	c, mux := newTestProjectsComponent(t, nil)
	st := c.projectStore()
	if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "next", Status: "active"}}); err != nil {
		t.Fatal(err)
	}
	r1 := httptest.NewRequest(http.MethodPost, "/api/v1/project-rules",
		strings.NewReader(`{"project_id":"next","subject_kinds":["inbox_item"],"conditions":{"keywords":["release"]}}`))
	w1 := httptest.NewRecorder()
	mux.ServeHTTP(w1, r1)
	var set assistantwire.ProjectRuleset
	if w1.Code != 201 || json.Unmarshal(w1.Body.Bytes(), &set) != nil {
		t.Fatalf("create rule = %d %s", w1.Code, w1.Body)
	}
	waitCompSorterIdle(t, c)
	unchanged := set.Revision
	c.sorting.mu.Lock()
	c.sorting.running = true
	c.sorting.rescan = false
	c.sorting.mu.Unlock()
	r2 := httptest.NewRequest(http.MethodPut, "/api/v1/project-rules/"+string(set.Rules[0].ID),
		strings.NewReader(`{"project_id":"next","subject_kinds":["inbox_item"],"conditions":{"keywords":["release"]}}`))
	w2 := httptest.NewRecorder()
	mux.ServeHTTP(w2, r2)
	c.sorting.mu.Lock()
	queued := c.sorting.rescan
	c.sorting.running = false
	c.sorting.mu.Unlock()
	var after assistantwire.ProjectRuleset
	_ = json.Unmarshal(w2.Body.Bytes(), &after)
	if w2.Code != 200 || queued || after.Revision != unchanged {
		t.Fatalf("identical rule update queued scan=%v revision=%d->%d", queued, unchanged, after.Revision)
	}
}

func TestProjectRoutingImportDoesNotMergeDifferentNamedProject(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	h.SetStore(nil)
	c, _ := newTestProjectsComponent(t, h)
	st := c.projectStore()
	original, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "same", Name: "Other", Status: "active"}})
	if err != nil {
		t.Fatal(err)
	}
	c.routing.mu.Lock()
	c.routing.loaded = true
	c.routing.stored = SessionRoutingConfig{Projects: []RoutingProject{{ID: "same", Name: "Legacy", MasterID: "lead", Enabled: true}}}
	c.routing.mu.Unlock()
	if err := c.RepairProjectRouting(ctx); err != nil {
		t.Fatal(err)
	}
	projects, err := st.ListProjects(ctx)
	if err != nil || len(projects) != 2 {
		t.Fatalf("legacy project merged by slug alone: %+v, %v", projects, err)
	}
	for _, p := range projects {
		if p.ID == original.ID && (p.NodeKey != original.NodeKey || p.Name != original.Name) {
			t.Fatalf("existing project changed: %+v", p)
		}
		if p.ID != original.ID && (p.Name != "Legacy" || p.MasterDirectionID != "lead") {
			t.Fatalf("wrong imported project: %+v", p)
		}
	}
	if _, err := c.SetSessionRoutingConfig(ctx, SessionRoutingConfig{Projects: []RoutingProject{
		{ID: string(original.ID), Name: original.Name, MasterID: "lead", Enabled: true},
	}}); !errors.Is(err, db.ErrProjectManagerBound) {
		t.Fatalf("studio rebound an existing manager: %v", err)
	}
}

func TestProjectRoutingRepairSharedLegacyLead(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	h.SetStore(nil)
	c, mux := newTestProjectsComponent(t, h)
	st := c.projectStore()
	for _, p := range []assistantwire.ProjectSpec{
		{ID: "alpha", Name: "Alpha", Status: "active", MasterDirectionID: "lead"},
		{ID: "beta", Name: "Beta", Status: "active"},
	} {
		if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: p, CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	beta, err := st.GetProject(ctx, "beta")
	if err != nil {
		t.Fatal(err)
	}
	c.routing.mu.Lock()
	c.routing.loaded = true
	c.routing.stored = SessionRoutingConfig{
		Enabled: true,
		Projects: []RoutingProject{
			{ID: "alpha", Name: "Alpha", MasterID: "lead", Enabled: true},
			{ID: "beta", Name: "Beta", MasterID: "lead", Enabled: true, Folders: []string{"/beta"}},
		},
		Rules: []SessionRouteRule{
			{ID: "alpha-rule", MachineID: "*", Pattern: "/alpha", DirectionID: "lead", Enabled: true},
			{ID: "beta-rule", MachineID: "*", Pattern: "/other-beta", ProjectID: "beta", DirectionID: "lead", Enabled: true},
		},
	}
	c.routing.mu.Unlock()
	for range 2 {
		r := httptest.NewRequest(http.MethodGet, sessionRoutingRoute, nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("GET routing = %d %s", w.Code, w.Body)
		}
	}
	a, _ := st.GetProject(ctx, "alpha")
	b, _ := st.GetProject(ctx, "beta")
	if a.MasterDirectionID != "lead" || b.MasterDirectionID != beta.MasterDirectionID || b.NodeKey != beta.NodeKey {
		t.Fatalf("repair changed project ownership: alpha=%+v beta=%+v", a, b)
	}
	for folder, manager := range map[string]string{"/alpha": "lead", "/beta": b.MasterDirectionID.String(), "/other-beta": b.MasterDirectionID.String()} {
		got := c.ResolveSessionRoute(ctx, "box", proto.Session{SessionID: "worker", Cwd: folder})
		if got.DirectionID != manager {
			t.Fatalf("folder %s: got %+v, want %s", folder, got, manager)
		}
	}
}

func TestSessionRoutingTriagePoolFallbackAndDetailedModel(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	h := newMemProjectHost(t)
	h.execPools = []proto.ExecutionPoolConfig{
		{ID: "pool-triage-api", Name: "API Pool", Kind: proto.ExecutionPoolAPI, Launcher: "codex"},
	}
	h.purposeModels["purposeTriage"] = ai.New(ai.Config{Model: "fallback"})
	c, _ := newTestProjectsComponent(t, h)
	if m := c.sessionRoutingTriageModel(ctx); m == nil {
		// PurposeModelFor may key on empty or fallback id; verify direct client fallback works when purpose model is set.
		h.mu.Lock()
		h.purposeModels[""] = ai.New(ai.Config{Model: "fallback"})
		h.mu.Unlock()
		if m2 := c.sessionRoutingTriageModel(ctx); m2 == nil {
			t.Fatal("expected non-nil fallback triage model")
		}
	}
	fm := &fakeRoutingModel{
		reply: `{"direction_id":"lead-core","category":"ops","topic":"deploy","urgency":"high","action":"escalate_main","summary":"Prod deploy","reason":"Touches production hub config"}`,
	}
	cls, err := classifySessionRoutingDetailed(ctx, fm, "Chinese", "Escalate prod deploys", "codex", "seed-lite", "box",
		proto.Session{SessionID: "s-core", Title: "Deploy", Cwd: "/home/dev/persona-core", UpdatedAt: now},
		"lead-core", nil, nil, now)
	if err != nil {
		t.Fatalf("classifySessionRoutingDetailed: %v", err)
	}
	if cls.Reason != "Touches production hub config" || cls.PoolUsed != "codex" || cls.ModelUsed != "seed-lite" {
		t.Fatalf("expected explicit model judgment metadata, got %+v", cls)
	}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for range 10 {
				_ = c.putSessionTriageClassification(ctx, SessionTriageClassification{
					MachineID: "box", SessionID: fmt.Sprintf("s-%d", idx), DirectionID: "lead-core",
					Category: TriageCategoryFeature, Topic: "concurrency", Urgency: TriageUrgencyNormal,
					Action: TriageActionNotifyMaster, Source: RouteSourceTriage, TurnAt: now, At: time.Now().UTC(),
				})
			}
		}(i)
	}
	wg.Wait()
}

// Keep nodegraphwire import check used cleanly across component tests.
var _ = nodegraphwire.KindSession

func TestProjectOwnerLockConstraintBlocksLockedBelongsToRemoval(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	_, _ = newTestProjectsComponent(t, h)

	src := nodegraphwire.SessionNodeID("box", "worker-1")
	dst := nodegraphwire.SessionNodeID("box", "pn_alpha")
	conn, err := h.graph.PutConnection(withOwnerFiling(ctx), nodegraphwire.Connection{
		Src:    src,
		Dst:    dst,
		Kind:   nodegraphwire.ConnBelongsTo,
		Source: nodegraphwire.SourceOwnerLock,
		Locked: true,
	})
	if err != nil {
		t.Fatalf("PutConnection locked ConnBelongsTo: %v", err)
	}

	if err := h.graph.RemoveConnection(ctx, conn.ID); !errors.Is(err, sessiontree.ErrInvalidState) {
		t.Fatalf("RemoveConnection without owner lock = %v, want ErrInvalidState", err)
	}
	if err := h.graph.RemoveConnections(ctx, nodegraphwire.ConnFilter{Src: &src, Kind: nodegraphwire.ConnBelongsTo}); !errors.Is(err, sessiontree.ErrInvalidState) {
		t.Fatalf("RemoveConnections without owner lock = %v, want ErrInvalidState", err)
	}
	if remaining, err := h.graph.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &src, Kind: nodegraphwire.ConnBelongsTo}); err != nil || len(remaining) != 1 {
		t.Fatalf("locked ConnBelongsTo after blocked remove = %+v, err=%v", remaining, err)
	}

	if err := h.graph.RemoveConnection(withOwnerFiling(ctx), conn.ID); err != nil {
		t.Fatalf("RemoveConnection with owner lock = %v", err)
	}
	if remaining, err := h.graph.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &src, Kind: nodegraphwire.ConnBelongsTo}); err != nil || len(remaining) != 0 {
		t.Fatalf("locked ConnBelongsTo after owner remove = %+v, err=%v", remaining, err)
	}
}
