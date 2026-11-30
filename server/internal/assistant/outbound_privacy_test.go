package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestOwnedSupervisorFollowUpSkipsPrivacyCard(t *testing.T) {
	for _, side := range []string{"main", "direction"} {
		t.Run(side, func(t *testing.T) {
			leader := side == "direction"
			e := newRouteEnv(t, nil, leader)
			caller := "conv1"
			if leader {
				caller = "lead1"
			}
			// The old gate classifies the follow-up as sensitive and waits for a card.
			e.s.noInfoTag = false
			e.f.fakeModel(t)
			if !e.s.infoTagConfigured(t.Context()) {
				t.Fatal("the existing privacy model must be active in this fixture")
			}
			e.f.mu.Lock()
			e.f.infoTag = `{"categories":["finance"]}`
			e.f.mu.Unlock()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			text := "Please verify the API quota and report who owns the fix."
			result, err := e.s.runTool(ctx, "server", caller, "agent_send", standingJSON(t, map[string]string{
				"machine": "mac", "session_id": "worker-1", "text": text,
			}))
			e.f.mu.Lock()
			modelCalls, sends := len(e.f.infoTagAsked), len(e.f.agentSent)
			e.f.mu.Unlock()
			if err != nil || sends != 1 || modelCalls != 0 {
				t.Fatalf("owned follow-up should send once without screening: result=%q err=%v sends=%d model=%d", result, err, sends, modelCalls)
			}
			for _, ix := range e.s.pendingQuestions() {
				if ix.ToolName == "agent_send" {
					t.Fatal("owned follow-up created a privacy card")
				}
			}
		})
	}
}

func TestOutboundPrivacyScreenAtMessageSend(t *testing.T) {
	for _, tc := range []struct {
		name, mode, text, answer string
		down, needsCard          bool
		delay                    time.Duration
		modelCalls               int
	}{
		{name: "project terms", text: "请确认接口额度、费用和谁负责发布", answer: `{"categories":["finance"]}`}, // i18n-ignore: Chinese regression fixture
		{name: "technical candidate", text: "Test the bank transfer flow with 20 dollars of fake funds.", answer: `{"categories":[]}`, modelCalls: 1},
		{name: "national ID", text: "My national ID number is 11010519491231002X.", answer: `{"categories":["legal_id"]}`, needsCard: true, modelCalls: 1},
		{name: "phone", text: "My personal phone is +1 (202) 555-0142.", answer: `{"categories":["legal_id"]}`, needsCard: true, modelCalls: 1},
		{name: "failed model", text: "The patient's medical diagnosis is in this message.", down: true, needsCard: true, modelCalls: 1},
		{name: "model timeout", text: "Here is the prescription.", delay: 10 * time.Second, needsCard: true, modelCalls: 1},
		{name: "uncertain model", text: "Here is the prescription.", answer: `{"categories":["uncertain"]}`, needsCard: true, modelCalls: 1},
		{name: "missing verdict", text: "Here is the prescription.", answer: `{}`, needsCard: true, modelCalls: 1},
		{name: "rules only", mode: privacyRules, text: "My personal phone is +1 (202) 555-0142.", needsCard: true},
		{name: "model only", mode: privacyModel, text: "I am worried about my health.", answer: `{"categories":["health"]}`, needsCard: true, modelCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, st, transport, _ := outboundTestHub(t)
			putMessageGrant(t, st, "assistant_message")
			if tc.mode != "" {
				if err := st.PutSetting(t.Context(), outboundPrivacyKey, tc.mode); err != nil {
					t.Fatal(err)
				}
			}
			h.noInfoTag = false
			h.f.fakeModel(t)
			h.f.mu.Lock()
			h.f.infoTag, h.f.infoTagFails = tc.answer, tc.down
			h.f.outboundPrivacyModelDelay = tc.delay
			h.f.mu.Unlock()
			raw := standingJSON(t, map[string]string{
				"channel": "larkcli", "target": "oc_example_group", "text": tc.text, "idempotency_key": "privacy-test",
			})
			ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := h.toolMessageSend(ctx, "server", "s1", raw)
				done <- err
			}()
			if tc.needsCard {
				card, ok := awaitCard(h.Service)
				if !ok || card.ToolName != "message_send" || !card.OutwardWrite || !card.Private ||
					!strings.HasPrefix(card.Summary, i18n.T(h.lang(ctx), "assistant-outbound.privacy_review")) || len(transport.got) != 0 {
					t.Fatalf("privacy card should precede any external write: present=%v tool=%q sends=%d", ok, card.ToolName, len(transport.got))
				}
				decline := false
				if _, err := h.Action(ctx, Action{Op: "answer", InteractionID: card.ID,
					Answer: standingJSON(t, proto.Resolution{Allow: &decline})}); err != nil {
					t.Fatal(err)
				}
			}
			if err := <-done; !tc.needsCard && err != nil {
				t.Fatal(err)
			}
			h.f.mu.Lock()
			modelCalls := len(h.f.infoTagAsked)
			h.f.mu.Unlock()
			if modelCalls != tc.modelCalls {
				t.Errorf("model calls = %d, want %d", modelCalls, tc.modelCalls)
			}
			wantSends := 1
			if tc.needsCard {
				wantSends = 0
			}
			if len(transport.got) != wantSends {
				t.Fatalf("sends = %d, want %d", len(transport.got), wantSends)
			}
		})
	}
}

func TestOutboundPrivacyPrompt(t *testing.T) {
	golden(t, "info_tag.outbound", prompts.RenderInfoTag(prompts.InfoTag{Outbound: true}))
}
