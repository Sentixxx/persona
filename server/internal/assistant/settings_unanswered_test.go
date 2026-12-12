package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A persona_settings change is the user's to approve (#3722): only their own allow applies it and only their own deny
// is a decline. A card that expires unanswered, is closed, or that someone else answers for them changes nothing and
// says nobody answered, so the conversation never reports that the user refused.

const interjectKey = "assistant.interject_background"

// setFrom has conversation session ask to turn interject_background on; the tool's result comes on the channel.
func setFrom(s *Service, session string) chan string {
	done := make(chan string, 1)
	go func() {
		r := s.Tool(context.Background(), ToolCall{Name: "persona_settings", MachineID: "mac", SessionID: session,
			Arguments: json.RawMessage(`{"action":"set","key":"` + interjectKey + `","value":true}`)})
		done <- r.Content[0].Text
	}()
	return done
}

func interjectOn(t *testing.T, s *Service) bool {
	t.Helper()
	r := s.Tool(context.Background(), ToolCall{Name: "persona_settings", Arguments: json.RawMessage(`{"action":"get","key":"` + interjectKey + `"}`)})
	return r.Content[0].Text == "true"
}

func resultOf(t *testing.T, done chan string, wait time.Duration) string {
	t.Helper()
	select {
	case out := <-done:
		return out
	case <-time.After(wait):
		t.Fatal("persona_settings did not return")
		return ""
	}
}

// The card a leader conversation raised goes through the manager's queue like any card. Unanswered in its decision
// window it is no decline: the tool says the card is still waiting for the owner (it stays on the apps), and once the
// waiting window ends too it expires without changing the setting.
func TestSettingCardExpiringUnansweredIsNoDecline(t *testing.T) {
	old, oldWaiting := settingCardWait, approvalWaitingWindow
	settingCardWait, approvalWaitingWindow = 300*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { settingCardWait, approvalWaitingWindow = old, oldWaiting })
	a := newAskRig(t)
	setSettings(t, a.s, func(v *Settings) { v.Main, v.Leaders = "main-1", []string{"s1"} })

	done := setFrom(a.s, "s1")
	var ix proto.Interaction
	waitFor(t, "the settings card on the queue", func() bool {
		qs := a.s.pendingQuestions()
		if len(qs) != 1 {
			return false
		}
		ix = qs[0]
		p, up := a.s.pendingIx(ix.ID)
		return up && !p.Delegating // the user's from the start: not held by a supervisor
	})
	out := resultOf(t, done, 5*time.Second)
	if out != approvalops.WaitingText || strings.Contains(out, "declined") {
		t.Fatalf("a card unanswered in its window: %q", out)
	}
	waitFor(t, "the waiting card to expire", func() bool {
		status, _, _ := a.mem.InteractionOutcome(context.Background(), ix.ID)
		return status == "expired"
	})
	if interjectOn(t, a.s) {
		t.Error("the setting changed without the user's approval")
	}
}

// Only what the user answered counts: an allow the assistant (or a supervisor) gave for them applies nothing, a dismissed
// or cancelled card is no decline, the user's deny is one, and only the user's allow saves the change.
func TestSettingCardOnlyTheUsersAnswerCounts(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		name       string
		r          proto.Resolution
		want       string // the tool's result; "" for an applied change
		applied    bool
		wantPrefix string
	}{
		{name: "allowed for the user", r: proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant}, want: prompts.RenderSettingUnanswered()},
		{name: "denied for the user", r: proto.Resolution{Allow: &no, AnsweredBy: proto.AnsweredByAssistant}, want: prompts.RenderSettingUnanswered()},
		{name: "dismissed", r: proto.Resolution{Dismiss: true}, want: prompts.RenderSettingUnanswered()},
		{name: "expired", r: proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}, want: prompts.RenderSettingUnanswered()},
		{name: "the user denies", r: proto.Resolution{Allow: &no}, want: "The user declined the change: nothing changed."},
		{name: "the user allows", r: proto.Resolution{Allow: &yes}, applied: true, wantPrefix: interjectKey + " is true"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newTestService(t, newFakeHub().withMachine())
			setSettings(t, s, func(v *Settings) { v.Main, v.Leaders = "main-1", []string{"lead-1"} })
			done := setFrom(s, "lead-1")
			q, ok := awaitCard(s)
			if !ok {
				t.Fatal("no card")
			}
			raw, _ := json.Marshal(c.r)
			if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: q.ID, Answer: raw}); err != nil {
				t.Fatal(err)
			}
			out := resultOf(t, done, 5*time.Second)
			if c.wantPrefix != "" && !strings.HasPrefix(out, c.wantPrefix) || c.wantPrefix == "" && out != c.want {
				t.Fatalf("result %q, want %q", out, c.want+c.wantPrefix)
			}
			if got := interjectOn(t, s); got != c.applied {
				t.Fatalf("applied = %v, want %v", got, c.applied)
			}
		})
	}
}

