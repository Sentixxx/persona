package assistant

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationtopics"
	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/conversationtopicsadapt"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

var conversationTopicTestAt = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func conversationTopicRow(id, title, status string) db.AssistantConversationTopicRow {
	return db.AssistantConversationTopicRow{LogicalConversationID: "conversation-a", ID: id, Title: title, Status: status,
		SourceItemID: "item-1", UpdatedAt: conversationTopicTestAt}
}

func TestConversationTopicsFirstAutomaticOrganization(t *testing.T) {
	got, err := reconcileConversationTopics(nil, []db.AssistantConversationTopicRow{
		conversationTopicRow("topic-a", "Choose a launch date", "needs_action"),
	}, map[string]string{"topic-a": "none"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "topic-a" || got[0].Status != "needs_action" {
		t.Fatalf("first organization = %+v", got)
	}
}

func TestConversationTopicsIncrementalOrganizationAddsAMissedTopic(t *testing.T) {
	current := []db.AssistantConversationTopicRow{conversationTopicRow("topic-a", "Choose a launch date", "resolved")}
	got, err := reconcileConversationTopics(current, []db.AssistantConversationTopicRow{
		conversationTopicRow("topic-b", "Confirm the release owner", "needs_action"),
	}, map[string]string{"topic-b": "none"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "topic-a" || got[1].ID != "topic-b" {
		t.Fatalf("incremental organization = %+v", got)
	}
	if got[0].Status != "resolved" {
		t.Fatal("an unrelated resolved topic was rewritten")
	}
}

func TestConversationTopicsLateModelWritePreservesOwnerCorrectionAndTombstone(t *testing.T) {
	deletedAt := conversationTopicTestAt.Add(time.Minute)
	resolved := conversationTopicRow("topic-a", "Owner wording", "resolved")
	resolved.Resolution = "The owner decided not to proceed."
	resolved.UserOverride = true
	deleted := conversationTopicRow("topic-b", "Deleted topic", "needs_action")
	deleted.DeletedAt = &deletedAt
	current := []db.AssistantConversationTopicRow{resolved, deleted}
	got, err := reconcileConversationTopics(current, []db.AssistantConversationTopicRow{
		conversationTopicRow("topic-a", "Model replacement", "needs_action"),
		conversationTopicRow("topic-b", "Resurrected topic", "needs_action"),
	}, map[string]string{"topic-a": "none", "topic-b": "none"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Title != "Owner wording" || got[0].Status != "resolved" || got[0].Resolution != resolved.Resolution {
		t.Fatalf("late model write replaced the owner correction: %+v", got)
	}
	if got[1].DeletedAt == nil || !got[1].DeletedAt.Equal(deletedAt) || got[1].Title != "Deleted topic" {
		t.Fatalf("late model write resurrected a tombstone: %+v", got[1])
	}
}

func TestConversationTopicsPreviouslyVerifiedHandoffSurvivesLinkChanges(t *testing.T) {
	old := conversationTopicRow("topic-a", "Hand off the release", "handed_off")
	old.TodoID = "todo-missing-now"
	old.SourceItemID = "item-old"
	current := &db.AssistantConversationTopicSnapshot{Topics: []db.AssistantConversationTopicRow{old}}
	proof := (withKnowledge(&Service{})).conversationTopicProofFromItems(t.Context(), conversationTopicResolved{}, current, old, nil)
	if proof != "todo" {
		t.Fatalf("an already verified to-do handoff was rejudged by its later deletion: %q", proof)
	}
	old.TodoID = ""
	old.TargetConversationID = "conversation-b"
	current.Topics[0] = old
	proof = (withKnowledge(&Service{})).conversationTopicProofFromItems(t.Context(), conversationTopicResolved{}, current, old, nil)
	if proof != "delivered" {
		t.Fatalf("an already verified conversation handoff left the incremental page: %q", proof)
	}
}

func TestConversationTopicsQueuedConversationSendStaysNeedsAction(t *testing.T) {
	queued := conversationTopicRow("topic-a", "Ask another conversation", "handed_off")
	queued.TargetConversationID = "conversation-b"
	got, err := reconcileConversationTopics(nil, []db.AssistantConversationTopicRow{queued}, map[string]string{"topic-a": "queued"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Status != "needs_action" {
		t.Fatalf("queued handoff = %+v", got)
	}
	queued.ID = "topic-b"
	got, err = reconcileConversationTopics(nil, []db.AssistantConversationTopicRow{queued}, map[string]string{"topic-b": "delivered"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Status != "handed_off" {
		t.Fatalf("confirmed delivery = %+v", got)
	}
}

func TestConversationTopicsNewMessageMarksBoardStale(t *testing.T) {
	got, err := conversationtopicsadapt.Stale("fresh")
	if err != nil {
		t.Fatal(err)
	}
	if got.Freshness != "stale" {
		t.Fatalf("freshness = %q", got.Freshness)
	}
	if conversationtopics.FreshnessAfterMessage(conversationtopics.FreshnessFresh()) != conversationtopics.FreshnessStale() {
		t.Fatal("new content did not invalidate the coverage watermark")
	}
}

func TestConversationTopicsReducerKeepsTheThirtyTopicLimit(t *testing.T) {
	proposed := make([]db.AssistantConversationTopicRow, 31)
	evidence := map[string]string{}
	for i := range proposed {
		id := string(rune('a'+i/26)) + string(rune('a'+i%26))
		proposed[i] = conversationTopicRow(id, "Topic", "needs_action")
		evidence[id] = "none"
	}
	if _, err := reconcileConversationTopics(nil, proposed, evidence); err == nil {
		t.Fatal("31 topics exceeded the per-conversation limit")
	}
}

func TestConversationTopicsInputBudgetDoesNotCoverTheUnreadTail(t *testing.T) {
	items := make([]proto.Item, 14)
	for i := range items {
		items[i] = proto.Item{ID: fmt.Sprintf("item-%d", i+1), Seq: i + 1, Role: "user", Kind: proto.KindText,
			Text: strings.Repeat("x", conversationTopicItemRunes)}
	}
	materials, truncated, cutoff := conversationTopicMaterials(items)
	if !truncated || cutoff == 0 || len(materials) == 0 {
		t.Fatalf("budget result: materials=%d truncated=%v cutoff=%d", len(materials), truncated, cutoff)
	}
	history := conversationTopicHistory{items: items, materials: materials, throughID: "item-14", throughSeq: 14}
	history.excludeFrom(cutoff, "previous", 7)
	if history.throughID != fmt.Sprintf("item-%d", cutoff-1) || history.throughSeq != cutoff-1 {
		t.Fatalf("coverage advanced over unread input: %+v", history)
	}
	for _, item := range history.items {
		if item.Seq >= cutoff {
			t.Fatalf("unread item %d remained in the model batch", item.Seq)
		}
	}
}

func TestConversationTopicsPagedHistoryBudgetRewindsCoverage(t *testing.T) {
	s, _, _, runtime, _ := conversationTopicIntegrationFixture(t)
	after := 0
	items := make([]proto.Item, logicalPageLimit(historyParams{After: &after})+1)
	for i := range items {
		items[i] = proto.Item{ID: fmt.Sprintf("item-%d", i+1), Seq: i + 1, Role: "user", Kind: proto.KindText,
			Text: strings.Repeat("x", conversationTopicItemRunes)}
	}
	runtime.items = items
	resolved, err := s.resolveConversationTopics(t.Context(), "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	history, err := s.readConversationTopicHistory(t.Context(), resolved, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, truncated, budgetCutoff := conversationTopicMaterials(items)
	if !truncated || budgetCutoff == 0 {
		t.Fatalf("test input did not exceed the rune budget: cutoff=%d", budgetCutoff)
	}
	if history.throughSeq >= budgetCutoff || history.throughSeq != budgetCutoff-1 {
		t.Fatalf("coverage = (%q, %d), budget cutoff = %d", history.throughID, history.throughSeq, budgetCutoff)
	}
	runtime.mu.Lock()
	reads := runtime.reads
	runtime.mu.Unlock()
	if reads < 2 {
		t.Fatalf("test input used %d page(s), want a paginated read", reads)
	}
}

func TestConversationTopicsOversizeGoalCommitsFailure(t *testing.T) {
	s, f, d, runtime, model := conversationTopicIntegrationFixture(t)
	topic := conversationTopicModelTopic{ID: "topic-a", Title: "Choose the release date", Status: "needs_action", SourceItemID: "item-1"}
	model.results = []conversationTopicModelResult{
		{Goal: "Keep the existing goal", Topics: []conversationTopicModelTopic{topic}},
		{Goal: strings.Repeat("界", 501), Topics: []conversationTopicModelTopic{topic}},
	}
	resolved, err := s.resolveConversationTopics(t.Context(), "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.organizeConversationTopics(t.Context(), resolved); err != nil {
		t.Fatal(err)
	}
	runtime.items = append(runtime.items, proto.Item{ID: "item-2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "New work arrived"})
	f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 101})
	if err := s.organizeConversationTopics(t.Context(), resolved); err != nil {
		t.Fatal(err)
	}
	snapshot, err := d.AssistantConversationTopics(t.Context(), resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Board.Freshness != "error" || snapshot.Board.LastError != "organization_failed" || snapshot.Board.Goal != "Keep the existing goal" || snapshot.Board.Version != 2 {
		t.Fatalf("oversize goal did not commit a recoverable failure: %+v", snapshot.Board)
	}
}

func TestConversationTopicsFailureKeepsTheOldHistoryGeneration(t *testing.T) {
	s, _, d, _, _ := conversationTopicIntegrationFixture(t)
	ctx := t.Context()
	resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: resolved.key.LogicalConversationID,
		MachineID: resolved.key.MachineID, Space: resolved.key.Space, History: "old-history", Epoch: 4, ProjectionVersion: 9,
		CoveredThroughItemID: "old-item", CoveredThroughSeq: 12, Freshness: "stale", UpdatedAt: conversationTopicTestAt}
	snapshot, err := d.ApplyAssistantConversationTopicsAutomatic(ctx, resolved.key, 0, board, nil)
	if err != nil {
		t.Fatal(err)
	}
	resolved.logical.History = "new-history"
	resolved.logical.Epoch = 5
	resolved.logical.ProjectionVersion = 10
	if err := s.commitConversationTopicFailure(ctx, resolved, snapshot); err != nil {
		t.Fatal(err)
	}
	got, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	if got.Board.History != "old-history" || got.Board.Epoch != 4 || got.Board.ProjectionVersion != 9 || got.Board.CoveredThroughSeq != 12 {
		t.Fatalf("failure rebound an old cursor to a new generation: %+v", got.Board)
	}
	if got.Board.Freshness != "error" || got.Board.LastError != "organization_failed" {
		t.Fatalf("failure did not persist its stable diagnostic: %+v", got.Board)
	}
}
