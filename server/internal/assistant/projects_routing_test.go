package assistant

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	projectscomp "github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestProjectRoutingRepairProjectsAndPreservesLegacyLead(t *testing.T) {
	ctx := t.Context()
	st := &memStore{}
	if err := st.PutSetting(ctx, settingsKey, Settings{Main: "main-chat", MainMachineID: "box",
		Leaders: []string{"lead-folder", "lead-explicit", "lead-general"}}); err != nil {
		t.Fatal(err)
	}
	legacy := projectscomp.SessionRoutingConfig{
		Enabled: true, GeneralMasterID: "lead-general", MasterEscalations: map[string][]string{"lead-folder": {"main-chat"}},
		Projects: []projectscomp.RoutingProject{{ID: "planned", Name: "Planned", Folders: []string{"/work/planned"}, MasterID: "lead-explicit", Enabled: true}},
		Rules:    []projectscomp.SessionRouteRule{{ID: "r_1", MachineID: "box", Pattern: "~/work", DirectionID: "lead-folder", PoolID: "fast", Enabled: true, Priority: 20}},
	}
	if err := st.PutSetting(ctx, projectscomp.TestHookSessionRoutingKey, legacy); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: newFakeHub(), Store: func() Store { return st }})
	route := func(session string) projectscomp.SessionRouteResolution {
		snap := s.newSessionRoutingSnapshot(ctx)
		return s.resolveSessionRouteWith(ctx, snap, "box", "/work", "/work", proto.Session{SessionID: session, Cwd: "/work/work/src"})
	}
	before := route("worker")
	if before.DirectionID != "lead-folder" {
		t.Fatalf("legacy rule lead = %+v", before)
	}
	for range 2 {
		if err := s.repairProjectRouting(ctx); err != nil {
			t.Fatal(err)
		}
	}
	store := s.projectStore()
	rows, err := store.ListProjects(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatalf("repair was incomplete or duplicated projects: %+v, %v", rows, err)
	}
	set, err := store.ProjectRules(ctx)
	if err != nil || len(set.Rules) != 2 || set.Rules[0].RoutingRuleID != "r_1" ||
		set.Rules[0].Conditions.Folders[0].MachineID != "box" || set.Rules[0].Conditions.Folders[0].Pattern != "~/work" {
		t.Fatalf("translated rules: %+v, %v", set, err)
	}
	general, err := store.UnsortedProjectManager(ctx)
	if err != nil || general != "lead-general" {
		t.Fatalf("Unsorted manager = %q, %v", general, err)
	}
	after := route("worker")
	if after.DirectionID != before.DirectionID || after.ProjectNodeKey == "" || after.DefaultPool != "fast" || len(after.EscalationTargets) != 1 {
		t.Fatalf("route changed from %+v to %+v", before, after)
	}
	subject := testProjectSubject(t, "session", runtimeListID("box", "worker"))
	if _, err := store.AssignProject(ctx, subject.Filing(assistantwire.ProjectAssignment{
		State: "held_out", Source: "user", UpdatedAt: time.Now().UTC(),
	}), "owner", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}
	held := route("worker")
	if held.DirectionID != "lead-folder" || held.ProjectNodeKey != "" {
		t.Fatalf("standalone hold-out lost its folder route: %+v", held)
	}
	var cfg struct {
		Config   projectscomp.SessionRoutingConfig        `json:"config"`
		Projects []projectscomp.TestHookRoutedProjectView `json:"projects"`
	}
	projectTreeRequest(t, s, http.MethodGet, "/api/v1/assistant/routing", "", 200, &cfg)
	if len(cfg.Projects) != 2 {
		t.Fatalf("routing studio projects: %+v", cfg.Projects)
	}
	for _, p := range cfg.Projects {
		if p.NodeKey == "" || p.ProjectID != p.ID || p.Manager == nil || p.Manager.DirectionID.String() != p.MasterID ||
			p.Manager.Name == "" || p.Manager.State == "" {
			t.Fatalf("routing row is missing its project or manager identity: %+v", p)
		}
	}
	body := fmt.Sprintf(`{"enabled":true,"general_master_id":"lead-general","project_tree_revision":%q,"ruleset_revision":%d,
  "projects":[{"id":"planned","name":"Edited","master_id":"lead-explicit","folders":["/work/edited"],"enabled":true}],"rules":[]}`,
		cfg.Config.ProjectTreeRevision, *cfg.Config.RulesetRevision)
	projectTreeRequest(t, s, http.MethodPut, "/api/v1/assistant/routing", body, 200, &cfg)
	p, err := store.GetProject(ctx, "planned")
	if err != nil || p.Name != "Edited" || p.MasterDirectionID != "lead-explicit" || p.NodeKey == "" {
		t.Fatalf("studio edit didn't land in the tree: %+v, %v", p, err)
	}
	set, err = store.ProjectRules(ctx)
	if err != nil || len(set.Rules) != 1 || set.Rules[0].NodeKey != p.NodeKey || set.Rules[0].Conditions.Folders[0].Pattern != "/work/edited" {
		t.Fatalf("folder edits didn't land in the ruleset: %+v, %v", set, err)
	}
	archived, err := store.GetProject(ctx, assistantwire.ProjectID(after.ProjectID))
	if err != nil || archived.Status != "archived" {
		t.Fatalf("deleted studio project still active: %+v, %v", archived, err)
	}
	var unchanged projectscomp.SessionRoutingConfig
	if found, err := st.Setting(ctx, projectscomp.TestHookSessionRoutingKey, &unchanged); err != nil || !found || len(unchanged.Projects) != 1 || unchanged.Projects[0].Name != "Planned" {
		t.Fatalf("legacy settings changed: %+v, %v", unchanged, err)
	}
}

