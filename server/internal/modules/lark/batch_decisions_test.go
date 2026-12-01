package lark

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestDecisionsCommandAliasesHelpAndTypo(t *testing.T) {
	ctx := context.Background()
	for _, cmd := range []string{"/decisions", "/decision", "/拍板", "/待拍板"} {
		t.Run(cmd, func(t *testing.T) {
			f, posts := feishuHub("ou_a", time.Unix(100, 0))
			s := newTestService(t, f)
			var calls int
			s.wb().decisionCards = func(context.Context) ([]*botcard.Card, []string) {
				calls++
				return []*botcard.Card{botcard.NewCard("Pending decisions", botcard.Orange, "Pending decisions").Markdown("Grouped list")}, []string{"Pending decisions"}
			}
			handled, rest := s.chat().botCommand(ctx, FeishuFeatures{Main: true}, "om_1", cmd, "", "")
			if !handled || rest != "" {
				t.Fatalf("%s: handled=%v rest=%q, want true, empty", cmd, handled, rest)
			}
			if calls != 1 {
				t.Fatalf("%s: DecisionGroupsCards calls=%d, want 1", cmd, calls)
			}
			if len(*posts) != 1 || !strings.Contains((*posts)[0]["card"].(string), "Grouped list") {
				t.Fatalf("%s: unexpected posts: %+v", cmd, *posts)
			}
		})
	}

	// /help mentions /decisions in all three locales.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		help := botHelp(lang, FeishuFeatures{Main: true})
		if !strings.Contains(help, "/decisions") {
			t.Errorf("%s /help missing /decisions:\n%s", lang, help)
		}
	}

	// Typo detection and doubled-slash pass-through.
	if got := botCommandTypo("/decisons"); got != "/decisions" {
		t.Errorf("botCommandTypo(/decisons) = %q, want /decisions", got)
	}
	s := newTestService(t, newFakeHub())
	if handled, rest := s.chat().botCommand(ctx, FeishuFeatures{Main: true}, "om_2", "//decisions", "", ""); handled || rest != "/decisions" {
		t.Fatalf("//decisions: handled=%v rest=%q, want false, /decisions", handled, rest)
	}
}

func TestWorkbenchDecisionsNavAndHomeMenu(t *testing.T) {
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	var postMu sync.Mutex
	var posts []map[string]any
	f.answerApp(AppFeishu, FeishuPost, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		postMu.Lock()
		posts = append(posts, m)
		postMu.Unlock()
		return map[string]any{"message_id": "om_wb_dec"}, nil
	})
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{
			Ready:    true,
			Enabled:  true,
			Owner:    "ou_a",
			PairedAt: time.Unix(100, 0),
			Features: FeishuFeatures{Main: true, Cards: true, Workbench: true},
		}, nil
	})
	s := newTestService(t, f)
	s.lang = string(i18n.En)

	home, _, _ := s.sink().s.homeCard(context.Background(), FeishuFeatures{Main: true, Agents: true, Workbench: true})
	if !strings.Contains(home.JSON(), `"value":"to=decisions"`) || !strings.Contains(home.JSON(), "Decisions") {
		t.Fatalf("homeCard overflow menu missing decisions entry:\n%s", home.JSON())
	}

	var called atomic.Int32
	s.wb().decisionCards = func(context.Context) ([]*botcard.Card, []string) {
		called.Add(1)
		return []*botcard.Card{botcard.NewCard("Decisions card", botcard.Orange, "Decisions card").Markdown("Safe group")}, []string{"Decisions card"}
	}

	var a botcard.CardAction
	a.Action.Value = map[string]any{"a": "nav", "to": "decisions"}
	resp := s.chat().botCardAction(context.Background(), &a, "")
	if resp == nil || resp.Toast == nil || resp.Toast.Type != "info" {
		t.Fatalf("nav decisions response = %+v, want info toast", resp)
	}
	waitFor(t, "workbench decisions post", func() bool {
		postMu.Lock()
		n := len(posts)
		postMu.Unlock()
		return called.Load() == 1 && n == 1
	})
	postMu.Lock()
	gotCard := posts[0]["card"].(string)
	postMu.Unlock()
	if !strings.Contains(gotCard, "Safe group") {
		t.Fatalf("unexpected posted card: %s", gotCard)
	}
}

