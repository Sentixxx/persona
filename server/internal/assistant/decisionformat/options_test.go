package decisionformat

import (
	"html"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type optionCase struct {
	Options   []assistantwire.TodoDecisionOption
	Recommend string
}

func plainOptionBlock(text string) string {
	return html.UnescapeString(regexp.MustCompile(`</?font[^>]*>`).ReplaceAllString(text, ""))
}

// TestFitDecisionOptionsWaterFillAndEdgeCases verifies fair water-filling allocation, readability
// floor (never shredding leads_to into tiny fragments), legacy >80-rune leads_to pre-capping,
// and extreme multi-option graceful degradation.
func TestFitDecisionOptionsWaterFillAndEdgeCases(t *testing.T) {
	t.Run("water-filling preserves short leads_to and allocates spare runes to long leads_to", func(t *testing.T) {
		shortLeads := "Stays paused."
		longLeads1 := "Activates daily 13:17 cluster-b schedule and notifies reviewers on service-alpha."
		longLeads2 := "Runs shadow verification on cluster-b staging tables before promoting changes."
		ask := optionCase{
			Recommend: "Enable all",
			Options: []assistantwire.TodoDecisionOption{
				{Label: "Enable all", LeadsTo: longLeads1},
				{Label: "Shadow run", LeadsTo: longLeads2},
				{Label: "Hold", LeadsTo: shortLeads},
			},
		}
		block, trimmed := FitOptions(i18n.En, ask.Options, ask.Recommend, 190)
		if !trimmed {
			t.Fatalf("expected trimmed=true under 190-rune budget, got:\n%s", block)
		}
		if n := utf8.RuneCountInString(block); n > 190 {
			t.Fatalf("block len = %d > 190:\n%s", n, block)
		}
		if !strings.Contains(block, "3. Hold: "+shortLeads) {
			t.Errorf("short option should remain completely intact via water-filling:\n%s", block)
		}
		for _, lbl := range []string{"Enable all", "Shadow run", "Hold"} {
			if !strings.Contains(block, lbl) {
				t.Errorf("full label %q was unnecessarily truncated:\n%s", lbl, block)
			}
		}
		// Water-filling should leave >= 40 runes of leads_to for each of the two longer options.
		lines := strings.Split(block, "\n")
		if len(lines) != 3 {
			t.Fatalf("want 3 lines, got %d:\n%s", len(lines), block)
		}
		if utf8.RuneCountInString(lines[0]) < 60 || utf8.RuneCountInString(lines[1]) < 50 {
			t.Errorf("longer options starved instead of receiving spare water-filled budget:\n%s", block)
		}
	})

	t.Run("readability floor omits tiny fragments instead of shredding leads_to", func(t *testing.T) {
		ask := optionCase{
			Recommend: "Option Alpha full descriptive label",
			Options: []assistantwire.TodoDecisionOption{
				{Label: "Option Alpha full descriptive label", LeadsTo: "Long consequence explaining what choosing option alpha triggers on cluster-b."},
				{Label: "Option Beta full descriptive label", LeadsTo: "Long consequence explaining what choosing option beta triggers on cluster-b."},
				{Label: "Option Gamma full descriptive label", LeadsTo: "Long consequence explaining what choosing option gamma triggers on cluster-b."},
			},
		}
		// Label-only is ~135 runes; budget 165 leaves only ~10 runes per option (< OptionMinLeadsRunes).
		block, trimmed := FitOptions(i18n.En, ask.Options, ask.Recommend, 165)
		if !trimmed {
			t.Fatalf("expected trimmed=true")
		}
		if n := utf8.RuneCountInString(block); n > 165 {
			t.Fatalf("block len = %d > 165:\n%s", n, block)
		}
		if strings.Contains(block, "—") || strings.Contains(block, "Long con") {
			t.Errorf("should show clean full labels without shredded <16-rune leads_to fragments:\n%s", block)
		}
		for _, o := range ask.Options {
			if !strings.Contains(block, o.Label) {
				t.Errorf("full label %q missing:\n%s", o.Label, block)
			}
		}
	})

	t.Run("legacy >80-rune leads_to without OptionLeadsFull caps cleanly and marks trimmed", func(t *testing.T) {
		legacyLong := "Starts the automated daily 13:17 schedule across cluster-b shards, notifies service-alpha reviewers, and opens the post-cutover verification audit checklist."
		ask := optionCase{
			Recommend: "Approve",
			Options: []assistantwire.TodoDecisionOption{
				{Label: "Approve", LeadsTo: legacyLong},
				{Label: "Hold", LeadsTo: "Stays paused."},
			},
		}
		block, trimmed := FitOptions(i18n.En, ask.Options, ask.Recommend, CardOptionsMaxRunes)
		if !trimmed {
			t.Fatalf("legacy >80-rune leads_to must set trimmed=true so full text goes to collapsed Panel")
		}
		if strings.Contains(block, "post-cutover verification audit checklist") {
			t.Errorf("legacy >80-rune leads_to was not capped to %d runes:\n%s", OptionLeadsMaxRunes, block)
		}
		assertNoMidWordCut(t, "legacy leads_to", plainOptionBlock(block), legacyLong)
	})

	t.Run("10-option stress input stays strictly within budget without mid-word cuts", func(t *testing.T) {
		opts := make([]assistantwire.TodoDecisionOption, 10)
		for i := range opts {
			opts[i] = assistantwire.TodoDecisionOption{
				Label:   "Rollout strategy variant for regional cluster deployment path",
				LeadsTo: "Applies the chosen rollout schedule and verification hooks across service-alpha.",
			}
		}
		ask := optionCase{Recommend: opts[0].Label, Options: opts}
		block, trimmed := FitOptions(i18n.En, ask.Options, ask.Recommend, CardOptionsMaxRunes)
		if !trimmed {
			t.Fatalf("expected trimmed=true for 10 verbose options")
		}
		if n := utf8.RuneCountInString(block); n > CardOptionsMaxRunes {
			t.Fatalf("10-option block len = %d > %d:\n%s", n, CardOptionsMaxRunes, block)
		}
		assertNoMidWordCut(t, "10-option stress", plainOptionBlock(block), opts[0].Label+" "+opts[0].LeadsTo)
	})

	t.Run("non-positive budget reports trimmed when options exist", func(t *testing.T) {
		ask := optionCase{
			Recommend: "Approve",
			Options:   []assistantwire.TodoDecisionOption{{Label: "Approve", LeadsTo: "Ships."}},
		}
		if block, trimmed := FitOptions(i18n.En, ask.Options, ask.Recommend, 0); block != "" || !trimmed {
			t.Fatalf("fitDecisionOptions(budget=0) = (%q, %v), want (\"\", true)", block, trimmed)
		}
		if block, trimmed := FitOptions(i18n.En, nil, "", 0); block != "" || trimmed {
			t.Fatalf("fitDecisionOptions(empty, budget=0) = (%q, %v), want (\"\", false)", block, trimmed)
		}
	})

}

func TestDecisionM2FullQuestionPreservesEvidenceAndNoDuplicate(t *testing.T) {
	t.Run("truncated headline with equal reason replaces prefix from full first paragraph", func(t *testing.T) {
		fullSentence := "Should we proceed with activating the Region-B automated nightly pipeline on cluster-b for service-alpha?"
		head, overflow := Split(fullSentence, 60)
		got := FullQuestion(head, head, overflow+"\n\nExtra metrics: 100% green.")
		want := fullSentence + "\n\nExtra metrics: 100% green."
		if got != want {
			t.Fatalf("decisionFullQuestion =\n%q\nwant:\n%q", got, want)
		}
	})

}

func TestDecisionM2CollapsibleMarkdownIntegrity(t *testing.T) {
	t.Run("ClipMultilineWordSafe strictly enforces maxRunes when raw clip stops short before closing fence", func(t *testing.T) {
		// Construct a fenced block where clipMultilineRaw stops a couple runes short of maxRunes
		// (because the next line/token does not fit) and CloseOpenMarkdown adds "\n```" (+4 runes).
		input := "Intro summary.\n```json\n{\"cluster\": \"cluster-b\"}\n{\"rows\": 1516}\n{\"status\": \"verified_green\"}\n```"
		for maxRunes := 35; maxRunes <= 75; maxRunes++ {
			got := ClipMultilineWordSafe(input, maxRunes)
			if n := utf8.RuneCountInString(got); n > maxRunes {
				t.Fatalf("maxRunes=%d: ClipMultilineWordSafe returned %d runes (> %d):\n%q", maxRunes, n, maxRunes, got)
			}
			if countMarkdownFences(got)%2 != 0 {
				t.Fatalf("maxRunes=%d: unclosed fence after ClipMultilineWordSafe:\n%q", maxRunes, got)
			}
		}
	})
}

func countMarkdownFences(s string) int {
	n := 0
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			n++
		}
	}
	return n
}
