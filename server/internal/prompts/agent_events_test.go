package prompts

import (
	"os"
	"strings"
	"testing"
)

func TestAgentEventsGolden(t *testing.T) {
	events := []AgentEventBatchItem{
		{ID: "ev_0001", Source: "child_report", At: "09:12", Text: "Worker done: tests pass.\n… [truncated; full text: show_event ev_0001]"},
		{ID: "ev_0002", Source: "timer", At: "09:15", Text: "The nightly check is due."},
	}
	var b strings.Builder
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		b.WriteString("[" + lang + "]\n")
		b.WriteString(RenderAgentEventPointer(AgentEventPointer{Lang: lang, ID: "ev_0001"}) + "\n---\n")
		b.WriteString(RenderAgentEventBatch(AgentEventBatch{Lang: lang, Events: events}) + "\n---\n")
		b.WriteString(RenderAgentEventBatch(AgentEventBatch{Lang: lang, Events: events[:1], More: true}) + "\n---\n")
		b.WriteString(RenderAgentStallNudge(AgentStallNudge{Lang: lang, Minutes: 25}) + "\n")
	}
	const path = "testdata/agent_events.golden"
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if b.String() != string(want) {
		t.Fatal("agent event prompts changed; rerun with UPDATE_GOLDEN=1 and review the diff")
	}
}
