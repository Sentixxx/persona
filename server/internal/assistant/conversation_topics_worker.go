package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/conversationtopicsadapt"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	conversationTopicHistoryPages = 8
	conversationTopicPageSize     = 200
	conversationTopicInputRunes   = 24000
	conversationTopicItemRunes    = 2000
)

type conversationTopicJSONModel interface {
	JSONMax(context.Context, string, string, int, any) error
}

type conversationTopicWorkerBook struct {
	mu      sync.Mutex
	running map[string]bool
	dirty   map[string]bool
}

type conversationTopicJob struct {
	machine string
	id      string
}

func conversationTopicJobKey(key db.AssistantConversationTopicKey) string {
	return key.MachineID + "\x00" + key.LogicalConversationID
}

func (s *Service) scheduleConversationTopics(resolved conversationTopicResolved) {
	s.enqueueConversationTopicJob(conversationTopicJob{machine: resolved.key.MachineID, id: resolved.key.LogicalConversationID})
}

func (s *Service) enqueueConversationTopicJob(job conversationTopicJob) {
	key := job.machine + "\x00" + job.id
	b := &s.conversationTopicWorkers
	b.mu.Lock()
	if b.running[key] {
		b.dirty[key] = true
		b.mu.Unlock()
		return
	}
	if b.running == nil {
		b.running = map[string]bool{}
	}
	if b.dirty == nil {
		b.dirty = map[string]bool{}
	}
	b.running[key] = true
	b.mu.Unlock()
	go s.runConversationTopicJob(job)
}

func (s *Service) conversationTopicsDirty(key db.AssistantConversationTopicKey) {
	id := conversationTopicJobKey(key)
	b := &s.conversationTopicWorkers
	b.mu.Lock()
	if b.running[id] {
		b.dirty[id] = true
	}
	b.mu.Unlock()
}

func (s *Service) runConversationTopicJob(job conversationTopicJob) {
	key := job.machine + "\x00" + job.id
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		resolved, err := s.resolveConversationTopics(ctx, job.machine, job.id)
		if err == nil {
			err = s.organizeConversationTopics(ctx, resolved)
		}
		cancel()
		if err != nil && !errors.Is(err, context.Canceled) {
			s.logf("conversation topics: organization attempt did not commit for %s", short(job.id))
		}
		b := &s.conversationTopicWorkers
		b.mu.Lock()
		if b.dirty[key] {
			delete(b.dirty, key)
			b.mu.Unlock()
			continue
		}
		delete(b.running, key)
		b.mu.Unlock()
		return
	}
}

func (s *Service) conversationTopicsTurnSettled(ctx context.Context, machine, sid string) {
	if !s.historyEligible(ctx, machine, sid) {
		return
	}
	resolved, err := s.resolveConversationTopics(ctx, machine, sid)
	if err == nil {
		s.scheduleConversationTopics(resolved)
	}
}

type conversationTopicMaterial struct {
	ItemID string `json:"item_id"`
	Seq    int    `json:"seq"`
	Role   string `json:"role"`
	Kind   string `json:"kind"`
	Text   string `json:"text"`
}

type conversationTopicHistory struct {
	items      []proto.Item
	materials  []conversationTopicMaterial
	throughID  string
	throughSeq int
	incomplete bool
}

func conversationTopicClip(raw string, limit int) (string, bool) {
	if utf8.RuneCountInString(raw) <= limit {
		return raw, false
	}
	runes := []rune(raw)
	return string(runes[:limit]), true
}

