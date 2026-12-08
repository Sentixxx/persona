package prompts

import "testing"

func TestA2AMessagePassesTextThrough(t *testing.T) {
	for _, language := range []string{"", "en", "zh-Hans", "ja"} {
		for _, request := range []bool{true, false} {
			got := RenderA2AMessage(A2AMessage{
				ID:       "task-id",
				Sender:   "machine/session",
				State:    "submitted",
				Text:     "Original input.",
				Language: language,
				Request:  request,
			})
			if got != "Original input." {
				t.Fatalf("lang=%q request=%v: got %q", language, request, got)
			}
		}
	}
}
