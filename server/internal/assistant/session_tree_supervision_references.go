package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func questionNeedsMessage(ix proto.Interaction) bool {
	return ix.Kind == proto.IxQuestion || ix.Kind == proto.IxScreen && userScreen(ix) == ""
}

// The same access needed to return an answer is required to take a question.
func canAnswerQuestion(supervisor sessionReferenceRules, source sessiontree.NodeKey) sessiontree.ReferenceDecision {
	return supervisor.check(source, sessiontree.ReferenceMessage)
}

func (s *Service) cardReviewerReference(supervisor sessionReferenceRules, ix proto.Interaction) sessiontree.ReferenceDecision {
	source := s.referenceKey(ix.MachineID, ix.SessionID)
	if questionNeedsMessage(ix) {
		return canAnswerQuestion(supervisor, source)
	}
	return supervisor.check(source, sessiontree.ReferenceRead)
}

func (s *Service) checkCardReviewerReference(ctx context.Context, reviewer sessiontree.NodeKey, ix proto.Interaction) error {
	rules, err := s.sessionReferenceRules(ctx, reviewer.MachineID, reviewer.SessionID)
	if err != nil {
		return err
	}
	return s.referenceError(ctx, s.cardReviewerReference(rules, ix))
}

// Card rungs are checked before installation and again before advancing.
// Every card requires transcript visibility; questions also require message access.
func (s *Service) questionRungAccess(ctx context.Context, ix proto.Interaction, machine string, ladder []string) []bool {
	eligible := make([]bool, len(ladder))
	for i, rung := range ladder {
		key := s.supervisionRecipientKey(ctx, rung)
		if key.MachineID == "" {
			key = s.referenceKey(machine, key.SessionID)
		}
		eligible[i] = s.checkCardReviewerReference(ctx, key, ix) == nil
	}
	return eligible
}

func (s *Service) supervisionRecipientKey(ctx context.Context, recipient string) sessiontree.NodeKey {
	if machine, session, ok := parseLeaderRef(recipient); ok {
		return s.referenceKey(machine, session)
	}
	if lead := s.leaderDirectionID(ctx, s.settings(ctx), recipient); lead != "" {
		if d, ok, _ := s.directionSnapshot(ctx, lead); ok && d.MachineID != "" && d.SessionID != "" {
			return s.referenceKey(d.MachineID, d.SessionID)
		}
	}
	return s.referenceKey(s.conversationMachine(ctx, recipient, ""), recipient)
}

func (s *Service) reviewWorkerReference(rules sessionReferenceRules, t Todo) sessiontree.ReferenceDecision {
	for _, worker := range t.Agents {
		if worker.active() {
			if decision := rules.check(s.referenceKey(worker.MachineID, worker.SessionID), sessiontree.ReferenceMessage); decision != sessiontree.ReferenceAllowed {
				return decision
			}
		}
	}
	return sessiontree.ReferenceAllowed
}

func (s *Service) checkReviewWorkers(ctx context.Context, rules sessionReferenceRules, t Todo) error {
	return s.referenceError(ctx, s.reviewWorkerReference(rules, t))
}

func (s *Service) checkTreeReportParent(ctx context.Context, from, to sessiontree.NodeKey) error {
	rules, err := s.sessionReferenceRules(ctx, from.MachineID, from.SessionID)
	if err != nil {
		return err
	}
	if !rules.inTree {
		return s.referenceError(ctx, sessiontree.ReferenceReportParent)
	}
	return s.referenceError(ctx, rules.check(to, sessiontree.ReferenceReport))
}

// report signals queued before recipient binding cannot establish the report's original parent.
func (g superviseSignal) legacyTreeReport() bool {
	return g.Kind == sigReport && strings.HasPrefix(g.Key, "session_tree:")
}

func (g superviseSignal) hasReferenceRecipient() bool {
	return g.ReferenceRecipient.SessionID != ""
}

