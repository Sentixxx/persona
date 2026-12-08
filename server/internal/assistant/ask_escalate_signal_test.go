package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTerminalReconciledAskUserQuestion(t *testing.T) {
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		p    *pending
		want bool
	}{
		{
			name: "claude AskUserQuestion with tool_use_id",
			p: &pending{ix: proto.Interaction{
				Kind:      proto.IxQuestion,
				ToolName:  "AskUserQuestion",
				ToolUseID: "toolu_ask_1",
				CreatedAt: at,
			}},
			want: true,
		},
		{
			name: "claude AskUserQuestion without tool_use_id but with questions",
			p: &pending{ix: proto.Interaction{
				Kind:      proto.IxQuestion,
				ToolName:  "AskUserQuestion",
				Questions: []proto.Question{{Question: "Deploy now?"}},
				CreatedAt: at,
			}},
			want: true,
		},
		{
			name: "local manager work card excluded",
			p: &pending{
				local: func(context.Context, proto.Resolution) error { return nil },
				ix: proto.Interaction{
					Kind:      proto.IxQuestion,
					ToolName:  "AskUserQuestion",
					ToolUseID: "toolu_local",
					CreatedAt: at,
				},
			},
			want: false,
		},
		{
			name: "codex question excluded",
			p: &pending{ix: proto.Interaction{
				Kind:      proto.IxQuestion,
				ToolName:  "AskUserQuestion",
				Agent:     "codex",
				ToolUseID: "toolu_codex",
				CreatedAt: at,
			}},
			want: false,
		},
		{
			name: "persona_triage excluded",
			p: &pending{ix: proto.Interaction{
				Kind:      proto.IxQuestion,
				ToolName:  workCardTool,
				Questions: []proto.Question{{Question: "Deploy now?"}},
				CreatedAt: at,
			}},
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := terminalReconciled(tc.p); got != tc.want {
				t.Fatalf("terminalReconciled() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPlanCallFinishedAskUserQuestion(t *testing.T) {
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	input := json.RawMessage(`{"questions":[{"question":"Deploy now?"}]}`)

	t.Run("resolved by matching tool_result with tool_use_id", func(t *testing.T) {
		ix := proto.Interaction{Kind: proto.IxQuestion, ToolName: "AskUserQuestion", ToolUseID: "ask-1", CreatedAt: at}
		items := []proto.Item{
			{Seq: 1, Role: "assistant", Kind: proto.KindToolUse, ToolName: "AskUserQuestion", ToolUseID: "ask-1", ToolInput: input, TS: at.Add(-time.Second)},
			{Seq: 2, Role: "user", Kind: proto.KindToolResult, ToolUseID: "ask-1", Text: "Deploy now", TS: at.Add(2 * time.Second)},
		}
		if !planCallFinished(ix, items) {
			t.Fatal("expected AskUserQuestion with matching tool_result to be reconciled")
		}
	})

	t.Run("resolved by matching tool_result without tool_use_id", func(t *testing.T) {
		ix := proto.Interaction{Kind: proto.IxQuestion, ToolName: "AskUserQuestion", ToolInput: input, CreatedAt: at}
		items := []proto.Item{
			{Seq: 1, Role: "assistant", Kind: proto.KindToolUse, ToolName: "AskUserQuestion", ToolUseID: "ask-2", ToolInput: input, TS: at.Add(-time.Second)},
			{Seq: 2, Role: "user", Kind: proto.KindToolResult, ToolUseID: "ask-2", Text: "Deploy now", TS: at.Add(2 * time.Second)},
		}
		if !planCallFinished(ix, items) {
			t.Fatal("expected unpaired AskUserQuestion with matching tool_result to be reconciled")
		}
	})

	t.Run("resolved by subsequent user prompt or assistant activity", func(t *testing.T) {
		ix := proto.Interaction{Kind: proto.IxQuestion, ToolName: "AskUserQuestion", ToolUseID: "ask-3", CreatedAt: at}
		items := []proto.Item{
			{Seq: 1, Role: "assistant", Kind: proto.KindToolUse, ToolName: "AskUserQuestion", ToolUseID: "ask-3", ToolInput: input, TS: at.Add(-time.Second)},
			{Seq: 2, Role: "user", Kind: proto.KindText, Text: "Actually skip deploying", TS: at.Add(3 * time.Second)},
		}
		if !planCallFinished(ix, items) {
			t.Fatal("expected AskUserQuestion followed by new user prompt to be reconciled")
		}
	})

	t.Run("still pending when no result or later activity", func(t *testing.T) {
		ix := proto.Interaction{Kind: proto.IxQuestion, ToolName: "AskUserQuestion", ToolUseID: "ask-4", CreatedAt: at}
		items := []proto.Item{
			{Seq: 1, Role: "assistant", Kind: proto.KindToolUse, ToolName: "AskUserQuestion", ToolUseID: "ask-4", ToolInput: input, TS: at.Add(-time.Second)},
		}
		if planCallFinished(ix, items) {
			t.Fatal("expected unanswered AskUserQuestion to stay pending")
		}
	})
}

func TestAppendEscalationHopPreservesChain(t *testing.T) {
	t1 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(30 * time.Second)
	ix := proto.Interaction{ID: "work_1", Kind: proto.IxQuestion}

	appendEscalationHop(&ix, "sub-mgr", "main", "local", proto.Delegate{Reason: "needs approval", Recommend: "Deploy now"}, "deploy", t1)
	if len(ix.EscalationChain) != 1 || ix.EscalatedTo != "main" {
		t.Fatalf("after hop 1: chain=%+v escalated_to=%q", ix.EscalationChain, ix.EscalatedTo)
	}
	appendEscalationHop(&ix, "main", "owner", "", proto.Delegate{Reason: "owner deploy decision", Recommend: "Deploy now"}, "deploy", t2)
	if len(ix.EscalationChain) != 2 || ix.EscalatedTo != "" {
		t.Fatalf("after hop 2: chain=%+v escalated_to=%q", ix.EscalationChain, ix.EscalatedTo)
	}
	if ix.EscalationChain[0].From != "sub-mgr" || ix.EscalationChain[0].To != "main" {
		t.Fatalf("hop 0 corrupted: %+v", ix.EscalationChain[0])
	}
	if ix.EscalationChain[1].From != "main" || ix.EscalationChain[1].To != "owner" {
		t.Fatalf("hop 1 unexpected: %+v", ix.EscalationChain[1])
	}
}
