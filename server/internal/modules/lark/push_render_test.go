package lark

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestAgentDoneCardSanitizesSingleLineHeadingAndQuote(t *testing.T) {
	for _, tc := range []struct {
		name     string
		text     string
		want     string
		forbid   string
		keepHead bool
	}{
		{
			name:   "single line heading",
			text:   "### Summary: all checks passed",
			want:   "Summary: all checks passed",
			forbid: "### ",
		},
		{
			name:   "single line alert quote",
			text:   "> [!WARNING] Circuit breaker tripped",
			want:   "Circuit breaker tripped",
			forbid: "> [!WARNING]",
		},
		{
			name:     "multiline preserves markdown",
			text:     "### Summary\n\nAll good.",
			want:     "### Summary",
			keepHead: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			card, fallback := agentDoneCard(i18n.En, assistantwire.LarkAgentDone{Head: "Task", Text: tc.text, Place: "Mac"}, nil)
			raw := card.JSON()
			if !strings.Contains(raw, tc.want) {
				t.Fatalf("card missing %q:\n%s", tc.want, raw)
			}
			if tc.forbid != "" && strings.Contains(raw, tc.forbid) {
				t.Fatalf("card still contains %q:\n%s", tc.forbid, raw)
			}
			if !tc.keepHead && strings.Contains(fallback, tc.forbid) && tc.forbid != "" {
				t.Fatalf("fallback still contains %q: %q", tc.forbid, fallback)
			}
		})
	}
}

func TestAgentDigestCardSanitizesSingleLineHeading(t *testing.T) {
	now := time.Unix(10_000, 0)
	s, _ := digestTestService(t, &now)
	card, _ := agentDigestCard(i18n.En, s.layer.chat(), context.Background(), []agentDigestEntry{
		{machine: "mac", session: "s1", head: "Task", text: "### Summary: completed cleanly", place: "Mac"},
	}, 1)
	raw := card.JSON()
	if !strings.Contains(raw, "Summary: completed cleanly") || strings.Contains(raw, "### Summary") {
		t.Fatalf("digest card retained leading heading:\n%s", raw)
	}
}

func TestMirrorAddsFallbackHeaderWhenMissing(t *testing.T) {
	for _, tc := range []struct {
		name          string
		label         string
		answer        string
		wantTitle     string
		wantTemplate  string
		wantLabelNote bool
	}{
		{
			name:          "h2 briefing gets blue label header and no duplicate label note",
			label:         "Daily Check",
			answer:        "## Status\nAll systems healthy.",
			wantTitle:     "Daily Check",
			wantTemplate:  botcard.Blue,
			wantLabelNote: false,
		},
		{
			name:          "api error gets orange header and no duplicate label note",
			label:         "Health Watch",
			answer:        "API Error: Connection dropped (ECONNRESET)",
			wantTitle:     "Health Watch",
			wantTemplate:  botcard.Orange,
			wantLabelNote: false,
		},
		{
			name:          "existing h1 header preserved and label stays as footer note",
			label:         "Daily Check",
			answer:        "# Explicit Title\nBody.",
			wantTitle:     "Explicit Title",
			wantTemplate:  botcard.Blue,
			wantLabelNote: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(10_000, 0)
			s, f := digestTestService(t, &now)
			s.layer.Mirror(context.Background(), assistantwire.LarkMirror{
				MachineID: "mac",
				SessionID: "s1",
				Label:     tc.label,
			}, i18n.En, assistantwire.LarkMirrorTurn{
				Turn:   "t1",
				Answer: tc.answer,
			})
			posts := f.appParams(AppFeishu, FeishuPost)
			if len(posts) != 1 {
				t.Fatalf("posted %d cards, want 1", len(posts))
			}
			raw, _ := posts[0]["card"].(string)
			var got botcard.Card
			if err := json.Unmarshal([]byte(raw), &got); err != nil {
				t.Fatal(err)
			}
			if got.Header == nil {
				t.Fatalf("mirror card has nil header:\n%s", raw)
			}
			if got.Header.Title.Content != tc.wantTitle || got.Header.Template != tc.wantTemplate {
				t.Fatalf("header = (%q, %q), want (%q, %q)", got.Header.Title.Content, got.Header.Template, tc.wantTitle, tc.wantTemplate)
			}
			var notes []string
			for _, el := range got.Body.Elements {
				m, ok := el.(map[string]any)
				if !ok || m["tag"] != "div" {
					continue
				}
				txt, _ := m["text"].(map[string]any)
				if txt != nil && txt["text_size"] == "notation" {
					if content, ok := txt["content"].(string); ok {
						notes = append(notes, content)
					}
				}
			}
			hasLabelNote := false
			for _, n := range notes {
				if n == tc.label {
					hasLabelNote = true
				}
			}
			if hasLabelNote != tc.wantLabelNote {
				t.Fatalf("label %q as grey note present=%v, want %v; notes=%v\ncard=%s", tc.label, hasLabelNote, tc.wantLabelNote, notes, raw)
			}
		})
	}
}
