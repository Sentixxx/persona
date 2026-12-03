package assistant

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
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
	legacy := SessionRoutingConfig{
		Enabled: true, GeneralMasterID: "lead-general", MasterEscalations: map[string][]string{"lead-folder": {"main-chat"}},
		Projects: []RoutingProject{{ID: "planned", Name: "Planned", Folders: []string{"/work/planned"}, MasterID: "lead-explicit", Enabled: true}},
		Rules:    []SessionRouteRule{{ID: "r_1", MachineID: "box", Pattern: "~/work", DirectionID: "lead-folder", PoolID: "fast", Enabled: true, Priority: 20}},
	}
	if err := st.PutSetting(ctx, sessionRoutingKey, legacy); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: newFakeHub(), Store: func() Store { return st }})
	route := func(session string) SessionRouteResolution {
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
		Config   SessionRoutingConfig `json:"config"`
		Projects []routedProjectView  `json:"projects"`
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
	body := `{"enabled":true,"general_master_id":"lead-general","projects":[{"id":"planned","name":"Edited","master_id":"lead-explicit","folders":["/work/edited"],"enabled":true}],"rules":[]}`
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
	var unchanged SessionRoutingConfig
	if found, err := st.Setting(ctx, sessionRoutingKey, &unchanged); err != nil || !found || len(unchanged.Projects) != 1 || unchanged.Projects[0].Name != "Planned" {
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
	s.sessionRouting.loaded = true
	s.sessionRouting.stored = SessionRoutingConfig{Projects: []RoutingProject{{ID: "same", Name: "Legacy", MasterID: "lead", Enabled: true}}}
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
	if _, err := s.SetSessionRoutingConfig(ctx, SessionRoutingConfig{Projects: []RoutingProject{
		{ID: string(original.ID), Name: original.Name, MasterID: "lead", Enabled: true},
	}}); !errors.Is(err, db.ErrProjectManagerBound) {
		t.Fatalf("studio rebound an existing manager: %v", err)
	}
}
