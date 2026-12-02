package projectadapt_test

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestProjectSortEvidencePrecedence(t *testing.T) {
	records := []assistantwire.ProjectRecord{
		{ProjectSpec: assistantwire.ProjectSpec{ID: "root", Status: "active"}},
		{ProjectSpec: assistantwire.ProjectSpec{ID: "task", Status: "active"}},
		{ProjectSpec: assistantwire.ProjectSpec{ID: "master", Status: "active", MasterDirectionID: "lead"}},
		{ProjectSpec: assistantwire.ProjectSpec{ID: "binding", Status: "active"}},
		{ProjectSpec: assistantwire.ProjectSpec{ID: "rule", Status: "active", Signals: assistantwire.ProjectSignals{Repos: []string{"/work/app"}}}},
	}
	in := assistantwire.ProjectSortInput{
		Kind: "session", Root: "root", Todos: []assistantwire.ProjectID{"task"},
		Master: "lead", Bindings: []assistantwire.ProjectID{"binding"}, Repos: []string{"/work/app/"}, At: time.Now(),
	}
	for _, tc := range []struct {
		want   assistantwire.ProjectID
		source string
		remove func()
	}{
		{"root", "parent_inherit", func() { in.Root = "" }},
		{"task", "todo_link", func() { in.Todos = nil }},
		{"master", "parent_inherit", func() { in.Master = "" }},
		{"binding", "explicit_binding", func() { in.Bindings = nil }},
		{"rule", "rule", func() { in.Repos = nil }},
	} {
		t.Run(string(tc.want), func(t *testing.T) {
			got := projectadapt.ProposeSort(records, in)
			if got.ProjectID != tc.want || got.Source != tc.source || got.State != "assigned" || got.Reason == "" {
				t.Fatalf("proposal = %+v", got)
			}
			tc.remove()
		})
	}
}

func TestProjectSortRulesAndCandidates(t *testing.T) {
	folder := func(id assistantwire.ProjectID, machine, pattern string, priority int) assistantwire.ProjectRecord {
		return assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
			ID: id, Status: "active",
			Signals: assistantwire.ProjectSignals{Priority: priority, Folders: []assistantwire.ProjectFolder{{MachineID: wireids.MachineID(machine), Pattern: pattern}}},
		}}
	}
	global := folder("global", "*", "~/work/deep", 0)
	local := folder("local", "computer", "~/work", 0)
	longer := folder("longer", "computer", "~/work/deep", 0)
	in := assistantwire.ProjectSortInput{Kind: "session", Machine: "computer", Folder: "/home/real/work/deep/sub",
		Home: "/home/alias", HomeReal: "/home/real", At: time.Now()}
	want := func(id assistantwire.ProjectID, projects ...assistantwire.ProjectRecord) {
		t.Helper()
		if a := projectadapt.ProposeSort(projects, in); a.ProjectID != id || a.State != "assigned" || a.Source != "rule" {
			t.Fatalf("proposal = %+v, want %s", a, id)
		}
	}
	want("local", global, local)
	want("longer", global, local, longer)
	global.Signals.Priority = 1
	want("global", global, local, longer)
	local.Signals.Priority = 1
	local.Signals.Folders[0].MachineID = "*"
	local.Signals.Folders[0].Pattern = global.Signals.Folders[0].Pattern
	got := projectadapt.ProposeSort([]assistantwire.ProjectRecord{local, global, local}, in)
	if got.State != "unassigned" || got.ProjectID != "" || got.Reason == "" ||
		!slices.Equal(got.Candidates, []assistantwire.ProjectID{"global", "local"}) {
		t.Fatalf("ambiguous proposal = %+v", got)
	}
	for _, status := range []string{"archived", "paused", "merged"} {
		local.Status = status
		in.Root, in.Todos, in.Bindings = local.ID, []assistantwire.ProjectID{local.ID}, []assistantwire.ProjectID{local.ID}
		want("global", local, global)
	}
}

func TestProjectSortKeywordAndRepository(t *testing.T) {
	projects := []assistantwire.ProjectRecord{{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active",
		Signals: assistantwire.ProjectSignals{Keywords: []string{"release", "café"}, Repos: []string{"git@git.example.com:example/app.git"}},
	}}}
	for _, tc := range []struct {
		name, kind, title, repo string
		want                    bool
	}{
		{"todo title", "todo", "Prepare RELEASE notes", "", true},
		{"inbox title", "inbox_item", "The Café!", "", true},
		{"substring", "todo", "prerelease released release_notes", "", false},
		{"session title ignored", "session", "release", "", false},
		{"todo repository", "todo", "", "https://git.example.com/example/app", true},
		{"different repository", "todo", "", "https://git.example.com/example/app-other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := assistantwire.ProjectSortInput{Kind: tc.kind, Title: tc.title, Repos: []string{tc.repo}, At: time.Now()}
			got := projectadapt.ProposeSort(projects, in)
			if (got.ProjectID == "work") != tc.want || got.Reason == "" || got.Source != "rule" {
				t.Fatalf("proposal = %+v", got)
			}
		})
	}
}

func TestProjectSortDecisionsAreIdempotent(t *testing.T) {
	at := time.Now()
	proposal := assistantwire.ProjectAssignment{SubjectKind: "todo", SubjectID: "todo-1", State: "unassigned",
		Source: "rule", Reason: "matched a project signal", Candidates: []assistantwire.ProjectID{"one", "two"}, UpdatedAt: at}
	first, err := projectadapt.ApplySort(nil, proposal)
	if err != nil || !first.Changed {
		t.Fatalf("initial: %+v, %v", first, err)
	}
	proposal.UpdatedAt = at.Add(time.Minute)
	next, err := projectadapt.ApplySort(&first.Assignment, proposal)
	if err != nil || next.Changed || !next.Assignment.UpdatedAt.Equal(at) {
		t.Fatalf("identical: %+v, %v", next, err)
	}
	proposal.Candidates[1] = "three"
	next, err = projectadapt.ApplySort(&first.Assignment, proposal)
	if err != nil || !next.Changed || !slices.Equal(next.Assignment.Candidates, []assistantwire.ProjectID{"one", "three"}) {
		t.Fatalf("changed candidates: %+v, %v", next, err)
	}
	locked := first.Assignment
	locked.State, locked.Source, locked.Locked, locked.Candidates = "held_out", "user", true, nil
	next, err = projectadapt.ApplySort(&locked, proposal)
	if err != nil || next.Changed || next.Assignment.State != "held_out" {
		t.Fatalf("locked: %+v, %v", next, err)
	}
	proposal.Candidates = nil
	next, err = projectadapt.ApplySort(nil, proposal)
	if err != nil || next.Changed {
		t.Fatalf("no evidence: %+v, %v", next, err)
	}
	next, err = projectadapt.ApplySort(&first.Assignment, proposal)
	if err != nil || !next.Changed || len(next.Assignment.Candidates) != 0 {
		t.Fatalf("removed evidence: %+v, %v", next, err)
	}
}
