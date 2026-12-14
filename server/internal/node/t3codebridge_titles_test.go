package node

import (
	"context"
	"slices"
	"strings"
	"testing"
)

const t3codeTaskPrompt = "<persona-context kind=\"context\" title=\"To-do · Login retries\" url=\"\">\nRetries fail after a timeout.\n" +
	"</persona-context>\n\nFix the login retry\nand add a test"

func TestT3CodeLaunchTitleLeavesContextBlocksOut(t *testing.T) {
	long := strings.Repeat("word ", 30)
	for _, test := range []struct{ text, want string }{
		{t3codeTaskPrompt, "Fix the login retry"},
		{"<persona-context kind=\"context\" title=\"To-do · Login retries\" url=\"\">\nRetries fail.\n</persona-context>", "To-do · Login retries"},
		{"hello\nworld", "hello"},
		{"  \n", "Pictures"},
		{"", "Pictures"},
		{long, strings.TrimSpace(string([]rune(long)[:79])) + "…"},
	} {
		if got := t3codeLaunchTitle(test.text); got != test.want {
			t.Errorf("t3codeLaunchTitle(%q) = %q, want %q", test.text, got, test.want)
		}
	}
}

func TestT3CodeLaunchTitleReachesCLI(t *testing.T) {
	previous := t3codeRun
	t.Cleanup(func() { t3codeRun = previous })
	for _, test := range []struct{ prompt, title string }{
		{t3codeTaskPrompt, "Fix the login retry"},
		{"- check the logs\n- fix the retry", "- check the logs"},
	} {
		t3codeRun = func(_ context.Context, stdin string, args ...string) ([]byte, error) {
			want := []string{"thread", "start", "--json", "--title=" + test.title, "proj-1", "-"}
			if !slices.Equal(args, want) || stdin != test.prompt {
				t.Fatalf("start args = %q, stdin = %q", args, stdin)
			}
			return []byte(`{"threadId":"thr-new"}`), nil
		}
		thread, err := new(t3codeBridge).launch(t.Context(), t3codeProject{ID: "proj-1"}, test.prompt, nil)
		if err != nil || thread.Title != test.title {
			t.Fatalf("launch title = %q, %v", thread.Title, err)
		}
	}
}
