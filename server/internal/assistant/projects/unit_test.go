package projects

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeRoutingModel struct {
	reply string
	err   error
	calls int
}

func (f *fakeRoutingModel) JSON(_ context.Context, _, _ string, out any) error {
	f.calls++
	if f.err != nil {
		return f.err
	}
	return json.Unmarshal([]byte(f.reply), out)
}

func testProjectSubject(t *testing.T, kind, id string) db.ProjectSubject {
	t.Helper()
	subject, err := db.ResolveProjectSubject(kind, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

func TestProjectBookSessionWritesRequireResolvedSubject(t *testing.T) {
	var b ProjectBook
	ctx := t.Context()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	proposed := assistantwire.ProjectAssignment{SubjectKind: "session", SubjectID: `["old-mac","session"]`,
		State: "held_out", Source: "user", Locked: true, UpdatedAt: at}
	plan := func([]assistantwire.ProjectID) ([]assistantwire.ProjectRecord, map[string]string) { return nil, nil }
	importFiling := func(marker string, filing db.ProjectFiling) error {
		return b.ImportProjects(ctx, marker, plan, func([]assistantwire.ProjectRecord) []db.ProjectFiling {
			return []db.ProjectFiling{filing}
		})
	}
	if _, err := b.AssignProject(ctx, (db.ProjectSubject{}).Filing(proposed), "owner", projectadapt.Apply); !errors.Is(err, db.ErrProjectSubject) {
		t.Fatalf("assignment accepted an unresolved subject: %v", err)
	}
	if err := importFiling("unresolved", (db.ProjectSubject{}).Filing(proposed)); err == nil {
		t.Fatal("import accepted an unresolved subject")
	}
	resolver := func(string) (string, []string) { return "mac", []string{"old-mac"} }
	key, err := db.ResolveProjectSubject("session", string(proposed.SubjectID), resolver)
	if err != nil {
		t.Fatal(err)
	}
	change, err := b.AssignProject(ctx, key.Filing(proposed), "owner", func(_ *assistantwire.ProjectAssignment, a assistantwire.ProjectAssignment) (assistantwire.ProjectAssignmentChange, error) {
		// Even a decision that tries to retarget the write has to use the resolved key.
		a.SubjectID = proposed.SubjectID
		return assistantwire.ProjectAssignmentChange{Assignment: a, Changed: true}, nil
	})
	if err != nil || change.Assignment.SubjectID != `["mac","session"]` {
		t.Fatalf("assignment bypassed the resolved key: %+v, %v", change, err)
	}
	importKey, err := db.ResolveProjectSubject("session", `["old-mac","imported"]`, resolver)
	if err != nil {
		t.Fatal(err)
	}
	if err := importFiling("resolved", importKey.Filing(proposed)); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.assignments[[2]string{"session", `["mac","imported"]`}]; !ok || len(b.assignments) != 2 {
		t.Fatalf("import bypassed the resolved key: %v", b.assignments)
	}
}

func TestProjectBookImportRollsBackInvalidFilings(t *testing.T) {
	ctx := t.Context()
	at := time.Now().UTC()
	p := assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Name: "Work", Status: "active"}, CreatedAt: at}
	plan := func([]assistantwire.ProjectID) ([]assistantwire.ProjectRecord, map[string]string) {
		return []assistantwire.ProjectRecord{p}, map[string]string{"collision": "project.id_conflict"}
	}
	valid := assistantwire.ProjectAssignment{SubjectKind: "todo", SubjectID: "valid", State: "assigned", ProjectID: p.ID,
		Source: "import", Locked: true, UpdatedAt: at}
	for name, mutate := range map[string]func(*assistantwire.ProjectAssignment){
		"empty subject":    func(a *assistantwire.ProjectAssignment) { a.SubjectID = "" },
		"unknown kind":     func(a *assistantwire.ProjectAssignment) { a.SubjectKind = "invalid" },
		"owner unlocked":   func(a *assistantwire.ProjectAssignment) { a.Source, a.Locked = "user", false },
		"missing project":  func(a *assistantwire.ProjectAssignment) { a.ProjectID = "missing" },
		"invalid reason":   func(a *assistantwire.ProjectAssignment) { a.Reason = "\x00" },
		"unlocked holdout": func(a *assistantwire.ProjectAssignment) { a.State, a.ProjectID, a.Locked = "held_out", "", false },
	} {
		t.Run(name, func(t *testing.T) {
			var b ProjectBook
			bad := valid
			bad.SubjectID = "bad"
			mutate(&bad)
			key := testProjectSubject(t, valid.SubjectKind, string(valid.SubjectID))
			badKey, _ := db.ResolveProjectSubject(bad.SubjectKind, string(bad.SubjectID), nil)
			if err := b.ImportProjects(ctx, projectImportMarker, plan, func([]assistantwire.ProjectRecord) []db.ProjectFiling {
				return []db.ProjectFiling{key.Filing(valid), badKey.Filing(bad)}
			}); err == nil {
				t.Fatal("expected an invalid import to fail")
			}
			if len(b.projects)+len(b.assignments)+len(b.events)+len(b.imports) != 0 {
				t.Fatal("failed import left partial data")
			}
			if err := b.ImportProjects(ctx, projectImportMarker, plan, func([]assistantwire.ProjectRecord) []db.ProjectFiling {
				return []db.ProjectFiling{key.Filing(valid)}
			}); err != nil {
				t.Fatal(err)
			}
			if len(b.events) != 1 || b.imports[projectImportMarker]["collision"] != "project.id_conflict" {
				t.Fatal("retry did not commit the assignment, event and failure reason")
			}
		})
	}
}