func TestProjectRoutingImportDoesNotMergeDifferentNamedProject(t *testing.T) {
	s := New(Options{Hub: newFakeHub()})
	ctx := t.Context()
	store := s.projectStore()
	original, err := store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "same", Name: "Other", Status: "active"}})
	if err != nil {
		t.Fatal(err)
	}
	s.projects().TestHookSeedRoutingCache(projectscomp.SessionRoutingConfig{Projects: []projectscomp.RoutingProject{{ID: "same", Name: "Legacy", MasterID: "lead", Enabled: true}}})
	if err := s.repairProjectRouting(ctx); err != nil {
		t.Fatal(err)
	}
	projects, err := store.ListProjects(ctx)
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
	if _, err := s.SetSessionRoutingConfig(ctx, projectscomp.SessionRoutingConfig{Projects: []projectscomp.RoutingProject{
		{ID: string(original.ID), Name: original.Name, MasterID: "lead", Enabled: true},
	}}); !errors.Is(err, db.ErrProjectManagerBound) {
		t.Fatalf("studio rebound an existing manager: %v", err)
	}
}

func TestProjectRoutingGlobalSaveAndReplacementRevisions(t *testing.T) {
	s := New(Options{Hub: newFakeHub()})
	var initial, current struct {
		Config projectscomp.SessionRoutingConfig `json:"config"`
	}
	projectTreeRequest(t, s, http.MethodGet, projectscomp.TestHookSessionRoutingRoute, "", 200, &initial)
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects", `{"id":"new","name":"New project"}`, 201, nil)
	projectTreeRequest(t, s, http.MethodGet, projectscomp.TestHookSessionRoutingRoute, "", 200, &current)
	rules := `[{"id":"main","machine_id":"*","pattern":"/work","enabled":true}]`
	replace := func(cfg projectscomp.SessionRoutingConfig, fields string) string {
		return fmt.Sprintf(`{"enabled":true,"project_tree_revision":%q,"ruleset_revision":%d,%s}`,
			cfg.ProjectTreeRevision, *cfg.RulesetRevision, fields)
	}
	projectTreeRequest(t, s, http.MethodPut, projectscomp.TestHookSessionRoutingRoute, replace(current.Config, `"rules":`+rules), 200, nil)
	staleRules := current.Config
	staleRev := *staleRules.RulesetRevision
	staleRules.RulesetRevision = &staleRev
	projectTreeRequest(t, s, http.MethodPut, projectscomp.TestHookSessionRoutingRoute, `{"enabled":true,"auto_triage":true}`, 200, &current)
	if !current.Config.AutoTriage || len(current.Config.Projects) != 1 || len(current.Config.Rules) != 1 {
		t.Fatalf("global save changed projects or rules: %+v", current.Config)
	}
	projectTreeRequest(t, s, http.MethodPut, projectscomp.TestHookSessionRoutingRoute, `{"projects":[]}`, 409, nil)
	projectTreeRequest(t, s, http.MethodPut, projectscomp.TestHookSessionRoutingRoute, `{"rules":[]}`, 409, nil)
	projectTreeRequest(t, s, http.MethodPut, projectscomp.TestHookSessionRoutingRoute, replace(initial.Config, `"projects":[]`), 409, nil)
	projectTreeRequest(t, s, http.MethodPut, projectscomp.TestHookSessionRoutingRoute, replace(staleRules, `"rules":[]`), 409, nil)
	projectTreeRequest(t, s, http.MethodPut, projectscomp.TestHookSessionRoutingRoute, replace(current.Config, `"rules":[]`), 200, &current)
	if len(current.Config.Projects) != 1 || len(current.Config.Rules) != 0 {
		t.Fatalf("rule replacement changed projects: %+v", current.Config)
	}
}

