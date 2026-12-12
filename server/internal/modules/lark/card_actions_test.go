package lark

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The presses of the bot's one-shot buttons (card_actions.go): one press, one thing. The presses themselves, through the
// cards and the agents they start, are the assistant's feishu_cards_test.go.

func TestBotRestoreCardDoesNotOverwriteReplacement(t *testing.T) {
	f := newFakeHub()
	first := proto.Interaction{ID: "ix_bot_restore_occurrence", MachineID: "mac", SessionID: "s1",
		Kind: proto.IxPermission, CreatedAt: time.Now().UTC()}
	replacement := first
	replacement.CreatedAt = first.CreatedAt.Add(time.Second)
	f.answerApp(assistantwire.AppInteractions, InteractionsGet, func(json.RawMessage) (any, error) {
		return map[string]any{"ok": true, "interaction": replacement}, nil
	})
	s := newTestService(t, f)
	c := s.chat()
	b := c.fbot()
	b.mu.Lock()
	c.loadBotLocked(context.Background())
	c.keepBotCardLocked(first.ID, &botCard{MessageID: "om_replacement", Ix: replacement})
	b.mu.Unlock()
	if c.botRestoreCard(context.Background(), first.ID, botCard{MessageID: "om_first", Ix: first}) {
		t.Fatal("the earlier occurrence restored over a pending replacement")
	}
	b.mu.Lock()
	got := b.cards[first.ID]
	b.mu.Unlock()
	if got.MessageID != "om_replacement" || !got.Ix.CreatedAt.Equal(replacement.CreatedAt) {
		t.Fatalf("the earlier occurrence replaced the bot-card ledger: %+v", got)
	}
}

// pressSlotHeld reports whether message mid's button kind slot is still taken.
func pressSlotHeld(c core, mid, kind string) bool {
	b := c.fbot()
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.pressAt[mid+kind]
	return ok
}

// A start that fails only after the window must not free a slot a later manual press has taken: the late failure
// callback carries the timestamp its own press stamped, and the compare-and-swap leaves the newer slot in place, so
// a third press is still swallowed instead of starting a third agent.
func TestStartCardLateFailureKeepsNewerSlot(t *testing.T) {
	s := newTestService(t, newFakeHub())
	c := s.chat()
	mid := "om_card1"

	s.setLarkTiming("start_card_window", 0) // both presses are past the window, so the second press re-stamps the slot
	now := time.Unix(1000, 0)
	s.ch().now = func() time.Time { return now } // the chat's clock: the second press comes a moment later
	_, first := c.startCardPressed(mid)
	now = now.Add(time.Millisecond)
	if blocked, second := c.startCardPressed(mid); blocked || !second.After(first) {
		t.Fatalf("second press after the window: blocked=%v second=%v first=%v, want it to take a fresh slot", blocked, second, first)
	}
	// The first start's failure arrives late; it owns the old timestamp and must not delete the newer slot.
	c.forgetStartCard(mid, first)
	if !pressSlotHeld(c, mid, "start") {
		t.Fatal("the late failure released the second press's slot")
	}
	// Inside the restored window a third press is therefore still swallowed.
	s.setLarkTiming("start_card_window", 60*time.Second)
	if blocked, _ := c.startCardPressed(mid); !blocked {
		t.Fatal("third press was not deduped: the late failure had dropped the newer slot")
	}
}