func TestProjectRuleWarningLinkedHomes(t *testing.T) {
	projects := []assistantwire.ProjectRecord{
		{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active"}},
		{ProjectSpec: assistantwire.ProjectSpec{ID: "target", Status: "active"}},
	}
	projectRule := func(id assistantwire.ProjectRuleID, priority int64, target assistantwire.ProjectID,
		conditions assistantwire.ProjectRuleConditions, kind string,
	) assistantwire.ProjectRule {
		return assistantwire.ProjectRule{ID: id, Priority: priority, ProjectRuleSpec: assistantwire.ProjectRuleSpec{
			Enabled: true, ProjectID: target, SubjectKinds: []string{kind}, Conditions: conditions,
		}}
	}
	earlier := projectRule("earlier", 1, "work", assistantwire.ProjectRuleConditions{
		Folders: []assistantwire.ProjectFolder{{MachineID: "*", Pattern: "/mnt/home"}},
	}, "session")
	later := projectRule("later", 2, "target", assistantwire.ProjectRuleConditions{
		Folders: []assistantwire.ProjectFolder{{MachineID: "host", Pattern: "/mnt/home/user/code"}},
	}, "session")
	homes := map[string][2]string{"host": {"/home/user", "/mnt/home/user"}}
	rules := []assistantwire.ProjectRule{earlier, later}
	warnings, err := projectadapt.ProjectRuleWarnings(normalizeProjectWarningFolders(rules, homes), projects)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("linked-home rule was reported shadowed: %+v, %v", warnings, err)
	}
	got, err := projectadapt.EvaluateProjectRules(rules, projects, assistantwire.ProjectRuleAttributes{
		Kind: "session", Machine: "host", Folder: "/mnt/home/user/code/subdir",
	}, homes["host"][0], homes["host"][1], false)
	if err != nil || got.MatchedRule == nil || got.MatchedRule.ID != later.ID {
		t.Fatalf("linked-home match = %+v, %v", got, err)
	}
	rules[0].Conditions.Folders[0].Pattern = "~/code"
	warnings, err = projectadapt.ProjectRuleWarnings(normalizeProjectWarningFolders(rules, homes), projects)
	if err != nil || len(warnings) != 1 || warnings[0].ShadowedBy != earlier.ID {
		t.Fatalf("equivalent home names weren't recognized: %+v, %v", warnings, err)
	}
}

