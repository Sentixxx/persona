package assistant

import (
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/conversationtopicsadapt"
	"github.com/nwverse/persona/server/internal/db"
)

func conversationTopicRecord(row db.AssistantConversationTopicRow) conversationtopicsadapt.Record {
	return conversationtopicsadapt.Record{
		LogicalConversationID: row.LogicalConversationID,
		ID:                    row.ID, Title: row.Title, Status: row.Status, Resolution: row.Resolution,
		TodoID: row.TodoID, TargetConversationID: row.TargetConversationID, SourceItemID: row.SourceItemID,
		UserOverride: row.UserOverride, DeletedAt: row.DeletedAt, UpdatedAt: row.UpdatedAt,
	}
}

func conversationTopicStoredRow(record conversationtopicsadapt.Record) db.AssistantConversationTopicRow {
	return db.AssistantConversationTopicRow{
		LogicalConversationID: record.LogicalConversationID,
		ID:                    record.ID, Title: record.Title, Status: record.Status, Resolution: record.Resolution,
		TodoID: record.TodoID, TargetConversationID: record.TargetConversationID, SourceItemID: record.SourceItemID,
		UserOverride: record.UserOverride, DeletedAt: record.DeletedAt, UpdatedAt: record.UpdatedAt,
	}
}

// reconcileConversationTopics merges one model proposal into the complete current board. The database repeats the
// owner/tombstone checks transactionally; this reducer makes the same rule visible and testable without IO.
func reconcileConversationTopics(current, proposed []db.AssistantConversationTopicRow, evidence map[string]string) ([]db.AssistantConversationTopicRow, error) {
	out := append([]db.AssistantConversationTopicRow(nil), current...)
	at := make(map[string]int, len(current))
	for i := range current {
		if _, exists := at[current[i].ID]; exists {
			return nil, errors.New("duplicate stored conversation topic")
		}
		at[current[i].ID] = i
	}
	seen := map[string]bool{}
	for _, candidate := range proposed {
		if seen[candidate.ID] {
			return nil, errors.New("duplicate proposed conversation topic")
		}
		seen[candidate.ID] = true
		if i, exists := at[candidate.ID]; exists && conversationtopicsadapt.CheckAutomaticWritable(conversationTopicRecord(current[i])) != nil {
			continue
		}
		normalized, err := conversationtopicsadapt.Automatic(conversationTopicRecord(candidate), evidence[candidate.ID])
		if err != nil {
			return nil, err
		}
		if i, exists := at[candidate.ID]; exists {
			out[i] = conversationTopicStoredRow(normalized)
			continue
		}
		at[candidate.ID] = len(out)
		out = append(out, conversationTopicStoredRow(normalized))
		if len(out) > db.AssistantConversationTopicsMost {
			return nil, db.ErrAssistantConversationTopicLimit
		}
	}
	return out, nil
}
