package prompts

import (
	"os"
	"strings"
	"testing"
)

func TestProjectIssueLanguages(t *testing.T) {
	var replies strings.Builder
	for _, language := range []string{"en", "zh-Hans", "ja"} {
		for _, master := range []bool{true, false} {
			replies.WriteString("[" + language + "]\n")
			replies.WriteString(RenderProjectIssue(ProjectIssue{
				Language: language, ID: "todo_1", Project: "Alpha", Title: "Restore reminders",
				Notes: "A reminder must survive a restart.", Criteria: []string{"The restart test passes"},
				Instruction: "Check the first reminder after startup.", Master: master,
			}))
			replies.WriteString("\n")
		}
	}
	const path = "testdata/project_issue.golden"
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, []byte(replies.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil || string(want) != replies.String() {
		t.Fatalf("Project Issue hand-off prompt differs from its golden (%v)", err)
	}
}
