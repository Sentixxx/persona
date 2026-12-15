package transcript

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAutomaticPromptContextIsHiddenFromTranscript(t *testing.T) {
	for _, lang := range []struct{ segment, relay, relayTitle, segmentTitle string }{
		{"en", "English", "Messages that did not wake you", "Conversation continuity"},
		{"zh-Hans", "简体中文", "没有叫醒你的消息", "接续对话"},
		{"ja", "日本語", "あなたを起こさなかったメッセージ", "会話の続き"},
	} {
		relay := prompts.RenderRelayLater(prompts.RelayLater{
			Language: lang.relay,
			Items:    []prompts.RelayLaterItem{{FromTitle: "Background chat", Text: "A quiet note"}},
		})
		segment := prompts.RenderSegmentHandoff(prompts.SegmentHandoff{Language: lang.segment, Summary: "Earlier work"})
		for _, tc := range []struct{ name, block, title string }{
			{"relay", relay, lang.relayTitle},
			{"segment", segment, lang.segmentTitle},
		} {
			t.Run(lang.segment+"/"+tc.name, func(t *testing.T) {
				linkedQuote := strings.Replace(tc.block, `url=""`, `url="https://example.com/quote"`, 1)
				user := strings.TrimSpace(linkedQuote) + "\nPlease check the invoice."
				input := "<persona-context>snapshot</persona-context>\n" + tc.block + "\n" + user
				assertPromptTranscriptText(t, input, user)
				assertPromptTranscriptText(t, tc.block, "")

				if got := Title(tc.block); got != "" {
					t.Errorf("title of automatic context = %q, want empty", got)
				}
				if got := Title(tc.block + "\n" + linkedQuote); got != tc.title {
					t.Errorf("title of linked quote = %q, want %q", got, tc.title)
				}
			})
		}
	}
}

func TestAutomaticPromptContextKeepsUserTextAndCards(t *testing.T) {
	handoff := prompts.RenderSessionHandoff("A conversation the user chose", nil)
	segment := prompts.RenderSegmentHandoff(prompts.SegmentHandoff{Language: "en", Summary: "A quoted transcript"})
	user := strings.Join([]string{
		`<persona-context kind="context" title="Conversation continuity" url="">
My notes have this title too.
</persona-context>`,
		`<persona-context kind="quote" title="Selected text" url="">An excerpt</persona-context>`,
		`<persona-context kind="forward" title="A forwarded message" url="">` + segment + `</persona-context>`,
		`<persona-context kind="context" title="Inbox matter" url="">An email</persona-context>`,
		`<persona-context kind="workspace" title="A workspace" url="">A file</persona-context>`,
		"Please check this example:\n" + segment + "\nI pasted the markup above.",
	}, "\n")
	assertPromptTranscriptText(t, segment+"\n"+user, user)
	assertPromptTranscriptText(t, handoff, strings.TrimSpace(handoff))
	const markup = "<paseo-system>\nLiteral user markup\n</paseo-system>"
	assertPromptTranscriptText(t, segment+"\n"+markup, markup)
}

func TestAutomaticPromptContextInClippedTitle(t *testing.T) {
	input := prompts.RenderSegmentHandoff(prompts.SegmentHandoff{
		Language: "en",
		Summary:  strings.Repeat("Earlier work. ", listTitleWindow),
		Text:     "Please check the invoice.",
	})
	if got := ListTitle(input); got != "" {
		t.Errorf("clipped automatic context title = %q, want empty", got)
	}
}

func TestAutomaticPromptContextInQueue(t *testing.T) {
	const user = "Please check the invoice."
	prompt := prompts.RenderSegmentHandoff(prompts.SegmentHandoff{Language: "en", Summary: "Earlier work", Text: user})
	var meta Meta
	for _, op := range []struct{ operation, content string }{
		{"enqueue", "Earlier request"}, {"enqueue", prompt}, {"remove", prompt}, {"enqueue", prompt},
	} {
		msg, err := json.Marshal(op.content)
		if err != nil {
			t.Fatal(err)
		}
		line := fmt.Sprintf(`{"type":"queue-operation","operation":%q,"content":%s}`, op.operation, msg)
		ParseLine(1, []byte(line), &meta)
	}
	if len(meta.Queue) != 2 || meta.Queue[0] != "Earlier request" || meta.Queue[1] != user {
		t.Errorf("visible queue = %q, want the earlier request and %q", meta.Queue, user)
	}
}

func assertPromptTranscriptText(t *testing.T, input, want string) {
	t.Helper()
	encoded, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, line string
		codex      bool
	}{
		{"Claude", fmt.Sprintf(`{"type":"user","uuid":"u1","message":{"role":"user","content":%s}}`, encoded), false},
		{"Codex", fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":%s}]}}}`, encoded), true},
	} {
		meta := Meta{Codex: tc.codex}
		items := ParseLine(1, []byte(tc.line), &meta)
		if want == "" {
			if len(items) != 0 {
				t.Errorf("%s emitted %d item(s) for automatic context", tc.name, len(items))
			}
			continue
		}
		if len(items) != 1 || items[0].Kind != proto.KindText || items[0].Role != "user" {
			t.Errorf("%s must emit one user text item, got %d item(s)", tc.name, len(items))
			continue
		}
		if items[0].Text != want {
			t.Errorf("%s text = %q, want %q", tc.name, items[0].Text, want)
		}
	}
}