func TestWebSettingApprovalHTTP(t *testing.T) {
	for _, stored := range []bool{false, true} {
		name := "memory"
		if stored {
			name = "postgres"
		}
		t.Run(name, func(t *testing.T) {
			ft := newFleetTest(t)
			if stored {
				st := todoTestDB(t)
				ft.s = New(Options{Hub: ft.f, Store: func() Store { return st }, Devices: ft.d, Logf: testLogf(t)})
			}
			preparedTestConversation(ft)
			setSettings(t, ft.s, func(v *Settings) { v.Main = "s1" })
			done := setFrom(ft.s, "s1")
			cards := ft.waitPending(1)
			if cards[0].ToolName != "persona_settings" {
				t.Fatalf("card=%+v", cards[0])
			}
			r := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+cards[0].ID+"/resolve", strings.NewReader(`{"allow":true}`))
			r = r.WithContext(context.Background())
			w := httptest.NewRecorder()
			ft.s.fleetHandler(http.NotFoundHandler()).ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("Web Allow=%d %s", w.Code, w.Body.String())
			}
			if text := resultOf(t, done, 5e9); strings.Contains(text, "not applied") {
				t.Fatalf("approved setting not applied: %s", text)
			}
			if !interjectOn(t, ft.s) {
				t.Fatal("approved setting remains off")
			}
		})
	}
}

func TestWebSettingApprovalMissingSecretIsClientError(t *testing.T) {
	ft := newFleetTest(t)
	preparedTestConversation(ft)
	applies := 0
	done := startPreparedInteraction(t, ft, proto.Interaction{ID: "ix_mail_settings", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, ToolName: "persona_settings", Fields: []proto.Field{{Key: "password", Label: i18n.T(i18n.ZhHans, "hub-self_settings.field_password"), Secret: true}}}, approvalops.Operation{Apply: func(_ context.Context, r proto.Resolution) (string, error) {
		applies++
		if r.Values["password"] != "synthetic-app-password" {
			t.Error("missing or wrong secret executed")
		}
		return "applied", nil
	}})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/ix_mail_settings/resolve", strings.NewReader(`{"allow":true}`))
	req.Header.Set("Accept-Language", "zh-Hans")
	ft.s.fleetHandler(http.NotFoundHandler()).ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing password: status=%d bytes=%d body=%s", w.Code, w.Body.Len(), w.Body.String())
	}
	if applies != 0 {
		t.Fatal("invalid answer executed")
	}
	if _, pending := ft.s.pendingIx("ix_mail_settings"); !pending {
		t.Fatal("validation discarded the live card")
	}
	for range 2 {
		valid := httptest.NewRecorder()
		ft.s.fleetHandler(http.NotFoundHandler()).ServeHTTP(valid, httptest.NewRequest(http.MethodPost, "/api/v1/interactions/ix_mail_settings/resolve", strings.NewReader(`{"allow":true,"values":{"password":"synthetic-app-password"}}`)))
		if valid.Code != http.StatusOK {
			t.Fatalf("corrected Allow=%d %s", valid.Code, valid.Body.String())
		}
	}
	awaitPreparedTest(t, done)
	if applies != 1 {
		t.Fatalf("corrected approval executed %d times", applies)
	}
}

// Model the narrow window before awaitPrepared observes the disconnected caller.
func TestWebSettingApprovalWithDeadCallerWithdrawsBeforeFieldValidation(t *testing.T) {
	ft := newFleetTest(t)
	preparedTestConversation(ft)
	done := startPreparedInteraction(t, ft, proto.Interaction{ID: "ix_dead_mail", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, ToolName: "persona_settings", Fields: []proto.Field{{Key: "password", Label: "Password", Secret: true}}}, approvalops.Operation{Apply: func(context.Context, proto.Resolution) (string, error) {
		t.Error("dead caller executed")
		return "", nil
	}})
	dead, cancel := context.WithCancel(context.Background())
	cancel()
	ft.s.fleet.mu.Lock()
	ft.s.fleet.interactions["ix_dead_mail"].prepared.caller = dead
	ft.s.fleet.mu.Unlock()
	w := httptest.NewRecorder()
	ft.s.fleetHandler(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/interactions/ix_dead_mail/resolve", strings.NewReader(`{"allow":true}`)))
	if w.Code != http.StatusGone {
		t.Fatalf("dead caller Allow=%d %s", w.Code, w.Body.String())
	}
	if _, pending := ft.s.pendingIx("ix_dead_mail"); pending {
		t.Fatal("dead caller card remains answerable")
	}
	awaitPreparedTest(t, done)
}