func conversationTopicMaterials(items []proto.Item) ([]conversationTopicMaterial, bool, int) {
	if len(items) == 0 || transcript.CompletedSilentSupervisionRound(items) {
		return nil, false, 0
	}
	out := []conversationTopicMaterial{}
	used, truncated, budgetCutoff := 0, false, 0
	for _, item := range items {
		if item.Stored != nil && !item.Stored.Complete {
			truncated = true
			continue
		}
		var role, kind, text string
		switch item.Kind {
		case proto.KindText:
			if item.Role != "user" && item.Role != "assistant" {
				continue
			}
			role, kind = item.Role, item.Kind
			text = strings.TrimSpace(transcript.StripInjected(item.Text))
		case proto.KindToolUse:
			role, kind = "assistant", item.Kind
			input, clipped := conversationTopicClip(string(item.ToolInput), 500)
			truncated = truncated || clipped
			text = strings.TrimSpace(item.ToolName + " " + input)
		default:
			continue
		}
		if text == "" {
			continue
		}
		text, clipped := conversationTopicClip(text, conversationTopicItemRunes)
		truncated = truncated || clipped || item.FullSize > len(item.Text)
		if used+utf8.RuneCountInString(text) > conversationTopicInputRunes {
			truncated = true
			budgetCutoff = item.Seq
			break
		}
		used += utf8.RuneCountInString(text)
		out = append(out, conversationTopicMaterial{ItemID: item.ID, Seq: item.Seq, Role: role, Kind: kind, Text: text})
	}
	return out, truncated, budgetCutoff
}

func (h *conversationTopicHistory) excludeFrom(seq int, previousID string, previousSeq int) {
	h.throughID, h.throughSeq = previousID, previousSeq
	items := make([]proto.Item, 0, len(h.items))
	materials := make([]conversationTopicMaterial, 0, len(h.materials))
	for _, item := range h.items {
		if item.Seq >= seq {
			continue
		}
		items = append(items, item)
		if item.Seq > h.throughSeq {
			h.throughID, h.throughSeq = item.ID, item.Seq
		}
	}
	for _, material := range h.materials {
		if material.Seq < seq {
			materials = append(materials, material)
		}
	}
	h.items, h.materials = items, materials
}

func (s *Service) readConversationTopicHistory(ctx context.Context, resolved conversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot) (conversationTopicHistory, error) {
	out := conversationTopicHistory{}
	after := 0
	if snapshot != nil && snapshot.Board.History == resolved.logical.History && snapshot.Board.Epoch == resolved.logical.Epoch &&
		snapshot.Board.ProjectionVersion == resolved.logical.ProjectionVersion {
		after = snapshot.Board.CoveredThroughSeq
		out.throughID = snapshot.Board.CoveredThroughItemID
		out.throughSeq = after
	}
	previousID, previousSeq := out.throughID, out.throughSeq
	for pageIndex := 0; pageIndex < conversationTopicHistoryPages; pageIndex++ {
		cursor := after
		page, err := s.logicalHistoryPage(ctx, resolved.store, resolved.logical, historyParams{
			SessionID: resolved.logical.SessionID, After: &cursor, Limit: conversationTopicPageSize, LazyImages: true,
		})
		if err != nil {
			return out, err
		}
		out.incomplete = out.incomplete || page.Partial
		out.items = append(out.items, page.Items...)
		for _, item := range page.Items {
			if item.Seq > out.throughSeq {
				out.throughID, out.throughSeq = item.ID, item.Seq
			}
		}
		next := after
		if page.ToSeq != nil {
			next = *page.ToSeq
		}
		if !page.MoreAfter {
			break
		}
		if next <= after || pageIndex == conversationTopicHistoryPages-1 {
			out.incomplete = true
			break
		}
		after = next
	}
	materials, clipped, budgetCutoff := conversationTopicMaterials(out.items)
	out.materials = materials
	out.incomplete = out.incomplete || clipped
	if budgetCutoff > 0 {
		// Only the prefix actually offered to the model advances the cursor. The excluded tail is read again next time.
		out.excludeFrom(budgetCutoff, previousID, previousSeq)
	}
	return out, nil
}

type conversationTopicModelInput struct {
	Current []conversationTopicModelTopic `json:"current_topics"`
	New     []conversationTopicMaterial   `json:"new_history"`
}

type conversationTopicModelTopic struct {
	ID                   string `json:"id"`
	Title                string `json:"title"`
	Status               string `json:"status"`
	Resolution           string `json:"resolution,omitempty"`
	TodoID               string `json:"todo_id,omitempty"`
	TargetConversationID string `json:"target_conversation_id,omitempty"`
	SourceItemID         string `json:"source_item_id,omitempty"`
	UserOverride         bool   `json:"user_override"`
}