func TestBatchDecideActionFastSlowReplayAndWorkerExit(t *testing.T) {
	ctx := context.Background()

	t.Run("fast_inline_redraw_and_post_completion_replay_dedup", func(t *testing.T) {
		f, _ := feishuHub("ou_a", time.Unix(100, 0))
		s := newTestService(t, f)
		s.lang = string(i18n.En)
		var clockMu sync.Mutex
		now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		s.ch().now = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		var calls atomic.Int32
		s.ch().batchDecide = func(context.Context, *botcard.CardAction) *botcard.CardResponse {
			calls.Add(1)
			c := botcard.NewCard("Decisions updated", botcard.Green, "Confirmed 2").Markdown("All clear")
			return &botcard.CardResponse{
				Toast: &botcard.Toast{Type: "success", Content: "Confirmed 2"},
				Card:  c.Raw(),
			}
		}

		var a botcard.CardAction
		a.Context.MessageID = "om_fast"
		a.Action.Value = map[string]any{"a": "batch_decide", "items": `[{"todo_id":"t1"}]`}
		resp1 := s.chat().botCardAction(ctx, &a, "")
		if resp1 == nil || resp1.Toast == nil || resp1.Toast.Type != "success" || resp1.Card == nil {
			t.Fatalf("first press = %+v, want success toast + inline card", resp1)
		}

		// Immediate double-click / Feishu 3s replay of the SAME payload must return idempotent
		// "Already handled" toast with Card: nil (never clobbering the green success card!).
		replay := s.chat().botCardAction(ctx, &a, "")
		if replay == nil || replay.Toast == nil || replay.Toast.Type != "info" || replay.Toast.Content != "Already handled" || replay.Card != nil {
			t.Fatalf("post-completion replay = %+v, want info Already handled with nil Card", replay)
		}
		if calls.Load() != 1 {
			t.Fatalf("post-completion replay should not re-enter BatchDecisionAction, calls=%d", calls.Load())
		}

		// Pressing a DIFFERENT payload (e.g., next chunk or second group on the redrawn card) runs immediately!
		var nextBtn botcard.CardAction
		nextBtn.Context.MessageID = "om_fast"
		nextBtn.Action.Value = map[string]any{"a": "batch_decide", "items": `[{"todo_id":"t2"}]`}
		respNext := s.chat().botCardAction(ctx, &nextBtn, "")
		if respNext == nil || respNext.Toast == nil || respNext.Toast.Type != "success" || calls.Load() != 2 {
			t.Fatalf("distinct button on redrawn card = %+v (calls=%d), want success and calls=2", respNext, calls.Load())
		}

		// After the replay window expires, the original key is swept and permitted again.
		clockMu.Lock()
		now = now.Add(botBatchReplayWindow + time.Second)
		clockMu.Unlock()
		respAfter := s.chat().botCardAction(ctx, &a, "")
		if respAfter == nil || respAfter.Toast == nil || respAfter.Toast.Type != "success" || calls.Load() != 3 {
			t.Fatalf("press after replay window = %+v (calls=%d), want success and calls=3", respAfter, calls.Load())
		}
		if err := s.layer.Wait(ctx); err != nil {
			t.Fatalf("layer wait: %v", err)
		}
	})

	t.Run("slow_async_redraw_and_concurrent_dedupe", func(t *testing.T) {
		f, posts := feishuHub("ou_a", time.Unix(100, 0))
		var postMu sync.Mutex
		f.answerApp(AppFeishu, FeishuUpdateCard, func(p json.RawMessage) (any, error) {
			var m map[string]any
			_ = json.Unmarshal(p, &m)
			m["update"] = true
			postMu.Lock()
			*posts = append(*posts, m)
			postMu.Unlock()
			return map[string]any{}, nil
		})
		s := newTestService(t, f)
		s.lang = string(i18n.En)
		s.tmu.Lock()
		s.timings = map[string]time.Duration{"card_answer_wait": 20 * time.Millisecond}
		s.tmu.Unlock()

		entered := make(chan struct{})
		release := make(chan struct{})
		var calls atomic.Int32
		s.ch().batchDecide = func(context.Context, *botcard.CardAction) *botcard.CardResponse {
			n := calls.Add(1)
			if n == 1 {
				close(entered)
				<-release
			}
			c := botcard.NewCard("Decisions updated", botcard.Green, "Confirmed").Markdown("Async redrawn card")
			return &botcard.CardResponse{
				Toast: &botcard.Toast{Type: "success", Content: "Confirmed"},
				Card:  c.Raw(),
			}
		}

		var a botcard.CardAction
		a.Context.MessageID = "om_slow"
		a.Action.Value = map[string]any{"a": "batch_decide", "items": `[{"todo_id":"t1"}]`}

		// First press exceeds card_answer_wait -> returns "Working on it…".
		resp1 := s.chat().botCardAction(ctx, &a, "")
		if resp1 == nil || resp1.Toast == nil || resp1.Toast.Content != "Working on it…" {
			t.Fatalf("first slow press = %+v, want Working on it…", resp1)
		}
		<-entered

		// Second press on the same card while first is still running -> deduped immediately!
		resp2 := s.chat().botCardAction(ctx, &a, "")
		if resp2 == nil || resp2.Toast == nil || resp2.Toast.Content != "Working on it…" {
			t.Fatalf("concurrent duplicate press = %+v, want Working on it…", resp2)
		}
		if calls.Load() != 1 {
			t.Fatalf("duplicate press should not re-enter BatchDecisionAction, calls=%d", calls.Load())
		}

		// Release first call -> background goroutine redraws the card in place via FeishuUpdateCard.
		close(release)
		if err := s.layer.Wait(ctx); err != nil {
			t.Fatalf("layer wait: %v", err)
		}
		postMu.Lock()
		gotPosts := append([]map[string]any(nil), (*posts)...)
		postMu.Unlock()
		if len(gotPosts) != 1 || gotPosts[0]["update"] != true || gotPosts[0]["message_id"] != "om_slow" {
			t.Fatalf("expected 1 update on om_slow, got %+v", gotPosts)
		}
		if !strings.Contains(gotPosts[0]["card"].(string), "Async redrawn card") {
			t.Fatalf("redrawn card missing updated content: %+v", gotPosts[0])
		}

		// Immediate post-completion replay of the same payload after async redraw does NOT clobber the card!
		s.tmu.Lock()
		s.timings["card_answer_wait"] = time.Second
		s.tmu.Unlock()
		replay := s.chat().botCardAction(ctx, &a, "")
		if replay == nil || replay.Toast == nil || replay.Toast.Content != "Already handled" || replay.Card != nil || calls.Load() != 1 {
			t.Fatalf("post-async replay = %+v (calls=%d), want Already handled, nil Card, calls=1", replay, calls.Load())
		}

		// Pressing a different payload on om_slow works immediately!
		var nextBtn botcard.CardAction
		nextBtn.Context.MessageID = "om_slow"
		nextBtn.Action.Value = map[string]any{"a": "batch_decide", "items": `[{"todo_id":"t2"}]`}
		resp3 := s.chat().botCardAction(ctx, &nextBtn, "")
		if resp3 == nil || resp3.Toast == nil || resp3.Toast.Type != "success" || calls.Load() != 2 {
			t.Fatalf("next-group press = %+v (calls=%d), want success and calls=2", resp3, calls.Load())
		}
		if err := s.layer.Wait(ctx); err != nil {
			t.Fatalf("layer wait: %v", err)
		}
	})

	t.Run("abnormal_worker_exit_does_not_deadlock", func(t *testing.T) {
		f, _ := feishuHub("ou_a", time.Unix(100, 0))
		s := newTestService(t, f)
		s.lang = string(i18n.En)
		var calls atomic.Int32
		s.ch().batchDecide = func(context.Context, *botcard.CardAction) *botcard.CardResponse {
			if calls.Add(1) == 1 {
				// Simulate an abnormal goroutine termination before sending to done.
				runtime.Goexit()
			}
			return &botcard.CardResponse{Toast: &botcard.Toast{Type: "success", Content: "Recovered"}}
		}
		var a botcard.CardAction
		a.Context.MessageID = "om_abort"
		a.Action.Value = map[string]any{"a": "batch_decide", "items": `[{"todo_id":"t1"}]`}
		resp1 := s.chat().botCardAction(ctx, &a, "")
		if resp1 == nil || resp1.Toast == nil || resp1.Toast.Type != "error" {
			t.Fatalf("aborted worker response = %+v, want error toast", resp1)
		}
		if err := s.layer.Wait(ctx); err != nil {
			t.Fatalf("layer wait after abnormal exit: %v", err)
		}
		// Slot must be released and NOT marked completed so a retry succeeds immediately.
		resp2 := s.chat().botCardAction(ctx, &a, "")
		if resp2 == nil || resp2.Toast == nil || resp2.Toast.Type != "success" {
			t.Fatalf("retry after abnormal exit = %+v, want success", resp2)
		}
		if err := s.layer.Wait(ctx); err != nil {
			t.Fatalf("layer wait: %v", err)
		}
	})
}

