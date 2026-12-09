package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestEscalatedAskFeedPendingAndWithdrawn(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub()
	s := withSettings(t, f, New(Options{Hub: f, Logf: testLogf(t)}))

	ix := proto.Interaction{
		ID:           "work_esc_withdraw_1",
		MachineID:    "devbox",
		SessionID:    "agy-t1rk",
		SessionTitle: "Summarize Lark Document",
		Kind:         proto.IxQuestion,
		Delegating:   true,
		Summary:      "Choose next batch",
		Questions: []proto.Question{{
			Question: "Which batch first?",
			Options:  []proto.QuestionOption{{Label: "Direct fixes"}, {Label: "Runtime P0"}},
		}},
		CreatedAt: time.Now(),
		ExpiresAt: time.Now().Add(time.Hour),
	}
	s.fleet.mu.Lock()
	if s.fleet.interactions == nil {
		s.fleet.interactions = map[string]*pending{}
	}
	s.fleet.interactions[ix.ID] = &pending{
		ix: ix,
		route: &askRoute{
			ladder: []string{"main-conv"},
			step:   0,
		},
	}
	s.fleet.mu.Unlock()

	args, _ := json.Marshal(map[string]any{
		"interaction_id": ix.ID,
		"reason":         "Owner priority call",
		"recommend":      "Direct fixes",
		"why_owner":      "priority",
	})
	if _, err := s.toolAskEscalate(ctx, "main-conv", args); err != nil {
		t.Fatalf("toolAskEscalate: %v", err)
	}

	s.tasks.mu.Lock()
	feed := append([]FeedItem(nil), s.tasks.feed["main-conv"]...)
	s.tasks.mu.Unlock()
	if len(feed) != 1 || feed[0].Kind != feedEscalatedAsk || feed[0].Ref != ix.ID {
		t.Fatalf("feed after escalate = %+v, want 1 escalated_ask item", feed)
	}
	var body escalatedAskBody
	if err := json.Unmarshal(feed[0].Body, &body); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if body.State != "pending" || body.SessionTitle != "Summarize Lark Document" || body.Recommend != "Direct fixes" {
		t.Fatalf("unexpected pending body: %+v", body)
	}

	// Simulate user replying directly in the target session -> card withdrawn.
	if err := s.recordEndStrictBy(ix.ID, "cancelled", db.EndedByWithdrawn, nil); err != nil {
		t.Fatalf("recordEndStrictBy: %v", err)
	}

	s.tasks.mu.Lock()
	feed = append([]FeedItem(nil), s.tasks.feed["main-conv"]...)
	s.tasks.mu.Unlock()
	if len(feed) != 1 {
		t.Fatalf("feed count after withdraw = %d, want 1 (in-place update)", len(feed))
	}
	body = escalatedAskBody{}
	if err := json.Unmarshal(feed[0].Body, &body); err != nil {
		t.Fatalf("unmarshal settled body: %v", err)
	}
	if body.State != "withdrawn" || body.ResolvedAt == nil {
		t.Fatalf("unexpected withdrawn body: %+v", body)
	}

	outcomes := s.snapshotEscalatedOutcomes(ctx)
	if len(outcomes) != 1 || outcomes[0].State != "withdrawn" || outcomes[0].SessionTitle != "Summarize Lark Document" {
		t.Fatalf("snapshotEscalatedOutcomes = %+v", outcomes)
	}
	rendered := prompts.RenderSnapshot(prompts.Snapshot{
		Now:               time.Now(),
		Zone:              "Asia/Shanghai",
		EscalatedOutcomes: outcomes,
	})
	if !strings.Contains(rendered, "Summarize Lark Document") || !strings.Contains(rendered, "已在原会话直接回复，卡片已撤回") {
		t.Fatalf("rendered snapshot missing withdrawn outcome:\n%s", rendered)
	}
}

func TestEscalatedAskFeedResolvedRecordsChoice(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub()
	s := withSettings(t, f, New(Options{Hub: f, Logf: testLogf(t)}))

	ix := proto.Interaction{
		ID:           "work_esc_resolve_1",
		MachineID:    "devbox",
		SessionID:    "agy-t1rk",
		SessionTitle: "Summarize Lark Document",
		Kind:         proto.IxQuestion,
		Summary:      "Choose next batch",
		Questions: []proto.Question{{
			Question: "Which batch first?",
			Options:  []proto.QuestionOption{{Label: "Direct fixes"}, {Label: "Runtime P0"}},
		}},
		CreatedAt: time.Now(),
		ExpiresAt: time.Now().Add(time.Hour),
	}
	s.appendEscalatedAskFeed(ctx, "main-conv", "", ix, proto.Delegate{Reason: "Priority", Recommend: "Direct fixes"})

	res := proto.Resolution{Answers: map[string]string{"Which batch first?": "Direct fixes"}}
	s.escalatedResolved(ctx, ix, res, "resolved")

	s.tasks.mu.Lock()
	feed := append([]FeedItem(nil), s.tasks.feed["main-conv"]...)
	s.tasks.mu.Unlock()
	if len(feed) != 1 {
		t.Fatalf("feed count = %d, want 1", len(feed))
	}
	var body escalatedAskBody
	if err := json.Unmarshal(feed[0].Body, &body); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if body.State != "resolved" || !strings.Contains(body.Answer, "Direct fixes") {
		t.Fatalf("unexpected resolved body: %+v", body)
	}

	outcomes := s.snapshotEscalatedOutcomes(ctx)
	if len(outcomes) != 1 || outcomes[0].State != "resolved" || !strings.Contains(outcomes[0].Answer, "Direct fixes") {
		t.Fatalf("snapshotEscalatedOutcomes = %+v", outcomes)
	}
}
