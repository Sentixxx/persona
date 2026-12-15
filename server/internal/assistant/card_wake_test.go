package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func cardWakeInput(text string) proto.Item {
	return proto.Item{Role: "user", Kind: proto.KindText, Text: text}
}

func TestCardWakeOwnerAnswerRetriesThenNeedsYou(t *testing.T) {
	e := newRouteEnv(t, nil, false)
	ctx := context.Background()
	ix := askQuestion("ix_original_answer", "conv1")
	ix.MachineID, ix.ToolName = "server", "ask_user"
	ix.ToolInput = []byte(`{"decision_scope":"owner","owner_action":"spending"}`)
	q := &question{ix: ix}
	e.s.questions.mu.Lock()
	if e.s.questions.m == nil {
		e.s.questions.m = make(map[string]*question)
	}
	e.s.questions.m[ix.ID] = q
	e.s.questions.mu.Unlock()
	if err := e.s.askLaterEnded(ctx, q, proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "feat/x"}}); err != nil {
		t.Fatal(err)
	}
	first := e.noticeWith("conv1", "feat/x")
	firstID := prompts.RelayMessageID(first)
	if firstID == "" {
		t.Fatal("owner answer sent without turn identity")
	}

	sess := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	placeholder := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "No response requested."}
	e.f.setItems(cardWakeInput(first), placeholder)
	e.s.assistantTurnSettled(ctx, "server", "conv1")
	retry := e.noticeWith("conv1", "previous turn left this card unhandled")
	if !strings.Contains(retry, "feat/x") || prompts.RelayMessageID(retry) != firstID+"-retry" {
		t.Fatalf("retry lost the answer or its distinct delivery ID: %s", retry)
	}

	e.f.setItems(cardWakeInput(first), placeholder, cardWakeInput(retry), placeholder)
	e.s.assistantTurnSettled(ctx, "server", "conv1")
	e.s.recoverCardWakes(ctx, "server", sess)
	id := "todo_ask_followup_" + ix.ID
	if _, ok := e.s.todoAsks(ctx)[id]; !ok {
		t.Fatalf("review of the unhandled answer is missing from Needs you: %s", id)
	}
	if got := len(e.f.noticesTo("conv1")); got != 2 {
		t.Fatalf("got %d wakeups, want original plus one retry", got)
	}
}

func TestCardWakeSupervisorRetriesThenReleasesPendingCard(t *testing.T) {
	for _, kind := range []string{proto.IxPermission, proto.IxQuestion} {
		t.Run(kind, func(t *testing.T) {
			e := newRouteEnv(t, nil, false)
			ctx := context.Background()
			ix := askPermission("ix_pending_reviewer", "standalone-agent")
			if kind == proto.IxQuestion {
				ix = askQuestion(ix.ID, ix.SessionID)
				ix.ToolName = "ask_user"
			}
			done := e.raise(ix)
			t.Cleanup(func() {
				_ = e.s.resolve(ix.ID, proto.Resolution{Dismiss: true})
				answerOf(t, done)
			})
			first := e.noticeWith("conv1", "interaction_id="+ix.ID)
			if prompts.RelayMessageID(first) == "" {
				t.Fatal("forwarded card sent without turn identity")
			}

			placeholder := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "No response requested."}
			e.f.setItems(cardWakeInput(first), placeholder)
			e.s.assistantTurnSettled(ctx, "server", "conv1")
			retry := e.noticeWith("conv1", "previous turn left this card unhandled")
			e.f.setItems(cardWakeInput(first), placeholder, cardWakeInput(retry), placeholder)
			e.s.assistantTurnSettled(ctx, "server", "conv1")
			waitFor(t, "original card visible and answerable", func() bool {
				e.s.fleet.mu.Lock()
				defer e.s.fleet.mu.Unlock()
				p := e.s.fleet.interactions[ix.ID]
				return p != nil && p.route == nil && p.told && !p.ix.Delegating
			})
			if e.pushesOf(ix.ID) != 0 || e.lastShown(ix.ID).Delegating {
				t.Fatal("the original card must be answerable in the app without an external push")
			}
			if got := len(e.f.noticesTo("conv1")); got != 2 {
				t.Fatalf("got %d wakeups, want original plus one retry", got)
			}
		})
	}
}

