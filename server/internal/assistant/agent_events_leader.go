package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentevent"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A task leader's workers report to it through the supervision digest (task_leader.go deliverToLeaderAgent): their
// reports and turn ends are its child reports. They keep the digest's own durable outbox, deduplication and receipts;
// what agent event delivery adds is its timing and its spill: the digest waits while the lead is mid-turn (at most
// agentevent.MaxHold), carries at most assistant.agent_event_batch_max entries, and a long report reaches the lead as
// a preview behind show_event.

// leaderDigestHeld says the digest for lead must wait: its session c is mid-turn and has been held less than MaxHold.
// The first hold of a stretch starts the clock; a delivery (leaderDigestSent) or an idle lead ends it.
func (s *Service) leaderDigestHeld(lead TodoAgent, c proto.Session, now time.Time) bool {
	key := [2]string{lead.MachineID, lead.SessionID}
	b := &s.agentDelivery
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	if !agentWorking(c) {
		delete(b.held, key)
		return false
	}
	since, ok := b.held[key]
	if !ok {
		b.held[key] = now
		since = now
	}
	return agentevent.Decide(agentevent.Busy(now.Sub(since))) == agentevent.Wait
}

// leaderDigestSent ends lead's hold stretch: the next report starts a new one.
func (s *Service) leaderDigestSent(lead TodoAgent) {
	b := &s.agentDelivery
	b.mu.Lock()
	delete(b.held, [2]string{lead.MachineID, lead.SessionID})
	b.mu.Unlock()
}

// spillSuperviseEntries cuts each entry's report words (Said) and detail to assistant.agent_event_runes for lead,
// keeping the full text behind show_event. entries is the copy that is rendered: the caller's fingerprints and
// deduplication keep the whole words. The same words told again keep one event (their idempotency key).
func (s *Service) spillSuperviseEntries(ctx context.Context, lead TodoAgent, entries []prompts.SuperviseEntry) []prompts.SuperviseEntry {
	limit := s.agentEventLimits(ctx).event
	spill := func(e prompts.SuperviseEntry, field, text string) string {
		if len([]rune(text)) <= limit {
			return text
		}
		sum := sha256.Sum256([]byte(text))
		idem := "report:" + e.ID + ":" + field + ":" + hex.EncodeToString(sum[:8])
		return s.spillAgentText(ctx, lead.MachineID, lead.SessionID, agentevent.SourceChildReport, idem, text, "", limit)
	}
	for i := range entries {
		entries[i].Said = spill(entries[i], "said", entries[i].Said)
		entries[i].Detail = spill(entries[i], "detail", entries[i].Detail)
	}
	return entries
}