type conversationTopicModelResult struct {
	Goal   string                        `json:"goal"`
	Topics []conversationTopicModelTopic `json:"topics"`
}

func conversationTopicModelRows(rows []db.AssistantConversationTopicRow) []conversationTopicModelTopic {
	out := []conversationTopicModelTopic{}
	for _, row := range rows {
		if row.DeletedAt != nil {
			continue
		}
		out = append(out, conversationTopicModelTopic{ID: row.ID, Title: row.Title, Status: row.Status, Resolution: row.Resolution,
			TodoID: row.TodoID, TargetConversationID: row.TargetConversationID, SourceItemID: row.SourceItemID, UserOverride: row.UserOverride})
	}
	return out
}

func conversationTopicDeterministicID(conversation, source, title string) string {
	digest := sha256.Sum256([]byte(conversation + "\x00" + source + "\x00" + strings.TrimSpace(title)))
	return "topic_" + hex.EncodeToString(digest[:8])
}

func (s *Service) conversationTopicModel() conversationTopicJSONModel {
	if s.conversationTopicJSON != nil {
		return s.conversationTopicJSON
	}
	return s.purposeModel("kb")
}

func (s *Service) organizeConversationTopics(ctx context.Context, resolved conversationTopicResolved) error {
	snapshot, err := resolved.store.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		return err
	}
	history, err := s.readConversationTopicHistory(ctx, resolved, snapshot)
	if err != nil {
		return s.commitConversationTopicFailure(ctx, resolved, snapshot)
	}
	if len(history.items) == 0 && snapshot == nil {
		return nil
	}
	if len(history.items) == 0 && snapshot != nil && snapshot.Board.Freshness == "fresh" &&
		snapshot.Board.History == resolved.logical.History && snapshot.Board.Epoch == resolved.logical.Epoch &&
		snapshot.Board.ProjectionVersion == resolved.logical.ProjectionVersion {
		return nil
	}
	if len(history.materials) == 0 && snapshot == nil {
		return nil // greetings and silent supervision do not create an empty board
	}
	expected := int64(0)
	goal := ""
	var current []db.AssistantConversationTopicRow
	if snapshot != nil {
		expected, goal, current = snapshot.Board.Version, snapshot.Board.Goal, snapshot.Topics
	}
	proposed := []db.AssistantConversationTopicRow{}
	if len(history.materials) > 0 {
		input, err := json.Marshal(conversationTopicModelInput{Current: conversationTopicModelRows(current), New: history.materials})
		if err != nil {
			return err
		}
		var result conversationTopicModelResult
		system := prompts.RenderConversationTopicOrganization(prompts.ConversationTopicOrganization{Language: answerLanguage(s.hello(ctx).Locale)})
		if err := s.conversationTopicModel().JSONMax(ctx, system, string(input), 4000, &result); err != nil {
			return s.commitConversationTopicFailure(ctx, resolved, snapshot)
		}
		if strings.TrimSpace(result.Goal) != "" {
			goal = strings.TrimSpace(result.Goal)
		}
		if snapshot == nil && len(result.Topics) == 0 {
			return nil
		}
		sourceIDs := map[string]bool{}
		for _, item := range history.items {
			sourceIDs[item.ID] = true
		}
		currentSources := map[string]string{}
		for _, row := range current {
			currentSources[row.ID] = row.SourceItemID
		}
		now := time.Now().UTC()
		for _, candidate := range result.Topics {
			if candidate.ID == "" && candidate.SourceItemID != "" {
				for _, existing := range current {
					if existing.SourceItemID == candidate.SourceItemID {
						candidate.ID = existing.ID
						break
					}
				}
			}
			if candidate.ID == "" {
				candidate.ID = conversationTopicDeterministicID(resolved.key.LogicalConversationID, candidate.SourceItemID, candidate.Title)
			}
			if candidate.SourceItemID == "" {
				candidate.SourceItemID = currentSources[candidate.ID]
			}
			if candidate.SourceItemID == "" || !sourceIDs[candidate.SourceItemID] && currentSources[candidate.ID] != candidate.SourceItemID {
				return s.commitConversationTopicFailure(ctx, resolved, snapshot)
			}
			if candidate.Status == "" {
				candidate.Status = "needs_action"
			}
			proposed = append(proposed, db.AssistantConversationTopicRow{LogicalConversationID: resolved.key.LogicalConversationID,
				ID: candidate.ID, Title: candidate.Title, Status: candidate.Status, Resolution: candidate.Resolution,
				TodoID: candidate.TodoID, TargetConversationID: candidate.TargetConversationID, SourceItemID: candidate.SourceItemID, UpdatedAt: now})
		}
	}
	evidence := map[string]string{}
	for _, candidate := range proposed {
		evidence[candidate.ID] = s.conversationTopicProofFromItems(ctx, resolved, snapshot, candidate, history.items)
	}
	merged, err := reconcileConversationTopics(current, proposed, evidence)
	if err != nil {
		return s.commitConversationTopicFailure(ctx, resolved, snapshot)
	}
	freshness, err := conversationtopicsadapt.OrganizationFreshness("complete")
	if history.throughID == "" || history.throughSeq <= 0 {
		freshness, err = conversationtopicsadapt.OrganizationFreshness("incomplete")
	} else if history.incomplete {
		freshness, err = conversationtopicsadapt.OrganizationFreshness("incomplete")
	}
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: resolved.key.LogicalConversationID,
		MachineID: resolved.key.MachineID, Space: resolved.key.Space, Goal: goal, CoveredThroughItemID: history.throughID,
		CoveredThroughSeq: history.throughSeq, History: resolved.logical.History, Epoch: resolved.logical.Epoch,
		ProjectionVersion: resolved.logical.ProjectionVersion, Freshness: freshness.Freshness, UpdatedAt: now}
	if err := conversationtopicsadapt.AutomaticBoard(conversationtopicsadapt.Record{MachineID: board.MachineID, Space: board.Space,
		LogicalConversationID: board.LogicalConversationID, Goal: board.Goal, CoveredThroughItemID: board.CoveredThroughItemID,
		CoveredThroughSeq: board.CoveredThroughSeq, History: board.History, Epoch: board.Epoch, ProjectionVersion: board.ProjectionVersion,
		Freshness: board.Freshness, UpdatedAt: board.UpdatedAt}); err != nil {
		return s.commitConversationTopicFailure(ctx, resolved, snapshot)
	}
	updated, err := resolved.store.ApplyAssistantConversationTopicsAutomatic(ctx, resolved.key, expected, board, merged)
	if errors.Is(err, db.ErrAssistantConversationTopicVersion) {
		s.conversationTopicsDirty(resolved.key)
		return nil
	}
	if err != nil {
		return err
	}
	s.conversationTopicsChanged(resolved.key, updated.Board.Version)
	return nil
}