func TestCardWakeOnlyUsesItsOwnTurnAndSkipsPossibleActions(t *testing.T) {
	e := newRouteEnv(t, nil, false)
	ctx := context.Background()
	original := relayMsg{From: "ix_action", FromTitle: "Question", Tool: askAnswerTool, Owner: true, At: time.Now(), Text: "The owner chose A."}
	if err := e.s.deliverRelay(ctx, "server", "conv1", original); err != nil {
		t.Fatal(err)
	}
	first := e.noticeWith("conv1", "owner chose A")
	owner := cardWakeInput(first)
	owner.ClientMsgID = "owner-paste"
	e.f.setItems(owner, proto.Item{Role: "assistant", Kind: proto.KindText, Text: "No response requested."})
	e.s.assistantTurnSettled(ctx, "server", "conv1")
	if len(queuedRelays(e.s, "conv1")) != 0 {
		t.Fatal("an owner's pasted message was attributed to the card wake")
	}
	// A potentially mutating tool call may have taken effect even if its
	// result was lost. Replaying the user's decision could repeat the action.
	e.f.setItems(cardWakeInput(first), proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "apply"})
	e.s.assistantTurnSettled(ctx, "server", "conv1")
	if len(queuedRelays(e.s, "conv1")) != 0 {
		t.Fatal("the hub retried despite a possible action")
	}
	e.s.relays.mu.Lock()
	wake := e.s.relays.st.CardWakes[relayMsgID("conv1", original)]
	e.s.relays.mu.Unlock()
	if !wake.Done {
		t.Fatal("the possible action did not retire the wake")
	}
	if cardAnswerAttempted([]proto.Item{{Kind: proto.KindToolUse, ToolName: "Read"}}) {
		t.Fatal("a read alone cannot settle an owner answer")
	}
}

func TestCardWakeFoldedSupervisionFinish(t *testing.T) {
	for _, test := range []struct {
		name, input string
		attempted   bool
	}{
		{"persona_tool_call", `{"name":"supervision_finish","arguments":{}}`, false},
		{"mcp__persona__persona_call", `{"name":"supervision_finish","arguments":{"visibility":"silent"}}`, false},
		{"persona_call", `{"name":"notify_user","arguments":{}}`, true},
		{"persona_call", `{"name":"supervision_finish","arguments":[]}`, true},
		{"mcp__other__persona_call", `{"name":"supervision_finish","arguments":{}}`, true},
	} {
		use := proto.Item{Kind: proto.KindToolUse, ToolName: test.name, ToolInput: []byte(test.input)}
		if got := cardAnswerAttempted([]proto.Item{use}); got != test.attempted {
			t.Errorf("cardAnswerAttempted(%q, %q) = %v, want %v", test.name, test.input, got, test.attempted)
		}
	}
}

func TestCardWakeSupervisionDigestEscalatesToNextRung(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	ctx := context.Background()
	ix := askQuestion("ix_supervision_card", "worker-1")
	done := e.raise(ix)
	t.Cleanup(func() {
		_ = e.s.resolve(ix.ID, proto.Resolution{Dismiss: true})
		answerOf(t, done)
	})
	first := e.noticeWith("lead1", ix.ID)
	if prompts.RelayMessageID(first) == "" {
		t.Fatal("supervision digest sent without turn identity")
	}
	placeholder := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "No response requested."}
	e.f.setItems(cardWakeInput(first), placeholder)
	e.s.assistantTurnSettled(ctx, "server", "lead1")
	retry := e.noticeWith("lead1", "previous turn left this card unhandled")
	if !strings.Contains(retry, "interaction_id="+ix.ID) || !strings.Contains(retry, "ask_escalate with todo_id="+e.todo.ID) {
		t.Fatal("retry did not reissue the exact pending card")
	}
	e.f.setItems(cardWakeInput(first), placeholder, cardWakeInput(retry), placeholder)
	e.s.assistantTurnSettled(ctx, "server", "lead1")
	e.noticeWith("conv1", ix.ID)
	e.s.fleet.mu.Lock()
	p := e.s.fleet.interactions[ix.ID]
	if p == nil || p.route == nil || p.route.at() != "conv1" || p.told {
		e.s.fleet.mu.Unlock()
		t.Fatal("the card did not advance to the next reviewer")
	}
	e.s.fleet.mu.Unlock()
}

func TestCardWakeResolvedCardDoesNotRetry(t *testing.T) {
	e := newRouteEnv(t, nil, false)
	ctx := context.Background()
	ix := askPermission("ix_handled_reviewer", "standalone-agent")
	done := e.raise(ix)
	first := e.noticeWith("conv1", "interaction_id="+ix.ID)
	deny := false
	if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &deny}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
	e.f.setItems(cardWakeInput(first), proto.Item{Role: "assistant", Kind: proto.KindText, Text: "No response requested."})
	e.s.assistantTurnSettled(ctx, "server", "conv1")
	e.s.relays.mu.Lock()
	wake := e.s.relays.st.CardWakes[prompts.RelayMessageID(first)]
	e.s.relays.mu.Unlock()
	if !wake.Done || len(queuedRelays(e.s, "conv1")) != 0 {
		t.Fatal("an already resolved card was not retired")
	}
}

func TestGoldenCardWakeRetry(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		golden(t, "card_wake_retry_"+lang,
			prompts.RenderCardWakeRetry(prompts.CardWakeRetry{
				Language: lang, Original: "The owner chose A.", OwnerAnswer: true,
			})+"\n\n"+prompts.RenderCardWakeRetry(prompts.CardWakeRetry{
				Language: lang, Original: "interaction_id=ix_example",
			})+"\n\n"+prompts.RenderCardWakeRetry(prompts.CardWakeRetry{
				Language: lang, Original: "interaction_id=ix_example", TodoID: "todo_example",
			}))
	}
}
