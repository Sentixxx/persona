package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

func TestBoundAndRenderPreserveMixedLanguageSummary(t *testing.T) {
	summary := "<summary>\n" + strings.Repeat("🌐 decision ", 750) + "\nUNIQUE_SEGMENT_TAIL\n</summary>"
	if len(summary) >= textfmt.HandoffSummaryMaxBytes {
		t.Fatalf("fixture exceeds the byte limit at %d bytes", len(summary))
	}
	handoff := boundLogicalHandoffSummary(mainHandoff{FromLauncher: "claude", FromModel: "test-model", Summary: summary})
	if handoff.Partial || handoff.Summary != summary || handoff.Recent != nil {
		t.Fatal("an in-budget summary must be preserved without marking it partial")
	}
	rendered := renderLogicalHandoff("en", handoff, "continue")
	if !strings.Contains(rendered, summary) || strings.Contains(rendered, "Some history is unavailable.") ||
		!utf8.ValidString(rendered) || !strings.HasSuffix(rendered, "\ncontinue") {
		t.Fatal("rendered handoff lost the summary, marked it partial or altered the user's message")
	}
}

func TestBoundLogicalHandoffPrioritizesStructuredSummary(t *testing.T) {
	core := "# Previous Session Summary:\nKeep the current task."
	input := "# User Requests\n1. " + strings.Repeat("context ", 4000) + "\n2. Continue\n\n" + core
	handoff := boundLogicalHandoffSummary(mainHandoff{Summary: input})
	if !handoff.Partial || handoff.Summary != core+"\n\n# User Requests\n2. Continue" {
		t.Fatalf("partial=%v summary=%.200q", handoff.Partial, handoff.Summary)
	}
}

func TestHistorySyncBoundsMultibyteHandoffSummary(t *testing.T) {
	store := newMemHistoryStore()
	hub := newFakeHub().withMachine()
	service := New(Options{Hub: hub, Store: func() Store { return store }, Logf: testLogf(t)})
	setSettings(t, service, func(cfg *Settings) { cfg.Main = "main-chat" })
	hub.known["main-chat"] = true
	history := &historyRuntime{history: "h1", items: []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "question"}}}
	hub.answerNode(DeviceSessionItems, history.page)
	summary := strings.Repeat("🌐 decision ", 1900)
	hub.answerNode(DeviceAssistantHandoff, func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{"summary": summary}, nil
	})
	session := proto.Session{SessionID: "main-chat", Assistant: true, Status: proto.StatusIdle, Rev: 100}
	if err := service.historySync(t.Context(), store, "server", session); err != nil {
		t.Fatal(err)
	}
	saved, err := store.ConversationHistory(t.Context(), "server", session.SessionID)
	if err != nil || saved == nil || !saved.SummaryKnown {
		t.Fatalf("missing checkpoint: %v", err)
	}
	if len(saved.Summary) > textfmt.HandoffSummaryMaxBytes || !utf8.ValidString(saved.Summary) || !strings.HasSuffix(saved.Summary, "…") {
		t.Fatalf("invalid checkpoint at %d bytes", len(saved.Summary))
	}
}

func TestBoundAndRenderBoundedHandoffPreserveLargeMultibyteCore(t *testing.T) {
	core := "<summary>\n" + strings.Repeat("€", 5800) + "\nNEXT_STEP\n</summary>"
	input := "# User Requests\n1. " + strings.Repeat("context ", 2000) + "\n2. Continue\n\n" + core
	handoff := boundLogicalHandoffSummary(mainHandoff{FromLauncher: "claude", FromModel: "test", Summary: input})
	if !handoff.Partial || len(handoff.Summary) > textfmt.HandoffSummaryMaxBytes || !strings.HasPrefix(handoff.Summary, core) {
		t.Fatalf("incomplete core checkpoint at %d bytes", len(handoff.Summary))
	}
	rendered := renderLogicalHandoff("en", handoff, "continue")
	if !strings.Contains(rendered, core) || !strings.HasSuffix(rendered, "\ncontinue") || !utf8.ValidString(rendered) {
		t.Fatal("rendered handoff lost the checkpoint or user request")
	}
	handoff.Summary = strings.Repeat("<", textfmt.HandoffSummaryMaxBytes)
	if wire, err := json.Marshal(handoff); err != nil || len(wire) > 256<<10 {
		t.Fatalf("escaped checkpoint uses %d bytes: %v", len(wire), err)
	}
}
