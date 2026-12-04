package projectadapt_test

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
)

func projectRule(id string, priority int64, project assistantwire.ProjectID, conditions assistantwire.ProjectRuleConditions, kinds ...string) assistantwire.ProjectRule {
	return assistantwire.ProjectRule{ID: assistantwire.ProjectRuleID(id), Priority: priority, ProjectRuleSpec: assistantwire.ProjectRuleSpec{
		Enabled: true, ProjectID: project, SubjectKinds: kinds, Conditions: conditions,
	}}
}

func activeProject(id assistantwire.ProjectID) assistantwire.ProjectRecord {
	return assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: id, Status: "active"}}
}

func TestProjectRuleValidation(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		conditions assistantwire.ProjectRuleConditions
		valid      bool
	}{
		{"keyword", "todo", assistantwire.ProjectRuleConditions{Keywords: []string{"release"}}, true},
		{"empty", "todo", assistantwire.ProjectRuleConditions{}, false},
		{"unknown kind", "agent", assistantwire.ProjectRuleConditions{Keywords: []string{"release"}}, false},
		{"empty keyword", "todo", assistantwire.ProjectRuleConditions{Keywords: []string{" "}}, false},
		{"invalid folder", "session", assistantwire.ProjectRuleConditions{Folders: []assistantwire.ProjectFolder{{MachineID: "*", Pattern: "/*"}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := projectadapt.NormalizeProjectRule(projectRule("rule", 0, "work", tc.conditions, tc.kind))
			if (err == nil) != tc.valid {
				t.Fatalf("validation = %v", err)
			}
		})
	}
	first := projectRule("one", 1, "work", assistantwire.ProjectRuleConditions{Keywords: []string{"release"}}, "session")
	second := first
	second.ID = "two"
	if err := projectadapt.ValidateProjectRules([]assistantwire.ProjectRule{first, second}); err == nil {
		t.Fatal("accepted duplicate priority")
	}
}