func TestCleanSessionRoutingConfigValidation(t *testing.T) {
	if _, err := cleanSessionRoutingConfig(SessionRoutingConfig{
		Enabled: true,
		Rules:   []SessionRouteRule{{MachineID: "*", Pattern: "/", DirectionID: "lead-1", Enabled: true}},
	}); err == nil {
		t.Fatal("expected bare / pattern to be rejected")
	}

	if _, err := cleanSessionRoutingConfig(SessionRoutingConfig{
		Enabled: true,
		Rules: []SessionRouteRule{
			{MachineID: "*", Pattern: "/work/persona", DirectionID: "lead-1", Enabled: true},
			{MachineID: "*", Pattern: "/work/persona/", DirectionID: "lead-2", Enabled: true},
		},
	}); err == nil {
		t.Fatal("expected duplicate (machine, pattern) rule to be rejected")
	}

	got, err := cleanSessionRoutingConfig(SessionRoutingConfig{
		Enabled:            true,
		HideRoutedFromMain: true,
		AutoTriage:         true,
		Rules: []SessionRouteRule{
			{Pattern: "/work/persona/", DirectionID: "lead-1", Enabled: true, Priority: 10},
		},
	})
	if err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if len(got.Rules) != 1 || got.Rules[0].MachineID != "*" || got.Rules[0].Pattern != "/work/persona" || got.Rules[0].ID == "" {
		t.Fatalf("unexpected cleaned rules: %+v", got.Rules)
	}
}

func TestClassifySessionRoutingWithGuardrails(t *testing.T) {
	now := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	masters := []routedLeaderSummary{
		{ID: "lead-core", Name: "Persona Core", Project: "persona"},
		{ID: "lead-ended", Name: "Old", Ended: true},
	}
	sess := proto.Session{
		SessionID: "s-ambiguous",
		Title:     "Fix CI race in persona",
		Cwd:       "/home/dev",
		State:     proto.StateUnread,
		LastText:  "Found a race in server/internal/assistant",
		UpdatedAt: now,
	}

	// Level-1.5 picks valid active master + Level-2 assigns category/topic/action.
	m1 := &fakeRoutingModel{
		reply: `{"direction_id":"lead-core","category":"bugfix","topic":"race-condition","urgency":"high","action":"notify_master","summary":"Race found in assistant"}`,
	}
	rec, err := classifySessionRoutingWith(context.Background(), m1, "Chinese", "box", sess, "", masters, now)
	if err != nil {
		t.Fatalf("classifySessionRoutingWith: %v", err)
	}
	if rec.DirectionID != "lead-core" || rec.Category != TriageCategoryBugfix || rec.Topic != "race-condition" || rec.Action != TriageActionNotifyMaster {
		t.Fatalf("unexpected classification: %+v", rec)
	}

	// Hallucinated or ended direction_id is strictly rejected (falls back to Main "").
	m2 := &fakeRoutingModel{
		reply: `{"direction_id":"lead-ended","category":"bogus","topic":"t","urgency":"bogus","action":"bogus","summary":"ignored"}`,
	}
	rec2, err := classifySessionRoutingWith(context.Background(), m2, "English", "box", sess, "", masters, now)
	if err != nil {
		t.Fatalf("classifySessionRoutingWith(hallucinated): %v", err)
	}
	if rec2.DirectionID != "" {
		t.Fatalf("expected ended/invalid direction_id to be rejected, got %q", rec2.DirectionID)
	}
	if rec2.Category != TriageCategoryFeature || rec2.Urgency != TriageUrgencyNormal || rec2.Action != TriageActionNotifyMaster {
		t.Fatalf("expected closed-set fallback defaults, got %+v", rec2)
	}

	// Pre-assigned Level-1 master cannot be overwritten by model output.
	m3 := &fakeRoutingModel{
		reply: `{"direction_id":"other","category":"review_ci","topic":"pr-check","urgency":"high","action":"escalate_main","summary":"Needs user release approval"}`,
	}
	rec3, err := classifySessionRoutingWith(context.Background(), m3, "English", "box", sess, "lead-core", masters, now)
	if err != nil {
		t.Fatalf("classifySessionRoutingWith(preAssigned): %v", err)
	}
	if rec3.DirectionID != "lead-core" || rec3.Action != TriageActionEscalateMain {
		t.Fatalf("expected pre-assigned master preserved and escalate_main kept, got %+v", rec3)
	}
}
