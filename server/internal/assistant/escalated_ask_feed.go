package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	escalatedAskFeedIDPrefix = "esc_"
	escalatedOutcomeKeep     = 2 * time.Hour
	escalatedOutcomeCap      = 10
	escalatedSnapshotMax     = 6
)

// escalatedAskBody is the UI-only feed entry written to the escalating conversation when ask_escalate hands a card
// to the owner. While pending the client renders the live InteractionCard inline; once resolved, withdrawn, expired
// or cancelled the entry is patched in place (without waking the assistant) so the conversation shows the outcome.
type escalatedAskBody struct {
	InteractionID string     `json:"interaction_id"`
	MachineID     string     `json:"machine_id"`
	SessionID     string     `json:"session_id"`
	SessionTitle  string     `json:"session_title,omitempty"`
	TodoID        string     `json:"todo_id,omitempty"`
	Kind          string     `json:"kind"`
	Summary       string     `json:"summary,omitempty"`
	Question      string     `json:"question,omitempty"`
	Recommend     string     `json:"recommend,omitempty"`
	Reason        string     `json:"reason,omitempty"`
	State         string     `json:"state"` // "pending", "resolved", "withdrawn", "expired", "cancelled"
	Answer        string     `json:"answer,omitempty"`
	AnsweredBy    string     `json:"answered_by,omitempty"`
	ResolvedAt    *time.Time `json:"resolved_at,omitempty"`
}

// escalatedOutcome is a recent terminal outcome of an escalated card kept for the next passive <persona-context>
// snapshot so the assistant knows what happened without being woken proactively.
type escalatedOutcome struct {
	InteractionID string
	Conversation  string
	SessionTitle  string
	TodoID        string
	State         string
	Answer        string
	At            time.Time
}

func (s *Service) appendEscalatedAskFeed(ctx context.Context, conversation, todoID string, ix proto.Interaction, d proto.Delegate) {
	if conversation == "" || ix.ID == "" {
		return
	}
	l := s.lang(ctx)
	title := strings.TrimSpace(ix.SessionTitle)
	if title == "" {
		title = short(ix.SessionID)
	}
	body := escalatedAskBody{
		InteractionID: ix.ID,
		MachineID:     ix.MachineID,
		SessionID:     ix.SessionID,
		SessionTitle:  title,
		TodoID:        todoID,
		Kind:          string(ix.Kind),
		Summary:       clip(oneLine(ix.Summary), 160),
		Question:      clip(oneLine(interactionQuestion(l, ix)), 240),
		Recommend:     clip(oneLine(d.Recommend), 160),
		Reason:        clip(oneLine(d.Reason), 240),
		State:         "pending",
	}
	if _, err := s.appendFeedOnce(ctx, escalatedAskFeedIDPrefix+ix.ID, conversation, feedEscalatedAsk, ix.ID, body); err != nil {
		s.logf("escalated ask feed %s: %v", ix.ID, err)
	}
}

func escalatedTerminalState(status, endedBy string, r *proto.Resolution) string {
	switch status {
	case "resolved":
		if r != nil && r.Dismiss {
			return "cancelled"
		}
		return "resolved"
	case "expired":
		return "expired"
	case "dismissed":
		return "cancelled"
	default:
		switch endedBy {
		case db.EndedByWithdrawn:
			return "withdrawn"
		case db.EndedByExpired:
			return "expired"
		default:
			return "cancelled"
		}
	}
}