func TestCompanionBotRejectsBatchDecide(t *testing.T) {
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	s := newTestService(t, f)
	s.lang = string(i18n.En)
	var called atomic.Int32
	s.ch().batchDecide = func(context.Context, *botcard.CardAction) *botcard.CardResponse {
		called.Add(1)
		return toast("success", "should not run")
	}

	var a botcard.CardAction
	a.Context.MessageID = "om_companion"
	a.Action.Value = map[string]any{"a": "batch_decide", "items": `[{"todo_id":"t1"}]`}
	body, _ := json.Marshal(a)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/feishu/notices/action", strings.NewReader(string(body)))
	req.Header.Set(assistantwire.RoleHeader, roleFull)
	w := httptest.NewRecorder()
	s.chat().postNoticesAction(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("companion batch_decide status = %d, want 200: %s", w.Code, w.Body.String())
	}
	if called.Load() != 0 {
		t.Fatalf("companion bot must never execute batch_decide, calls=%d", called.Load())
	}
	if !strings.Contains(w.Body.String(), "workbench") {
		t.Fatalf("companion batch_decide should direct owner to workbench: %s", w.Body.String())
	}
}

func TestGroupChatDecisionsCommandIgnored(t *testing.T) {
	f, posts := feishuHub("ou_a", time.Unix(100, 0))
	s := newTestService(t, f)
	var called atomic.Int32
	s.wb().decisionCards = func(context.Context) ([]*botcard.Card, []string) {
		called.Add(1)
		return []*botcard.Card{botcard.NewCard("Pending", botcard.Orange, "Pending")}, []string{"Pending"}
	}

	var ev botcard.MessageEvent
	ev.Message.MessageID = "om_group_1"
	ev.Message.ChatID = testChat
	ev.Message.ChatType = "group"
	ev.Message.ThreadID = testThread
	ev.Message.MessageType = "text"
	ev.Message.Content = `{"text":"/decisions"}`

	s.chat().feishuMessage(ev, FeishuStatus{
		Ready:    true,
		Enabled:  true,
		Owner:    "ou_a",
		Features: FeishuFeatures{Main: true, Cards: true},
	}, "")

	if called.Load() != 0 {
		t.Fatalf("group chat /decisions must not invoke DecisionGroupsCards, calls=%d", called.Load())
	}
	if len(*posts) != 0 {
		t.Fatalf("group chat /decisions must not post batch decision cards, posts=%+v", *posts)
	}
}
