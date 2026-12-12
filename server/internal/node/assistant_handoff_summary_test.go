package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

func mixedLanguageHandoffSummary() string {
	return "<summary>\n## Decisions\n" +
		strings.Repeat("决定继续 decision ", 530) + // i18n-ignore: multilingual UTF-8 budget fixture.
		"\n## Active Tasks\n- Keep the final section intact.\n" +
		"\n## Next Steps\n- UNIQUE_NODE_RUNE_GATE_TAIL\n</summary>"
}

func writeClaudeCompactTranscript(t *testing.T, id, summary string) string {
	t.Helper()
	line, err := json.Marshal(map[string]any{
		"type":             "user",
		"isCompactSummary": true,
		"message": map[string]any{
			"role":    "user",
			"content": summary,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), id+".jsonl")
	if err := os.WriteFile(path, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func transcriptHandoffSummary(t *testing.T, summary string) string {
	t.Helper()
	const id = "11111111-2222-3333-4444-555555555555"
	path := writeClaudeCompactTranscript(t, id, summary)
	n := assistantNode(t)
	n.paths[id] = path
	n.pathsAt = map[string]time.Time{id: time.Now()}
	n.files[id] = transcript.NewFile(path)

	handoff, err := n.assistantHandoff(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return handoff.Summary
}

func TestAssistantHandoffPreservesMixedLanguageSummary(t *testing.T) {
	summary := mixedLanguageHandoffSummary()
	if len(summary) >= textfmt.HandoffSummaryMaxBytes {
		t.Fatalf("fixture exceeds the byte limit at %d bytes", len(summary))
	}
	if got := transcriptHandoffSummary(t, summary); got != summary || !strings.HasSuffix(got, "</summary>") {
		t.Fatalf("node handoff changed the summary: got %d bytes, want %d", len(got), len(summary))
	}
}

func TestAssistantHandoffKeepsSummaryAfterLongRequests(t *testing.T) {
	core := "<summary>\n```xml\n</summary>\n```\nKeep this decision.\n</summary>"
	input := "# User Requests\n1. " + strings.Repeat("context ", 2000) + "\n2. Continue\n\n" + core
	if got := transcriptHandoffSummary(t, input); got != core+"\n\n# User Requests\n2. Continue" {
		t.Fatalf("unexpected handoff: %.200q", got)
	}
}

func TestOversizedHandoffSummaryStaysUTF8SafeAndMonotonic(t *testing.T) {
	oversized := "<summary>\n## Decisions\n" +
		strings.Repeat("追加结论 appendix ", 700) + // i18n-ignore: multilingual UTF-8 budget fixture.
		"\n## Next Steps\n- UNIQUE_OVERSIZED_NODE_TAIL\n</summary>"
	if len(oversized) <= textfmt.HandoffSummaryMaxBytes || utf8.RuneCountInString(oversized) >= 12000 {
		t.Fatalf("fixture must exceed the byte limit while fitting the old rune limit, got %d bytes", len(oversized))
	}

	budgets := []int{3000, 6000, 9000, textfmt.HandoffSummaryMaxBytes}
	previous := -1
	for _, budget := range budgets {
		got := textfmt.ClipHandoffSummaryBytes(oversized, budget)
		if len(got) > budget || !utf8.ValidString(got) {
			t.Fatalf("budget=%d produced %d bytes, valid UTF-8=%v", budget, len(got), utf8.ValidString(got))
		}
		if len(got) < previous {
			t.Fatalf("non-monotonic output at budget=%d: %d bytes after %d", budget, len(got), previous)
		}
		previous = len(got)
	}

	bounded := transcriptHandoffSummary(t, oversized)
	if len(bounded) > textfmt.HandoffSummaryMaxBytes || !utf8.ValidString(bounded) {
		t.Fatalf("node handoff violated the summary ceiling: %d bytes, valid UTF-8=%v", len(bounded), utf8.ValidString(bounded))
	}
	if !strings.HasSuffix(bounded, "…") {
		t.Fatalf("oversized core summary should end with the clipping ellipsis, got %q", bounded[max(0, len(bounded)-20):])
	}
}