func (s *Service) commitConversationTopicFailure(ctx context.Context, resolved conversationTopicResolved,
	snapshot *db.AssistantConversationTopicSnapshot) error {
	expected := int64(0)
	board := db.AssistantConversationTopicBoardRow{LogicalConversationID: resolved.key.LogicalConversationID,
		MachineID: resolved.key.MachineID, Space: resolved.key.Space, History: resolved.logical.History,
		Epoch: resolved.logical.Epoch, ProjectionVersion: resolved.logical.ProjectionVersion,
		Freshness: "error", LastError: "organization_failed", UpdatedAt: time.Now().UTC()}
	if snapshot != nil {
		expected = snapshot.Board.Version
		board.Goal = snapshot.Board.Goal
		board.CoveredThroughItemID = snapshot.Board.CoveredThroughItemID
		board.CoveredThroughSeq = snapshot.Board.CoveredThroughSeq
		board.History = snapshot.Board.History
		board.Epoch = snapshot.Board.Epoch
		board.ProjectionVersion = snapshot.Board.ProjectionVersion
	}
	updated, err := resolved.store.ApplyAssistantConversationTopicsAutomatic(ctx, resolved.key, expected, board, nil)
	if errors.Is(err, db.ErrAssistantConversationTopicVersion) {
		s.conversationTopicsDirty(resolved.key)
		return nil
	}
	if err == nil {
		s.conversationTopicsChanged(resolved.key, updated.Board.Version)
	}
	return err
}
