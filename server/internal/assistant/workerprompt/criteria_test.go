package workerprompt

import (
	"slices"
	"testing"
)

func TestWorkerPromptCriteria(t *testing.T) {
	task := struct {
		Prompt, Context string
		DoneWhen        []string
	}{
		Prompt: "Inspect the regression.\n1. **Summarize the root cause**.\n- [x] Include the   `go test` output!\n\n" +
			"For the closeout, cite the exact command that reproduced\n the original failure; include other observations if relevant.\n" +
			"Do not copy the existing report into the issue. Run the original checks on Linux.",
		Context: "１、__列出受影响的调用路径__。\nObserved: reproduced during an unrelated run.", // i18n-ignore: assignment text supplied by the caller
		DoneWhen: []string{
			"Summarize the root cause",
			"2) Include the go test output.",
			"cite the exact command that reproduced the original failure.",
			"列出受影响的调用路径！", // i18n-ignore: criterion supplied by the caller
			"reproduced",
			"copy the existing report into the issue",
			"Run the original checks",
			"Run the original checks on macOS.",
		},
	}
	original := slices.Clone(task.DoneWhen)
	want := original[4:]
	if got := Criteria(task.Prompt, task.Context, task.DoneWhen); !slices.Equal(got, want) {
		t.Fatalf("criteria = %q, want %q", got, want)
	}
	if !slices.Equal(task.DoneWhen, original) {
		t.Fatalf("original criteria were changed: %q", task.DoneWhen)
	}
}