// settleEscalatedAskFeed updates any pending escalated_ask feed card for interaction id in place, broadcasts the
// updated feed item to apps, and records a passive snapshot outcome (without waking the assistant).
func (s *Service) settleEscalatedAskFeed(ctx context.Context, id, status, endedBy string, ix *proto.Interaction, r *proto.Resolution) {
	if id == "" || status == "failed" {
		return
	}
	state := escalatedTerminalState(status, endedBy, r)
	var answer, answeredBy string
	if r != nil {
		answeredBy = r.AnsweredBy
		if state == "resolved" && ix != nil {
			answer = clip(oneLine(resolutionText(s.lang(ctx), *ix, *r)), 240)
		}
	}
	now := time.Now().UTC()
	patchMap := map[string]any{
		"state":       state,
		"resolved_at": now,
		"sent_at":     now,
	}
	if answer != "" {
		patchMap["answer"] = answer
	}
	if answeredBy != "" {
		patchMap["answered_by"] = answeredBy
	}
	patch, err := json.Marshal(patchMap)
	if err != nil {
		return
	}

	var updated []FeedItem
	if st := s.store(); st == nil {
		s.tasks.mu.Lock()
		for conv, list := range s.tasks.feed {
			for i, it := range list {
				if it.Kind != feedEscalatedAsk || it.Ref != id {
					continue
				}
				var body map[string]json.RawMessage
				_ = json.Unmarshal(it.Body, &body)
				if body == nil {
					body = map[string]json.RawMessage{}
				}
				if rawState, ok := body["state"]; ok && string(rawState) != `"pending"` {
					continue
				}
				var p map[string]json.RawMessage
				_ = json.Unmarshal(patch, &p)
				for k, v := range p {
					body[k] = v
				}
				it.Body, _ = json.Marshal(body)
				s.tasks.feed[conv][i] = it
				updated = append(updated, it)
			}
		}
		s.tasks.mu.Unlock()
	} else {
		rows, err := st.MarkFeedSent(ctx, feedEscalatedAsk, id, now.Add(time.Minute), patch)
		if err != nil {
			s.logf("escalated ask feed settle %s: %v", id, err)
			return
		}
		for _, row := range rows {
			updated = append(updated, FeedItem{
				ID:           row.ID,
				Conversation: row.Conversation,
				At:           row.At,
				Kind:         row.Kind,
				Ref:          row.Ref,
				Body:         row.Body,
			})
		}
	}

	for _, it := range updated {
		s.broadcastFeedItem(ctx, it.Conversation, it)
	}

	s.recordEscalatedOutcome(id, state, answer, ix, updated, now)
}

func (s *Service) recordEscalatedOutcome(id, state, answer string, ix *proto.Interaction, updated []FeedItem, now time.Time) {
	s.fleet.mu.Lock()
	card, hadCard := s.askUp.escalated[id]
	if hadCard && len(updated) == 0 {
		// Still track outcome if we knew it was escalated in memory.
	}
	if !hadCard && len(updated) == 0 {
		s.fleet.mu.Unlock()
		return
	}
	var conv, title, todoID string
	if hadCard {
		conv = card.conversation
		title = card.sessionTitle
		todoID = card.todo
	}
	if len(updated) > 0 {
		var b escalatedAskBody
		if json.Unmarshal(updated[0].Body, &b) == nil {
			conv = cmp.Or(conv, updated[0].Conversation)
			title = cmp.Or(title, b.SessionTitle)
			todoID = cmp.Or(todoID, b.TodoID)
		}
	}
	if ix != nil && title == "" {
		title = strings.TrimSpace(ix.SessionTitle)
	}
	if title == "" {
		title = id
	}
	// Prune stale and deduplicate by interaction id.
	kept := s.askUp.outcomes[:0]
	for _, o := range s.askUp.outcomes {
		if now.Sub(o.At) > escalatedOutcomeKeep || o.InteractionID == id {
			continue
		}
		kept = append(kept, o)
	}
	kept = append(kept, escalatedOutcome{
		InteractionID: id,
		Conversation:  conv,
		SessionTitle:  title,
		TodoID:        todoID,
		State:         state,
		Answer:        answer,
		At:            now,
	})
	if len(kept) > escalatedOutcomeCap {
		kept = kept[len(kept)-escalatedOutcomeCap:]
	}
	s.askUp.outcomes = kept
	s.fleet.mu.Unlock()
	s.snapshotStale()
}

func (s *Service) snapshotEscalatedOutcomes(ctx context.Context) []prompts.SnapshotEscalatedOutcome {
	now := time.Now()
	loc := s.location(ctx)
	s.fleet.mu.Lock()
	var fresh []escalatedOutcome
	for _, o := range s.askUp.outcomes {
		if now.Sub(o.At) <= escalatedOutcomeKeep {
			fresh = append(fresh, o)
		}
	}
	s.askUp.outcomes = fresh
	s.fleet.mu.Unlock()
	if len(fresh) == 0 {
		return nil
	}
	if len(fresh) > escalatedSnapshotMax {
		fresh = fresh[len(fresh)-escalatedSnapshotMax:]
	}
	out := make([]prompts.SnapshotEscalatedOutcome, 0, len(fresh))
	for _, o := range fresh {
		out = append(out, prompts.SnapshotEscalatedOutcome{
			InteractionID: o.InteractionID,
			SessionTitle:  o.SessionTitle,
			TodoID:        o.TodoID,
			State:         o.State,
			Answer:        o.Answer,
			At:            o.At.In(loc),
		})
	}
	return out
}