func digestRecipientMachine(machine, to string, list []superviseSignal) string {
	for _, g := range list {
		if g.ReferenceRecipient.SessionID == to && g.hasReferenceRecipient() {
			return g.ReferenceRecipient.MachineID
		}
	}
	return machine
}

func (s *Service) checkSupervisionSignalReference(ctx context.Context, recipient sessiontree.NodeKey, g superviseSignal) error {
	if g.legacyTreeReport() {
		return s.referenceError(ctx, sessiontree.ReferenceReportParent)
	}
	if g.hasReferenceRecipient() {
		if recipient != s.referenceKey(g.ReferenceRecipient.MachineID, g.ReferenceRecipient.SessionID) {
			return s.referenceError(ctx, sessiontree.ReferenceHidden)
		}
		if g.Kind == sigReport {
			return s.checkTreeReportParent(ctx, s.referenceKey(g.Machine, g.Session), recipient)
		}
		return s.checkSessionReference(ctx, g.Machine, g.Session, recipient.MachineID, recipient.SessionID, sessiontree.ReferenceMessage)
	}
	if g.Kind == sigReport && strings.HasPrefix(g.Key, "session_tree_failure:") {
		return nil // system-generated failure alerts use the existing supervision route
	}
	if g.Kind != sigAsk && g.Machine != "" && g.Session != "" {
		return s.checkSessionReference(ctx, recipient.MachineID, recipient.SessionID, g.Machine, g.Session, sessiontree.ReferenceRead)
	}
	return nil
}

var errDigestQuestionsChanged = errors.New("a rendered supervision question is no longer eligible")

func (s *Service) checkRenderedSupervisionReferences(ctx context.Context, recipient sessiontree.NodeKey, signals []superviseSignal) error {
	type renderedCard struct {
		id, kind, reviewer string
		answer             bool
		ix                 proto.Interaction
		assigned           bool
	}
	var cards []renderedCard
	for _, g := range signals {
		if err := s.checkSupervisionSignalReference(ctx, recipient, g); err != nil {
			return err
		}
		if g.Kind == sigAsk || g.Kind == sigEscalated {
			for _, card := range g.Cards {
				cards = append(cards, renderedCard{id: card.ID, kind: card.Kind, reviewer: g.To, answer: g.Kind == sigAsk})
			}
		}
	}
	if len(cards) == 0 {
		return nil
	}
	rules, err := s.sessionReferenceRules(ctx, recipient.MachineID, recipient.SessionID)
	if err != nil || !rules.inTree {
		return err
	}
	now := time.Now()
	main := s.isMain(ctx, recipient.SessionID)
	s.fleet.mu.Lock()
	for i := range cards {
		card := &cards[i]
		if p := s.fleet.interactions[card.id]; p != nil {
			card.ix = p.ix
			current := p.route.at()
			card.assigned = current != "" && (s.sameSupervisor(current, recipient.SessionID) || main && current == card.reviewer) &&
				!p.claimed && !p.told && now.Before(p.ix.ExpiresAt) &&
				(p.route.standaloneUntil.IsZero() || now.Before(p.route.standaloneUntil))
		}
	}
	s.fleet.mu.Unlock()
	for _, card := range cards {
		found := card.ix.Kind != ""
		if card.answer && (questionNeedsMessage(card.ix) || !found && (card.kind == proto.IxQuestion || card.kind == proto.IxScreen)) {
			if !card.assigned || s.cardReviewerReference(rules, card.ix) != sessiontree.ReferenceAllowed {
				return fmt.Errorf("%w: %w", errDigestQuestionsChanged, s.referenceError(ctx, sessiontree.ReferenceHidden))
			}
			continue
		}
		// Owner escalations are informational. They keep their transcript visibility check.
		if !found || rules.check(s.referenceKey(card.ix.MachineID, card.ix.SessionID), sessiontree.ReferenceRead) != sessiontree.ReferenceAllowed {
			return s.referenceError(ctx, sessiontree.ReferenceHidden)
		}
	}
	return nil
}
