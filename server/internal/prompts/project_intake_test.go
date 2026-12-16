package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectIntakeGoldens(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		t.Run(lang, func(t *testing.T) {
			got := RenderProjectIntake(ProjectIntake{Language: lang, ProjectID: "persona-core", Project: "Persona core",
				Issues: []ProjectIntakeIssue{
					{ID: "todo-1", Title: "Sidebar collapses on resize", Notes: "Seen on narrow windows."},
					{ID: "todo-2", Title: "Per-project permissions"},
				},
				Streams: []ProjectIntakeStream{{ID: "ps-1", Name: "Sidebar", Description: "Navigation and layout"}},
				More:    3,
			})
			path := filepath.Join("testdata", "project_intake."+lang+".golden")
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
				t.Fatalf("%s differs from golden:\n%s", lang, got)
			}
			for _, required := range []string{"todo-1", "todo-2", "ps-1", "project_stream_id", "project_stream_create", "task_plan", "3"} {
				if !strings.Contains(got, required) {
					t.Fatalf("missing %q", required)
				}
			}
		})
	}
	empty := RenderProjectIntake(ProjectIntake{Language: "en", ProjectID: "p", Project: "P", Issues: []ProjectIntakeIssue{{ID: "t", Title: "T"}}})
	if !strings.Contains(empty, "(no directions yet)") || strings.Contains(empty, "more unclaimed") {
		t.Fatalf("no streams, nothing more:\n%s", empty)
	}
}