func TestProjectRoutingRepairSharedLegacyLead(t *testing.T) {
	ctx := t.Context()
	s := New(Options{Hub: newFakeHub()})
	store := s.projectStore()
	for _, p := range []assistantwire.ProjectSpec{
		{ID: "alpha", Name: "Alpha", Status: "active", MasterDirectionID: "lead"},
		{ID: "beta", Name: "Beta", Status: "active"},
	} {
		if _, err := store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: p, CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	beta, err := store.GetProject(ctx, "beta")
	if err != nil {
		t.Fatal(err)
	}
	s.projects().TestHookSeedRoutingCache(projectscomp.SessionRoutingConfig{
		Enabled: true,
		Projects: []projectscomp.RoutingProject{
			{ID: "alpha", Name: "Alpha", MasterID: "lead", Enabled: true},
			{ID: "beta", Name: "Beta", MasterID: "lead", Enabled: true, Folders: []string{"/beta"}},
		},
		Rules: []projectscomp.SessionRouteRule{
			{ID: "alpha-rule", MachineID: "*", Pattern: "/alpha", DirectionID: "lead", Enabled: true},
			{ID: "beta-rule", MachineID: "*", Pattern: "/other-beta", ProjectID: "beta", DirectionID: "lead", Enabled: true},
		},
	})
	for range 2 {
		projectTreeRequest(t, s, http.MethodGet, projectscomp.TestHookSessionRoutingRoute, "", 200, nil)
	}
	a, _ := store.GetProject(ctx, "alpha")
	b, _ := store.GetProject(ctx, "beta")
	if a.MasterDirectionID != "lead" || b.MasterDirectionID != beta.MasterDirectionID || b.NodeKey != beta.NodeKey {
		t.Fatalf("repair changed project ownership: alpha=%+v beta=%+v", a, b)
	}
	for folder, manager := range map[string]string{"/alpha": "lead", "/beta": b.MasterDirectionID.String(), "/other-beta": b.MasterDirectionID.String()} {
		got := s.ResolveSessionRoute(ctx, "box", proto.Session{SessionID: "worker", Cwd: folder})
		if got.DirectionID != manager {
			t.Fatalf("folder %s: got %+v, want %s", folder, got, manager)
		}
	}
}

type legacyRoutingReadFailure struct {
	memStore
	fail bool
}

func (m *legacyRoutingReadFailure) Setting(ctx context.Context, key string, into any) (bool, error) {
	if m.fail && key == projectscomp.TestHookSessionRoutingKey {
		return false, errors.New("settings unavailable")
	}
	return m.memStore.Setting(ctx, key, into)
}

func TestProjectRoutingRepairRetriesLegacyRead(t *testing.T) {
	ctx := t.Context()
	st := &legacyRoutingReadFailure{fail: true}
	if err := st.PutSetting(ctx, projectscomp.TestHookSessionRoutingKey, projectscomp.SessionRoutingConfig{Enabled: true,
		GeneralMasterID: "general", Rules: []projectscomp.SessionRouteRule{{ID: "main", MachineID: "*", Pattern: "/work", Enabled: true}},
	}); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: newFakeHub(), Store: func() Store { return st }})
	projectTreeRequest(t, s, http.MethodGet, projectscomp.TestHookSessionRoutingRoute, "", 503, nil)
	var saved projectscomp.SessionRoutingConfig
	if found, err := st.Setting(ctx, projectscomp.TestHookTreeRoutingSettingsKey, &saved); found || err != nil {
		t.Fatalf("migration saved after failed legacy read: %t, %v", found, err)
	}
	st.fail = false
	projectTreeRequest(t, s, http.MethodGet, projectscomp.TestHookSessionRoutingRoute, "", 200, nil)
	if got, _ := s.projects().TestHookProjectRoutingView(ctx, s.sessionRoutingConfig(ctx)); !got.Enabled || got.GeneralMasterID != "general" || len(got.Rules) != 1 {
		t.Fatalf("retry lost legacy routing: %+v", got)
	}
}