func TestProjectRuleOrder(t *testing.T) {
	terms := assistantwire.ProjectRuleConditions{Keywords: []string{"release"}}
	projects := []assistantwire.ProjectRecord{activeProject("one"), activeProject("two"), activeProject("three")}
	for _, tc := range []struct {
		name, status, kind, expected string
		enabled, locked              bool
		trace                        []string
	}{
		{"first", "active", "session", "a", true, false, []string{"matched"}},
		{"paused", "paused", "session", "b", true, false, []string{"inactive_target", "matched"}},
		{"archived", "archived", "session", "b", true, false, []string{"inactive_target", "matched"}},
		{"merged", "merged", "session", "b", true, false, []string{"inactive_target", "matched"}},
		{"disabled", "active", "session", "b", false, false, []string{"disabled", "matched"}},
		{"different kind", "active", "todo", "c", true, false, []string{"subject_kind", "subject_kind", "matched"}},
		{"locked", "active", "session", "", true, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			projects[0].Status = tc.status
			first := projectRule("a", -1, "one", terms, "session")
			first.Enabled = tc.enabled
			rules := []assistantwire.ProjectRule{projectRule("c", 8, "three", terms, "todo"), projectRule("b", 0, "two", terms, "session"), first}
			result, err := projectadapt.EvaluateProjectRules(rules, projects, assistantwire.ProjectRuleAttributes{Kind: tc.kind, Title: "Release"}, "", "", tc.locked)
			if err != nil {
				t.Fatal(err)
			}
			var id string
			if result.MatchedRule != nil {
				id = string(result.MatchedRule.ID)
			}
			var trace []string
			for _, e := range result.Evaluated {
				trace = append(trace, e.Reason)
			}
			if id != tc.expected || !slices.Equal(trace, tc.trace) {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func TestProjectRuleConditions(t *testing.T) {
	terms := assistantwire.ProjectRuleConditions{
		Folders:  []assistantwire.ProjectFolder{{MachineID: "host", Pattern: "~/work"}, {MachineID: "*", Pattern: "/opt/work"}},
		Repos:    []string{"/work/app", "git@git.example.org:example/app.git"},
		Keywords: []string{"release", "café"},
		Channels: []string{"github:example/app#12", "feishu:chat", "mail:sender@example.org", "subscription:notice"},
	}
	rules := []assistantwire.ProjectRule{projectRule("rule", 0, "work", terms, "session")}
	for _, tc := range []struct {
		name, machine, folder, repo, title, summary, channel string
		missed                                               []string
	}{
		{"home and remote", "host", "/home/real/work/app", "https://git.example.org/example/app", "", "The Café!", "github:example/app#12", nil},
		{"wildcard machine and repo root", "other", "/opt/work/app", "/work/app/", "Release notes", "", "feishu:chat", nil},
		{"mail case", "host", "~/work", "/work/app", "release", "", "mail:SENDER@example.org", nil},
		{"subscription", "host", "~/work", "/work/app", "release", "", "subscription:notice", nil},
		{"machine required", "other", "/home/real/work", "/work/app", "release", "", "subscription:notice", []string{"folders"}},
		{"whole words", "host", "~/work", "/work/app", "prerelease released release_notes", "", "subscription:notice", []string{"keywords"}},
		{"exact repo and channel", "host", "~/work", "/work/application", "release", "", "github:example/app#13", []string{"repos", "channels"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := assistantwire.ProjectRuleAttributes{Kind: "session", Machine: tc.machine, Folder: tc.folder, Repos: []string{tc.repo},
				Title: tc.title, Summary: tc.summary, Channels: []string{tc.channel}}
			result, err := projectadapt.EvaluateProjectRules(rules, []assistantwire.ProjectRecord{activeProject("work")}, a, "/home/link", "/home/real", false)
			if err != nil {
				t.Fatal(err)
			}
			if tc.missed == nil {
				filing := projectadapt.ProposeRuleFiling(result)
				if filing.Source != "rule" || filing.State != "assigned" || filing.ProjectID != "work" ||
					filing.Reason != "rule rule: folders, repos, channels, keywords" {
					t.Fatalf("filing = %+v, result = %+v", filing, result)
				}
			} else if result.MatchedRule != nil || len(result.Evaluated) != 1 || !slices.Equal(result.Evaluated[0].Conditions, tc.missed) {
				t.Fatalf("result = %+v, wanted misses %v", result, tc.missed)
			}
		})
	}
}

func TestProjectRuleWarnings(t *testing.T) {
	earlier := projectRule("earlier", 1, "work", assistantwire.ProjectRuleConditions{
		Folders:  []assistantwire.ProjectFolder{{MachineID: "*", Pattern: "~/projects"}},
		Keywords: []string{"release", "build"},
	}, "session", "todo")
	for _, tc := range []struct {
		name, machine, pattern, kind, title, status string
		enabled, shadowed                           bool
	}{
		{"broader", "host", "~/projects/app", "session", "release notes", "active", true, true},
		{"different machine and folder", "host", "~/other", "session", "release", "active", true, false},
		{"different kind", "*", "~/projects", "inbox_item", "release", "active", true, false},
		{"inactive earlier", "*", "~/projects", "session", "release", "paused", true, false},
		{"disabled earlier", "*", "~/projects", "session", "release", "active", false, false},
		{"broader later", "*", "~/projects", "session", "", "active", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := activeProject("work")
			p.Status, earlier.Enabled = tc.status, tc.enabled
			terms := assistantwire.ProjectRuleConditions{Folders: []assistantwire.ProjectFolder{{MachineID: "host", Pattern: tc.pattern}}}
			if tc.title != "" {
				terms.Keywords = []string{tc.title}
			}
			later := projectRule("later", 2, "target", terms, tc.kind)
			warnings, err := projectadapt.ProjectRuleWarnings([]assistantwire.ProjectRule{later, earlier}, []assistantwire.ProjectRecord{p, activeProject("target")})
			if err != nil {
				t.Fatal(err)
			}
			wantReason := ""
			if tc.shadowed {
				wantReason = "shadowed"
			} else if p.Status != "active" {
				wantReason = "inactive_target"
			}
			if wantReason == "" && len(warnings) != 0 || wantReason != "" && (len(warnings) != 1 || warnings[0].Reason != wantReason) {
				t.Fatalf("warnings = %+v, want %q", warnings, wantReason)
			}
		})
	}
}

func TestEffectiveProject(t *testing.T) {
	assigned := func(id assistantwire.ProjectID) assistantwire.ProjectAssignment {
		return assistantwire.ProjectAssignment{ProjectID: id, State: "assigned", Source: "user"}
	}
	unassigned := assistantwire.ProjectAssignment{State: "unassigned"}
	held := assistantwire.ProjectAssignment{State: "held_out", Locked: true}
	suggested := assistantwire.ProjectAssignment{ProjectID: "suggested", State: "suggested"}
	nearest, root, todo := assigned("nearest"), assigned("root"), assigned("todo")
	for _, tc := range []struct {
		name, path string
		own        assistantwire.ProjectAssignment
		ancestors  []assistantwire.ProjectAssignment
		todo       assistantwire.ProjectAssignment
		expected   assistantwire.ProjectID
	}{
		{"own", "own", assigned("own"), []assistantwire.ProjectAssignment{nearest}, todo, "own"},
		{"nearest", "ancestor", unassigned, []assistantwire.ProjectAssignment{suggested, nearest, root}, todo, "nearest"},
		{"todo", "todo", unassigned, []assistantwire.ProjectAssignment{unassigned}, todo, "todo"},
		{"held out", "held_out", held, []assistantwire.ProjectAssignment{nearest}, todo, ""},
		{"held out ancestor", "", unassigned, []assistantwire.ProjectAssignment{held, root}, unassigned, ""},
		{"none", "", unassigned, []assistantwire.ProjectAssignment{suggested}, unassigned, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := projectadapt.EffectiveProject(tc.own, tc.ancestors, tc.todo)
			if tc.path == "" && got != nil || tc.path != "" && (got == nil || got.Path != tc.path || got.ProjectID != tc.expected) {
				t.Fatalf("effective = %+v", got)
			}
		})
	}
}

func TestProjectRuleRepoNormalization(t *testing.T) {
	forms := []string{
		"github.com/example/project",
		"github.com/example/project.git",
		"https://github.com/example/project",
		"https://github.com/example/project.git",
		"git@" + "github.com:example/project.git",
		"ssh://git@" + "github.com/example/project.git",
	}
	projects := []assistantwire.ProjectRecord{activeProject("work"), activeProject("shadowed")}
	for _, ruleRepo := range forms {
		rules := []assistantwire.ProjectRule{
			projectRule("remote", 1, "work", assistantwire.ProjectRuleConditions{Repos: []string{ruleRepo}}, "session"),
		}
		for _, subjectRepo := range forms {
			got, err := projectadapt.EvaluateProjectRules(rules, projects, assistantwire.ProjectRuleAttributes{
				Kind: "session", Repos: []string{subjectRepo},
			}, "", "", false)
			if err != nil || got.MatchedRule == nil || got.MatchedRule.ID != "remote" {
				t.Fatalf("rule %q vs subject %q = %+v, %v", ruleRepo, subjectRepo, got, err)
			}
		}
	}
	warnings, err := projectadapt.ProjectRuleWarnings([]assistantwire.ProjectRule{
		projectRule("earlier", 1, "work", assistantwire.ProjectRuleConditions{Repos: []string{"git@" + "github.com:example/project.git"}}, "session"),
		projectRule("later", 2, "shadowed", assistantwire.ProjectRuleConditions{Repos: []string{"github.com/example/project"}}, "session"),
	}, projects)
	if err != nil || len(warnings) != 1 || warnings[0].Reason != "shadowed" || warnings[0].ShadowedBy != "earlier" {
		t.Fatalf("equivalent remotes were not detected as shadowed: %+v, %v", warnings, err)
	}
}

func TestProjectSortDecisionsAreIdempotent(t *testing.T) {
	at := time.Now()
	proposal := assistantwire.ProjectAssignment{SubjectKind: "todo", SubjectID: "todo-1", State: "assigned",
		ProjectID: "work", Source: "rule", Reason: "rule sample: keywords", UpdatedAt: at}
	first, err := projectadapt.ApplySort(nil, proposal)
	if err != nil || !first.Changed {
		t.Fatalf("initial: %+v, %v", first, err)
	}
	proposal.UpdatedAt = at.Add(time.Minute)
	next, err := projectadapt.ApplySort(&first.Assignment, proposal)
	if err != nil || next.Changed || !next.Assignment.UpdatedAt.Equal(at) {
		t.Fatalf("identical: %+v, %v", next, err)
	}
	locked := first.Assignment
	locked.State, locked.Source, locked.Locked, locked.ProjectID = "held_out", "user", true, ""
	next, err = projectadapt.ApplySort(&locked, proposal)
	if err != nil || next.Changed || next.Assignment.State != "held_out" {
		t.Fatalf("locked: %+v, %v", next, err)
	}
	proposal.State, proposal.ProjectID, proposal.Reason = "unassigned", "", ""
	next, err = projectadapt.ApplySort(nil, proposal)
	if err != nil || next.Changed {
		t.Fatalf("no match on new subject: %+v, %v", next, err)
	}
	next, err = projectadapt.ApplySort(&first.Assignment, proposal)
	if err != nil || !next.Changed || next.Assignment.State != "unassigned" {
		t.Fatalf("no longer matches: %+v, %v", next, err)
	}
}

func TestProjectSortPreservesExplicitTodoBinding(t *testing.T) {
	at := time.Now()
	current := assistantwire.ProjectAssignment{SubjectKind: "todo", SubjectID: "todo-1", State: "assigned", ProjectID: "work", Source: "explicit_binding", UpdatedAt: at}
	for _, target := range []assistantwire.ProjectID{"", "other"} {
		proposal := current
		proposal.ProjectID, proposal.Source = target, "rule"
		if target == "" {
			proposal.State = "unassigned"
		}
		got, err := projectadapt.ApplySort(&current, proposal)
		if err != nil || got.Changed || got.Assignment.ProjectID != current.ProjectID {
			t.Fatalf("explicit binding replaced by sort: %+v, %v", got, err)
		}
	}
}
