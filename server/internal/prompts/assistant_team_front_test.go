package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func teamFrontGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("%s differs from golden:\n%s", name, got)
	}
}

func TestTeamFrontGoldens(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		t.Run(lang, func(t *testing.T) {
			got := RenderTeamFront(TeamFront{Language: lang,
				Projects: []TeamFrontProject{{ID: "proj-example", Title: "Example project"}},
				Routes:   []TeamFrontRoute{{Key: "main", State: "idle", Last: "Opened two research tasks."}},
				Open:     []TeamFrontDirective{{Route: "main", State: "dispatched", Brief: "Compare the two API pools."}},
				Todos:    []TeamFrontTodo{{Title: "Compare API pools", State: "in_progress"}},
				Summary:  "The owner asked about streaming support."})
			teamFrontGolden(t, "team_front."+lang, got)
			for _, want := range []string{"<persona-control>", `"op":"delegate"`, `"op":"ask_user"`, "project:proj-example", "Compare the two API pools.", "streaming support"} {
				if !strings.Contains(got, want) {
					t.Fatalf("missing %q", want)
				}
			}
			if strings.Contains(got, "research/api-pool") {
				t.Fatal("new routes are described while the harness policy is off")
			}
			if !strings.Contains(RenderTeamFront(TeamFront{Language: lang, NewRoutes: true}), "research/api-pool") {
				t.Fatal("new routes are not described while the harness policy is on")
			}
			report := RenderTeamFrontReport(TeamFrontReport{Language: lang, Route: "main", Status: "done", Text: "Both pools stream.", Links: []string{"https://example.com/pr/1"}, Cut: true})
			teamFrontGolden(t, "team_front_report."+lang, report)
			answer := RenderTeamFrontAnswer(TeamFrontAnswer{Language: lang, Question: "Which pool?", Answer: "The first one"})
			teamFrontGolden(t, "team_front_answer."+lang, answer)
			delegate := RenderTeamDelegate(TeamDelegate{Language: lang, Brief: "Compare the two API pools.", Intent: "readonly", TodoID: "todo-example"})
			teamFrontGolden(t, "team_delegate."+lang, delegate)
			if !strings.HasSuffix(delegate, "Compare the two API pools.") || strings.Contains(delegate, "{{") {
				t.Fatalf("delegate = %q", delegate)
			}
			summary := RenderTeamFrontSummary(TeamFrontSummary{Language: lang, Previous: "The owner compares API pools.",
				Lines: []TeamFrontLine{{Who: "owner", Text: "Which one streams?"}, {Who: "Persona", Text: "Both do."}}})
			teamFrontGolden(t, "team_front_summary."+lang, summary)
			fix := RenderTeamFrontFix(TeamFrontFix{Language: lang, Problems: []string{`directive 0 (d1): brief is required`}})
			teamFrontGolden(t, "team_front_fix."+lang, fix)
		})
	}
}

// The front's own empty state renders without stray headings.
func TestTeamFrontEmptyState(t *testing.T) {
	got := RenderTeamFront(TeamFront{Language: "en"})
	for _, absent := range []string{"Projects you can delegate to", "Directives still in progress", "To-dos the main", "Summary of the earlier"} {
		if strings.Contains(got, absent) {
			t.Fatalf("an empty state shows %q", absent)
		}
	}
}