func TestProjectRoutingRepairKeepsSharedFolderOrder(t *testing.T) {
	ctx := t.Context()
	st := &memStore{}
	if err := st.PutSetting(ctx, settingsKey, Settings{Leaders: []string{"lead"}}); err != nil {
		t.Fatal(err)
	}
	legacy := projectscomp.SessionRoutingConfig{Enabled: true, Rules: []projectscomp.SessionRouteRule{
		{ID: "main-broad", MachineID: "*", Pattern: "/work", Enabled: true},
		{ID: "lead-rule", MachineID: "box", Pattern: "/work/project", DirectionID: "lead", Enabled: true, Priority: 20},
		{ID: "main-specific", MachineID: "*", Pattern: "/work/project/private", Enabled: true, Priority: 30},
	}}
	if err := st.PutSetting(ctx, projectscomp.TestHookSessionRoutingKey, legacy); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: newFakeHub(), Store: func() Store { return st }})
	if err := s.repairProjectRouting(ctx); err != nil {
		t.Fatal(err)
	}
	subject := testProjectSubject(t, "session", runtimeListID("box", "worker"))
	if _, err := s.projectStore().AssignProject(ctx, subject.Filing(assistantwire.ProjectAssignment{
		State: "held_out", Source: "user", UpdatedAt: time.Now().UTC(),
	}), "owner", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}
	for _, oldV2 := range []bool{false, true} {
		if oldV2 {
			saved := s.sessionRoutingConfig(ctx)
			saved.LegacyRuleOrder = nil
			if err := st.PutSetting(ctx, projectscomp.TestHookTreeRoutingSettingsKey, saved); err != nil {
				t.Fatal(err)
			}
			s.invalidateSessionRouting()
		}
		for folder, rule := range map[string]string{"/work": "main-broad", "/work/project": "lead-rule", "/work/project/private": "main-specific"} {
			got := s.ResolveSessionRoute(ctx, "box", proto.Session{SessionID: "worker", Cwd: folder})
			if got.MatchedRuleID != rule {
				t.Fatalf("old v2=%t, folder %s: got %+v, want %s", oldV2, folder, got, rule)
			}
		}
	}
}

func TestProjectRoutingKeepsKnowledgeBaseFallback(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	f.hello.KB = &KBSettings{}
	st := &memStore{}
	s := New(Options{Hub: f, Store: func() Store { return st }, KB: &KBOptions{Dir: t.TempDir()}})
	t.Cleanup(s.kbEnd)
	if err := s.store().PutSetting(ctx, directionsKey, map[string]*direction{"lead": {Project: "notes"}}); err != nil {
		t.Fatal(err)
	}
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead"} })
	if err := kbEng(t, s).Store.PutProject(&kb.Project{Slug: "notes", Name: "Notes", Status: "active", Dirs: []string{"box:/work/notes"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetSessionRoutingConfig(ctx, projectscomp.SessionRoutingConfig{Enabled: true, KBProjectFallback: true}); err != nil {
		t.Fatal(err)
	}
	got := s.ResolveSessionRoute(ctx, "box", proto.Session{SessionID: "worker", Cwd: "/work/notes"})
	if got.Source != projectscomp.RouteSourceKBProject || got.DirectionID != "lead" {
		t.Fatalf("fallback lost: %+v", got)
	}
}
