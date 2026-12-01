package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var conversationTopicDBAt = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func conversationTopicTestKey() AssistantConversationTopicKey {
	return AssistantConversationTopicKey{MachineID: "root-machine", Space: "space-a", LogicalConversationID: "root-chat"}
}

func conversationTopicTestBoard(version int64, covered, freshness string) AssistantConversationTopicBoardRow {
	return AssistantConversationTopicBoardRow{LogicalConversationID: "root-chat", MachineID: "root-machine", Space: "space-a",
		Goal: "Decide the release plan", Version: version, CoveredThroughItemID: covered, Freshness: freshness, UpdatedAt: conversationTopicDBAt}
}

func conversationTopicTestTopic(id string) AssistantConversationTopicRow {
	return AssistantConversationTopicRow{LogicalConversationID: "root-chat", ID: id, Title: "Choose a release date", Status: "needs_action",
		SourceItemID: "item-1", UpdatedAt: conversationTopicDBAt}
}

func openConversationTopicDB(t *testing.T) *DB {
	t.Helper()
	d, _ := historyDB(t)
	if err := d.AdoptConversation(context.Background(), "root-machine", "root-chat", "segment-one", "claude", "history-one"); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestAssistantConversationTopicsRealPostgresMigrationAndIncrementalLifecycle(t *testing.T) {
	d, ctx := openConversationTopicDB(t), context.Background()
	key := conversationTopicTestKey()
	created, err := d.ApplyAssistantConversationTopicsAutomatic(ctx, key, 0,
		conversationTopicTestBoard(1, "item-1", "fresh"), []AssistantConversationTopicRow{conversationTopicTestTopic("topic-a")})
	if err != nil {
		t.Fatal(err)
	}
	if created.Board.Version != 1 || created.Board.CoveredThroughItemID != "item-1" || len(created.Topics) != 1 {
		t.Fatalf("first organization = %+v", created)
	}
	missed := conversationTopicTestTopic("topic-b")
	missed.Title = "Confirm the release owner"
	missed.SourceItemID = "item-2"
	board := conversationTopicTestBoard(2, "item-2", "fresh")
	board.UpdatedAt = conversationTopicDBAt.Add(time.Second)
	incremented, err := d.ApplyAssistantConversationTopicsAutomatic(ctx, key, 1, board, []AssistantConversationTopicRow{missed})
	if err != nil {
		t.Fatal(err)
	}
	if incremented.Board.Version != 2 || incremented.Board.CoveredThroughItemID != "item-2" || len(incremented.Topics) != 2 {
		t.Fatalf("incremental organization = %+v", incremented)
	}
	for _, table := range []string{"assistant_conversation_topic_boards", "assistant_conversation_topics"} {
		var name string
		if err := d.pool.QueryRow(ctx, `SELECT to_regclass($1)`, table).Scan(&name); err != nil || name == "" {
			t.Fatalf("migration did not create %s: %q %v", table, name, err)
		}
	}
}

func TestAssistantConversationTopicsRealPostgresMultibyteLimits(t *testing.T) {
	d, ctx := openConversationTopicDB(t), context.Background()
	key := conversationTopicTestKey()
	key.Space = strings.Repeat("界", 512)
	board := conversationTopicTestBoard(1, "item-1", "error")
	board.Space = key.Space
	board.Goal = strings.Repeat("界", 500)
	board.CoveredThroughItemID = strings.Repeat("é", 512)
	board.LastError = strings.Repeat("é", 2000)
	topic := conversationTopicTestTopic(strings.Repeat("界", 64))
	topic.Title = strings.Repeat("界", 160)
	topic.Resolution = strings.Repeat("é", 1000)
	topic.TodoID = strings.Repeat("界", 512)
	topic.TargetConversationID = strings.Repeat("é", 512)
	topic.SourceItemID = strings.Repeat("界", 512)
	created, err := d.ApplyAssistantConversationTopicsAutomatic(ctx, key, 0, board, []AssistantConversationTopicRow{topic})
	if err != nil {
		t.Fatal(err)
	}
	if created.Board.Goal != board.Goal || created.Board.Space != key.Space || created.Board.CoveredThroughItemID != board.CoveredThroughItemID || created.Board.LastError != board.LastError ||
		len(created.Topics) != 1 || created.Topics[0].ID != topic.ID || created.Topics[0].Title != topic.Title || created.Topics[0].Resolution != topic.Resolution ||
		created.Topics[0].TodoID != topic.TodoID || created.Topics[0].TargetConversationID != topic.TargetConversationID || created.Topics[0].SourceItemID != topic.SourceItemID {
		t.Fatal("valid multibyte metadata did not survive the rune-limited columns")
	}
}

func TestAssistantConversationTopicsRealPostgresLateWritesAndTombstones(t *testing.T) {
	d, ctx := openConversationTopicDB(t), context.Background()
	key := conversationTopicTestKey()
	created, err := d.ApplyAssistantConversationTopicsAutomatic(ctx, key, 0,
		conversationTopicTestBoard(1, "item-1", "fresh"), []AssistantConversationTopicRow{conversationTopicTestTopic("topic-a"), conversationTopicTestTopic("topic-b")})
	if err != nil {
		t.Fatal(err)
	}
	resolved := created.Topics[0]
	resolved.Title = "Owner wording"
	resolved.Status = "resolved"
	resolved.Resolution = "The owner decided not to proceed."
	resolved.UpdatedAt = conversationTopicDBAt.Add(time.Second)
	afterUser, err := d.ApplyAssistantConversationTopicUserPatch(ctx, key, 1, resolved)
	if err != nil {
		t.Fatal(err)
	}
	late := conversationTopicTestTopic("topic-a")
	late.Title = "Late model wording"
	late.Status = "needs_action"
	board := afterUser.Board
	board.CoveredThroughItemID = "item-2"
	board.UpdatedAt = conversationTopicDBAt.Add(2 * time.Second)
	afterLate, err := d.ApplyAssistantConversationTopicsAutomatic(ctx, key, 2, board, []AssistantConversationTopicRow{late})
	if err != nil {
		t.Fatal(err)
	}
	if got := afterLate.Topics[0]; got.Title != "Owner wording" || got.Status != "resolved" || got.Resolution != resolved.Resolution || !got.UserOverride {
		t.Fatalf("late automatic write replaced the owner correction: %+v", got)
	}
	deleted := afterLate.Topics[1]
	deleted.DeletedAt = &conversationTopicDBAt
	afterDelete, err := d.ApplyAssistantConversationTopicUserPatch(ctx, key, 3, deleted)
	if err != nil {
		t.Fatal(err)
	}
	resurrect := conversationTopicTestTopic("topic-b")
	board = afterDelete.Board
	board.CoveredThroughItemID = "item-3"
	afterResurrect, err := d.ApplyAssistantConversationTopicsAutomatic(ctx, key, 4, board, []AssistantConversationTopicRow{resurrect})
	if err != nil {
		t.Fatal(err)
	}
	if got := afterResurrect.Topics[1]; got.DeletedAt == nil || got.Title != deleted.Title {
		t.Fatalf("late automatic write resurrected a tombstone: %+v", got)
	}
}

func TestAssistantConversationTopicsRealPostgresConcurrentExpectedVersion(t *testing.T) {
	d, ctx := openConversationTopicDB(t), context.Background()
	key := conversationTopicTestKey()
	if _, err := d.ApplyAssistantConversationTopicsAutomatic(ctx, key, 0,
		conversationTopicTestBoard(1, "item-1", "fresh"), []AssistantConversationTopicRow{conversationTopicTestTopic("topic-a")}); err != nil {
		t.Fatal(err)
	}
	var won atomic.Int32
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			board := conversationTopicTestBoard(2, fmt.Sprintf("item-%d", i+2), "fresh")
			topic := conversationTopicTestTopic(fmt.Sprintf("topic-%d", i))
			_, err := d.ApplyAssistantConversationTopicsAutomatic(ctx, key, 1, board, []AssistantConversationTopicRow{topic})
			if err == nil {
				won.Add(1)
			} else if !errors.Is(err, ErrAssistantConversationTopicVersion) {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if won.Load() != 1 {
		t.Fatalf("%d writers won the same expected_version", won.Load())
	}
	got, err := d.AssistantConversationTopics(ctx, key)
	if err != nil || got.Board.Version != 2 || len(got.Topics) != 2 {
		t.Fatalf("final snapshot = %+v, %v", got, err)
	}
}

func TestAssistantConversationTopicsRealPostgresLimitAndOwnership(t *testing.T) {
	d, ctx := openConversationTopicDB(t), context.Background()
	key := conversationTopicTestKey()
	topics := make([]AssistantConversationTopicRow, AssistantConversationTopicsMost)
	for i := range topics {
		topics[i] = conversationTopicTestTopic(fmt.Sprintf("topic-%02d", i))
	}
	if _, err := d.ApplyAssistantConversationTopicsAutomatic(ctx, key, 0,
		conversationTopicTestBoard(1, "item-1", "fresh"), topics); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ApplyAssistantConversationTopicUserAdd(ctx, key, 1, conversationTopicTestTopic("topic-overflow")); !errors.Is(err, ErrAssistantConversationTopicLimit) {
		t.Fatalf("31st topic: %v", err)
	}
	for _, wrong := range []AssistantConversationTopicKey{
		{MachineID: "other-machine", Space: key.Space, LogicalConversationID: key.LogicalConversationID},
		{MachineID: key.MachineID, Space: "other-space", LogicalConversationID: key.LogicalConversationID},
		{MachineID: key.MachineID, Space: key.Space, LogicalConversationID: "other-chat"},
	} {
		if got, err := d.AssistantConversationTopics(ctx, wrong); err != nil || got != nil {
			t.Fatalf("cross-owner read %+v = %+v, %v", wrong, got, err)
		}
		if _, err := d.MarkAssistantConversationTopicsStale(ctx, wrong, 1, conversationTopicDBAt); !errors.Is(err, ErrAssistantConversationTopicNotFound) {
			t.Fatalf("cross-owner stale write %+v: %v", wrong, err)
		}
	}
}

func TestAssistantConversationTopicsRealPostgresDeleteCascades(t *testing.T) {
	d, ctx := openConversationTopicDB(t), context.Background()
	key := conversationTopicTestKey()
	if _, err := d.ApplyAssistantConversationTopicsAutomatic(ctx, key, 0,
		conversationTopicTestBoard(1, "item-1", "fresh"), []AssistantConversationTopicRow{conversationTopicTestTopic("topic-a")}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutConversationDeletion(ctx, key.MachineID, key.LogicalConversationID,
		[]byte(`{"machine_id":"root-machine","session_id":"root-chat","at":"2026-11-30T12:00:00Z"}`)); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"assistant_conversation_topic_boards", "assistant_conversation_topics"} {
		var count int
		if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("conversation deletion left %s rows: %d, %v", table, count, err)
		}
	}
}

func TestAssistantConversationTopicsRealPostgresNewMessageMarksStale(t *testing.T) {
	d, ctx := openConversationTopicDB(t), context.Background()
	key := conversationTopicTestKey()
	if _, err := d.ApplyAssistantConversationTopicsAutomatic(ctx, key, 0,
		conversationTopicTestBoard(1, "item-1", "fresh"), []AssistantConversationTopicRow{conversationTopicTestTopic("topic-a")}); err != nil {
		t.Fatal(err)
	}
	got, err := d.MarkAssistantConversationTopicsStale(ctx, key, 1, conversationTopicDBAt.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if got.Board.Freshness != "stale" || got.Board.Version != 2 || got.Board.CoveredThroughItemID != "item-1" {
		t.Fatalf("new message snapshot = %+v", got)
	}
	if _, err := d.MarkAssistantConversationTopicsStale(ctx, key, 1, conversationTopicDBAt.Add(2*time.Second)); !errors.Is(err, ErrAssistantConversationTopicVersion) {
		t.Fatalf("stale freshness writer: %v", err)
	}
}