func makeCardActionEvent(t *testing.T, value, form map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"operator": map[string]any{"open_id": "ou_owner"}, "token": "tok_test",
		"action":  map[string]any{"value": value, "form_value": form, "tag": "button"},
		"context": map[string]any{"open_message_id": "om_card_1", "open_chat_id": "oc_owner_dm"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func setupCardActionTest(t *testing.T, lang i18n.Lang, ix proto.Interaction) (*Service, core) {
	t.Helper()
	hub := newFakeHub()
	hub.answerApp(assistantwire.AppInteractions, InteractionsGet, func(json.RawMessage) (any, error) {
		return map[string]any{"ok": true, "interaction": ix}, nil
	})
	service := newTestService(t, hub)
	service.lang = string(lang)
	chat := service.chat()
	book := chat.fbot()
	book.mu.Lock()
	defer book.mu.Unlock()
	chat.loadBotLocked(t.Context())
	chat.keepBotCardLocked(ix.ID, &botCard{MessageID: "om_card_1", Ix: ix})
	return service, chat
}

func TestQueuedCodexAnswerKeepsCardUntilTerminalReceipt(t *testing.T) {
	ix := proto.Interaction{ID: "cxq_example", MachineID: "computer", SessionID: "session", Kind: proto.IxQuestion, CanQueueAnswer: true, CreatedAt: time.Now().UTC(), Questions: []proto.Question{{Question: "Colour?", Options: []proto.QuestionOption{{Label: "Blue"}, {Label: "Green"}}}}}
	for _, entry := range []string{"button", "form", "topic"} {
		t.Run(entry, func(t *testing.T) {
			s, c := setupCardActionTest(t, i18n.En, ix)
			s.ch().answerStatus = assistantwire.InteractionResolveStatusQueued
			ctx := context.Background()
			if entry == "topic" {
				if !c.botAnswerQuestion(ctx, "reply", "Green", "owner", "om_card_1", "") {
					t.Fatal("topic reply was lost")
				}
			} else {
				values := map[string]any{"a": "ix", "id": ix.ID, "created_at": ix.CreatedAt.Format(time.RFC3339Nano), "v": "Green", "q": "0"}
				var form map[string]any
				if entry == "form" {
					values = map[string]any{"a": "ix", "id": ix.ID, "form": "1", "created_at": ix.CreatedAt.Format(time.RFC3339Nano)}
					form = map[string]any{"q0": "Green"}
				}
				resp, err := c.FeishuAction(ctx, FeishuAction{Event: makeCardActionEvent(t, values, form), Action: "owner"})
				if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "info" || resp.Card != nil {
					t.Fatalf("queue response closed card: %+v, %v", resp, err)
				}
			}
			got := s.ch().resolved
			if len(got) != 1 || got[0].r.Answers["Colour?"] != "Green" || got[0].expected == nil || !got[0].expected.Equal(ix.CreatedAt) {
				t.Fatalf("wrong selection or occurrence: %+v", got)
			}
			c.book(ctx, func(b chatBook) {
				if card, ok := b.Card(ix.ID); !ok || card.MessageID != "om_card_1" {
					t.Fatal("lost the original card while queued")
				}
			})
			c.feishuInteractionDone(ix, "Green")
			c.book(ctx, func(b chatBook) {
				if _, ok := b.Card(ix.ID); ok {
					t.Fatal("delivered answer still pending")
				}
			})
		})
	}
}

func TestSubmitQuestionFromCardRespectsCtxCancelAndChatID(t *testing.T) {
	ix := proto.Interaction{ID: "cxq_ctx_cancel", MachineID: "computer", SessionID: "session", Kind: proto.IxQuestion, CanQueueAnswer: true, CreatedAt: time.Now().UTC(), Questions: []proto.Question{{Question: "Colour?", Options: []proto.QuestionOption{{Label: "Blue"}}}}}
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	f.answerApp(AppFeishu, FeishuText, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	s := newTestService(t, f)
	s.lang = string(i18n.En)
	s.setLarkTiming("card_answer_wait", 10*time.Second)
	entered := make(chan struct{})
	release := make(chan struct{})
	s.ch().answer = func(string, proto.Resolution) (bool, error) {
		close(entered)
		<-release
		return false, i18n.Err("assistant-codex_delivery.unconfirmed")
	}
	c := s.chat()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *botcard.CardResponse, 1)
	go func() {
		done <- c.submitQuestionFromCard(ctx, ix, proto.Resolution{Answers: map[string]string{"Colour?": "Blue"}}, "answer", feishuTarget{ChatID: "oc_group_123"}, "om_card_9")
	}()
	<-entered
	cancel()
	resp := <-done
	if resp == nil || resp.Toast == nil || resp.Toast.Type != "info" {
		t.Fatalf("expected working_on_it info toast on ctx cancel, got %+v", resp)
	}
	close(release)
	if err := s.layer.Wait(context.Background()); err != nil {
		t.Fatalf("layer wait: %v", err)
	}
	notes := f.appParams(AppFeishu, FeishuText)
	if len(notes) != 1 {
		t.Fatalf("expected 1 late error note, got %d: %+v", len(notes), notes)
	}
	if got, _ := notes[0]["chat_id"].(string); got != "oc_group_123" {
		t.Fatalf("late error note chat_id = %q, want oc_group_123", got)
	}
}
