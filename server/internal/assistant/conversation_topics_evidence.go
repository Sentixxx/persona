package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func conversationSendTool(name string) bool {
	name = compat.CanonicalMCPToolName(strings.TrimSpace(name))
	return name == "conversation_send" || slices.Contains(compat.MCPToolNames([]string{"conversation_send"}), name)
}

func (s *Service) conversationTopicProof(ctx context.Context, resolved conversationTopicResolved,
	current *db.AssistantConversationTopicSnapshot, topic db.AssistantConversationTopicRow) (string, error) {
	if topic.Status != "handed_off" {
		return "none", nil
	}
	page, err := s.logicalHistoryPage(ctx, resolved.store, resolved.logical, historyParams{SessionID: resolved.logical.SessionID, Turns: 6, LazyImages: true})
	if err != nil {
		return "none", nil
	}
	return s.conversationTopicProofFromItems(ctx, resolved, current, topic, page.Items), nil
}

func (s *Service) conversationTopicProofFromItems(ctx context.Context, resolved conversationTopicResolved,
	current *db.AssistantConversationTopicSnapshot, topic db.AssistantConversationTopicRow, items []proto.Item) string {
	if topic.Status != "handed_off" {
		return "none"
	}
	// A previously verified handoff stays verified when its source leaves the incremental page or the linked work later
	// changes state. The read projection exposes that newer to-do state without rewriting the discussion's history.
	if current != nil {
		for _, old := range current.Topics {
			if old.ID == topic.ID && old.Status == "handed_off" && old.TodoID == topic.TodoID &&
				old.TargetConversationID == topic.TargetConversationID && old.SourceItemID == topic.SourceItemID && old.DeletedAt == nil {
				if topic.TodoID != "" {
					return "todo"
				}
				if topic.TargetConversationID != "" {
					return "delivered"
				}
			}
		}
	}
	if topic.TodoID != "" {
		if err := s.ensureTodosLoaded(ctx); err == nil {
			if todo, ok := s.todoNow(topic.TodoID); ok && todo.MergedInto == "" && todo.CancelledAt == nil {
				return "todo"
			}
		}
	}
	if topic.TargetConversationID == "" {
		return "none"
	}
	space := resolved.key.Space
	for _, item := range items {
		if item.ID != topic.SourceItemID || item.Kind != proto.KindToolUse || !conversationSendTool(item.ToolName) || item.TS.IsZero() {
			continue
		}
		var call struct {
			ID   string `json:"id"`
			Text string `json:"text"`
			Wake *bool  `json:"wake"`
		}
		if json.Unmarshal(item.ToolInput, &call) != nil || strings.TrimSpace(call.Text) == "" {
			return "none"
		}
		if call.Wake != nil && !*call.Wake {
			return "queued"
		}
		target, err := s.spaceConversationOnMachine(ctx, resolved.key.MachineID, call.ID, &space)
		if err != nil || target.SessionID != topic.TargetConversationID {
			return "none"
		}
		msg := relayMsg{From: resolved.logical.SessionID, Tool: "conversation_send", Text: call.Text, At: item.TS, TriedAt: item.TS}
		arrived, err := s.relayArrived(target.MachineID, target.SessionID, msg)
		if err == nil && arrived {
			return "delivered"
		}
		return "none"
	}
	return "none"
}
