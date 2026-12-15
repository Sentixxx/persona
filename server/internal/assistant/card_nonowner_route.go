package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// nonOwnerCardTarget is the card delivery adapter for callers that only need a session ID.
func (s *Service) nonOwnerCardTarget(ctx context.Context, machine, sessionID string) (target string, standalone bool) {
	subject, standalone := s.cardDeliverySubject(ctx, deliveryCard, machine, sessionID)
	to, err := s.resolveTargetSession(ctx, subject, true)
	if err != nil {
		s.logf("card target %s: %v", sessionID, err)
		return "", standalone
	}
	return to.SessionID, standalone
}

func (s *Service) cardDeliverySubject(ctx context.Context, kind deliveryKind, machine, sessionID string) (deliverySubject, bool) {
	subject := deliverySubject{Kind: kind, Source: SessionRef{MachineID: machine, SessionID: sessionID}, Review: true}
	if machine == "" || sessionID == "" || s.ensureTodosLoaded(ctx) != nil {
		return subject, false
	}
	t, found := s.todoOfSession(ctx, s.canonical(machine), sessionID)
	if found {
		subject.TodoID = t.ID
	}
	return subject, !found
}

// A private App-only card only needs to know whether a to-do owns the
// session. Resolving the recipient can activate a dormant project.
func (s *Service) standaloneCardSession(ctx context.Context, machine, session string) bool {
	if machine == "" || session == "" || s.ensureTodosLoaded(ctx) != nil {
		return false
	}
	_, found := s.todoOfSession(ctx, s.canonical(machine), session)
	return !found
}

func (s *Service) cardSupervisor(ctx context.Context, cfg Settings, t Todo) string {
	id := s.effectiveSupervisor(ctx, cfg, t)
	if id == "" || id == cfg.Main {
		return id
	}
	p, err := s.projectManagerBinding(ctx, id)
	if err != nil {
		return cfg.Main
	}
	if projects.RetiredProject(p) {
		return s.projects().ProjectManagerHandback(ctx, p, settingsViewOf(cfg))
	}
	return id
}

// scheduleFailureTarget resolves who handles a failed scheduled run instead of pushing it to the
// owner: the supervisor of the task's originating session (if any), the originating leader/main
// conversation itself, or the main conversation. Returns ("", false) when none is configured.
func (s *Service) scheduleFailureTarget(ctx context.Context, t Task) (string, bool) {
	subject, _ := s.cardDeliverySubject(ctx, deliveryCard, cmp.Or(t.MachineID, s.settings(ctx).MachineID), t.SessionID)
	subject.Review, subject.Scheduled = false, true
	to, err := s.resolveTargetSession(ctx, subject, true)
	return to.SessionID, err == nil && to.SessionID != ""
}

// handNonOwnerCard gives an internal decision an accountable reviewer and active,
// durable delivery. The pending interaction owns its answer and expiry; stale
// relays cannot authorize another occurrence. Owner-only cards stay out of it.
func (s *Service) handNonOwnerCard(ix proto.Interaction) bool {
	if nativeLocalApproval(ix) && !ix.Private && !s.activeInternalCard(ix) {
		return false
	}
	// Preserve the existing private standalone permission's App-only boundary:
	// it is neither supervisor-readable nor an alert on another surface.
	if ix.Private && !secretOrForm(ix) && ix.Kind == proto.IxPermission && s.inputCardSource(ix, false) == cardAgentPermission {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if s.standaloneCardSession(ctx, ix.MachineID, ix.SessionID) && !s.settings(ctx).supervisorConversation(ix.SessionID) && !s.isLeader(ctx, ix.SessionID) {
			s.fleet.mu.Lock()
			p := s.fleet.interactions[ix.ID]
			if p == nil || p.claimed || !p.ix.CreatedAt.Equal(ix.CreatedAt) {
				s.fleet.mu.Unlock()
				return true
			}
			p.route, p.ix.Delegating = nil, false
			shown := p.ix
			s.fleet.mu.Unlock()
			s.show(shown)
			return true
		}
	}
	// A private ("Just me") internal ask_user cannot be sent to a supervisor and must never fall through
	// to an owner push as an untagged category-0 ask_user.
	if ix.Private && ix.ToolName == "ask_user" && questionOwnerSource(ix) == "" && !ix.DecisionClass.Valid() {
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_unavailable", map[string]any{"id": ix.ID, "source": cardAskUser, "reason": "private_turn"})
		_ = s.resolveRemembered(ix.ID, proto.Resolution{Dismiss: true, Reason: "internal_private_unavailable"}, false)
		return true
	}
	if !s.internalCard(ix) {
		return false
	}
	src := s.inputCardSource(ix, false)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg := s.settings(ctx)
	supervisorConversation := cfg.supervisorConversation(ix.SessionID) || s.isLeader(ctx, ix.SessionID)
	unattended, turnErr := s.unattendedAssistantPermission(ctx, ix)
	if turnErr != nil && !supervisorConversation {
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_unavailable", reviewerUnavailableEvent(ix.ID, src, "turn_unavailable", turnErr))
		_ = s.resolveRemembered(ix.ID, proto.Resolution{Dismiss: true, Reason: "internal_turn_unavailable"}, false)
		return true
	}
	// Keep the explicit bot write-approval route; supervising read-only approvals
	// use the same accountable internal route as every other internal source.
	if src == cardAgentPermission && !supervisorConversation && !unattended && ix.Kind == proto.IxPermission && s.nonMainAssistantPermission(ctx, ix) && s.larkModule().AskWanted(ctx, ix) {
		return false
	}
	// Keep interactive side-chat approvals immediately answerable by the owner (#17771).
	// Unattended Assistant runs instead use the same reviewer authority as activeInternalCard.
	if src == cardAgentPermission && ix.Kind == proto.IxPermission && !supervisorConversation && !unattended {
		if c, err := s.assistantConversation(ctx, ix.SessionID); err == nil && c.Assistant {
			return false
		}
	}
	// The owner started the supervising conversation's turn: its approval is theirs at once (#18719).
	if supervisorConversation && s.ownerStartedSupervisorPermission(ctx, ix) {
		return false
	}
	to, home, reviewerErr := s.internalReviewer(ctx, ix)
	if to != "" && to == ix.SessionID {
		return false // never a reviewer of its own card: the owner's (#18719)
	}
	if to == "" || home == "" {
		if src == cardAgentQuestion && ix.ToolName != "ask_user" {
			// Legacy node questions keep their manual-session fallback only when
			// Assistant has not been configured at all.
			if cfg.Main == "" {
				// The owner gets this card by design, so no work event: the log names why no reviewer took it.
				s.logf("card %s: no internal reviewer (%s), legacy owner fallback: %v", ix.ID, reviewerUnavailableReason(reviewerErr), reviewerErr)
				return false
			}
			// Otherwise an Agent's question (or a manager triage card about one) is
			// never pushed for want of a reviewer: it stays answerable in the apps.
			s.showUnreviewedQuestion(ix, src, reviewerErr)
			return true
		}
		reason := reviewerUnavailableReason(reviewerErr)
		if reason == "reviewer_transient" {
			s.logf("card %s: %v", ix.ID, reviewerErr)
		}
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_unavailable", reviewerUnavailableEvent(ix.ID, src, reason, reviewerErr))
		_ = s.resolveRemembered(ix.ID, proto.Resolution{Dismiss: true, Reason: "internal_reviewer_unavailable"}, false)
		return true
	}
	if err := s.checkCardReviewerReference(ctx, s.referenceKey(home, to), ix); err != nil {
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_unavailable", reviewerUnavailableEvent(ix.ID, src, "card_source_unavailable", err))
		_ = s.resolveRememberedOccurrence(ix, proto.Resolution{Dismiss: true, Reason: "internal_reviewer_unavailable"})
		return true
	}
	standalone := s.standaloneCardSession(ctx, ix.MachineID, ix.SessionID)
	todo := ""
	if !supervisorConversation {
		if t, found := s.taskOf(ctx, s.canonical(ix.MachineID), ix.SessionID); found && t.Supervision != nil {
			if state := t.Supervision.state(t); state != reviewAccepted && state != reviewCancelled {
				todo = t.ID
			}
		}
	}
	s.fleet.mu.Lock()
	p := s.fleet.interactions[ix.ID]
	if p == nil || p.claimed || p.told || !p.ix.CreatedAt.Equal(ix.CreatedAt) {
		s.fleet.mu.Unlock()
		return true // a stale internal announcement must never fall through to an owner push
	}
	if p.route != nil {
		s.fleet.mu.Unlock()
		return true
	}
	now := time.Now()
	until := ix.ExpiresAt
	// A supervising conversation's own permission has no to-do its reviewer could escalate it to: like a standalone
	// Agent's, it becomes answerable in the app once its reviewer has let the hold pass, never parked until it
	// expires (#18719).
	ownPermission := supervisorConversation && src == cardAgentPermission && ix.Kind == proto.IxPermission
	if ownPermission || src == cardConfirmOutbound ||
		standalone && src == cardAgentPermission && !supervisorConversation && !unattended {
		remaining := ix.ExpiresAt.Sub(now)
		if remaining <= 2*superviseTick {
			p.ix.Delegating = false
			shown := p.ix
			s.fleet.mu.Unlock()
			s.show(shown)
			return true
		}
		until = now.Add(min(askHoldFor, remaining/2))
	}
	p.route = &askRoute{
		todo:            todo,
		machine:         home,
		ladder:          []string{to},
		routedAt:        now,
		since:           now,
		held:            now,
		standaloneUntil: until,
	}
	p.ix.Delegating = true
	shown := p.ix
	s.fleet.mu.Unlock()
	s.show(shown)
	if v, suppressed := s.cardBurstTracker().ShouldSuppressNotification(ix.ID); suppressed {
		s.noteCardBurstCoalesced(ix, v, "nonowner_route")
		return true
	}

	data := prompts.RoutedCard{Language: string(s.lang(ctx))}
	if src == cardConfirmOutbound {
		data.Target = s.outboundCardTarget(ctx, ix, cfg.Main)
	}
	msg := routedCardRelay(ix, src, now, data)
	if _, err := s.queueRelayDurable(to, msg); err == nil {
		s.drainAfter(home, to, 0)
		s.publish(ctx)
	} else {
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_delivery_failed", map[string]any{"id": ix.ID, "to": to, "reason": "queue_not_durable"})
		_ = s.resolveRemembered(ix.ID, proto.Resolution{Dismiss: true, Reason: "internal_queue_unavailable"}, false)
	}
	s.workEvent(ix.MachineID, ix.SessionID, "ask_routed_nonowner", map[string]any{
		"to":     to,
		"source": src,
		"kind":   ix.Kind,
		"id":     ix.ID,
	})
	return true
}

// reviewerRetryMax bounds how many supervise ticks retry a reviewer lookup that failed transiently.
const reviewerRetryMax = 5

// showUnreviewedQuestion keeps an Agent's question whose reviewer could not be resolved on the apps without a push
// (fail closed: an owner push would be none of the six). A transient lookup failure is retried on the next supervise
// ticks (retryUnreviewedQuestions), up to reviewerRetryMax; "no reviewer configured" is not retried.
func (s *Service) showUnreviewedQuestion(ix proto.Interaction, src string, cause error) {
	reason := reviewerUnavailableReason(cause)
	transient := reason == "reviewer_transient"
	if transient {
		s.logf("card %s: %v", ix.ID, cause)
	}
	s.fleet.mu.Lock()
	p := s.fleet.interactions[ix.ID]
	if p == nil || p.claimed || p.told || p.route != nil || !p.ix.CreatedAt.Equal(ix.CreatedAt) {
		s.fleet.mu.Unlock()
		return
	}
	retry := false
	if transient {
		p.reviewerRetries++
		retry = p.reviewerRetries <= reviewerRetryMax
	}
	p.reviewerRetry = retry
	first := !p.reviewerShown
	p.reviewerShown = true
	p.ix.Delegating = false
	shown := p.ix
	s.fleet.mu.Unlock()
	if first {
		s.show(shown)
	}
	event := reviewerUnavailableEvent(ix.ID, src, reason, cause)
	event["retry"] = retry
	s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_unavailable", event)
}

// reviewerErrorMax bounds the error text an ask_internal_unavailable event carries.
const reviewerErrorMax = 300

// reviewerUnavailableReason names why internalReviewer found no reviewer: reviewer_unconfigured when nothing is set
// up to review (errNoInternalReviewer, or no error at all), reviewer_transient for any lookup failure worth retrying.
func reviewerUnavailableReason(cause error) string {
	if cause == nil || errors.Is(cause, errNoInternalReviewer) {
		return "reviewer_unconfigured"
	}
	return "reviewer_transient"
}

// reviewerUnavailableEvent is the ask_internal_unavailable payload for a card left without a reviewer: always the
// reason, and the cause's text (truncated) when there is one, so a leaked or held card can be traced to its error.
func reviewerUnavailableEvent(id, src, reason string, cause error) map[string]any {
	event := map[string]any{"id": id, "source": src, "reason": reason}
	if cause != nil {
		msg := cause.Error()
		if len(msg) > reviewerErrorMax {
			msg = strings.ToValidUTF8(msg[:reviewerErrorMax], "") + "…"
		}
		event["error"] = msg
	}
	return event
}

// retryUnreviewedQuestions hands questions whose reviewer lookup failed transiently back to handNonOwnerCard, once
// per supervise tick each, off the tick's way.
func (s *Service) retryUnreviewedQuestions(now time.Time) {
	var retry []proto.Interaction
	s.fleet.mu.Lock()
	for _, p := range s.fleet.interactions {
		if !p.reviewerRetry {
			continue
		}
		p.reviewerRetry = false
		if p.claimed || p.told || p.route != nil || !p.ix.NoExpiry && !p.ix.ExpiresAt.IsZero() && !now.Before(p.ix.ExpiresAt) {
			continue
		}
		retry = append(retry, p.ix)
	}
	s.fleet.mu.Unlock()
	for _, ix := range retry {
		go s.handNonOwnerCard(ix)
	}
}

// outboundCardTarget reads the bound address and open to-do metadata for an internal review.
func (s *Service) outboundCardTarget(ctx context.Context, ix proto.Interaction, main string) prompts.OutboundCardTarget {
	var address struct {
		Machine   string `json:"machine"`
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(ix.ToolInput, &address); err != nil || address.Machine == "" || address.SessionID == "" {
		return prompts.OutboundCardTarget{}
	}
	target := prompts.OutboundCardTarget{Machine: address.Machine, SessionID: address.SessionID}
	todo, open := s.openTodoOfAgent(s.canonical(address.Machine), address.SessionID)
	if !open {
		return target
	}
	if space, known := s.selfSpace(ctx, todo.Origin); !known || s.trackPolicy(ctx, space).ConfirmOutbound {
		return target
	}
	supervisor := supervisorOf(todo)
	target.TodoID = todo.ID
	target.CallerOwnsOrSupervises = ix.SessionID != "" && (todo.Origin == ix.SessionID || supervisor == ix.SessionID)
	target.MainOwnsOrSupervises = main != "" && (todo.Origin == main || supervisor == main)
	return target
}

func routedCardRelay(ix proto.Interaction, src string, now time.Time, data prompts.RoutedCard) relayMsg {
	msg := relayMsg{
		From:       src,
		FromTitle:  cmp.Or(ix.SessionTitle, ix.ToolName, src),
		Tool:       src,
		At:         now.UTC(),
		Internal:   true,
		Card:       ix.ID,
		CardRouted: data.Supervisory,
	}
	data.Source, data.Kind, data.Tool = src, ix.Kind, ix.ToolName
	data.InteractionID, data.Machine, data.SessionID = ix.ID, ix.MachineID, ix.SessionID
	data.ConfirmOutbound = src == cardConfirmOutbound
	if !data.ConfirmOutbound {
		data.Ask = clip(oneLine(noticeAsk(ix)), 300)
	}
	data.Answer = !data.Supervisory && msg.standalonePermission()
	data.Approval = ix.Kind == proto.IxPermission || ix.Kind == proto.IxPlan
	msg.Text = prompts.RenderRoutedCard(data)
	return msg
}

var errStandalonePermissionStale = errors.New("the conversation no longer holds this card")

func (s *Service) settleRevokedQuestion(ctx context.Context, ix proto.Interaction, heldAt time.Time) {
	res := proto.Resolution{Dismiss: true, Reason: "internal_reviewer_unavailable"}
	expected := &interactionExpectation{occurrence: &ix, routeHeldAt: &heldAt}
	if err := s.resolveAnswerAt(ctx, ix.ID, res, false, nil, nil, expected); err != nil && !errors.Is(err, errNotPending) {
		s.logf("settle revoked internal question %s: %v", ix.ID, err)
	}
}

// Recheck pending questions even if their wake was delivered or the reviewer is offline.
func (s *Service) recheckRoutedQuestions(ctx context.Context, now time.Time) {
	type question struct {
		ix     proto.Interaction
		heldAt time.Time
	}
	byReviewer := map[sessiontree.NodeKey][]question{}
	s.fleet.mu.Lock()
	for _, p := range s.fleet.interactions {
		r := p.route
		if r.at() == "" || !questionNeedsMessage(p.ix) || p.claimed || p.told || !now.Before(p.ix.ExpiresAt) {
			continue
		}
		reviewer := sessiontree.NodeKey{MachineID: r.machine, SessionID: r.at()}
		byReviewer[reviewer] = append(byReviewer[reviewer], question{p.ix, r.held})
	}
	s.fleet.mu.Unlock()
	if len(byReviewer) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for reviewer, questions := range byReviewer {
		rules, err := s.sessionReferenceRules(ctx, reviewer.MachineID, reviewer.SessionID)
		if err != nil {
			continue // a failed lookup does not establish revocation
		}
		for _, q := range questions {
			if s.cardReviewerReference(rules, q.ix) != sessiontree.ReferenceAllowed {
				s.settleRevokedQuestion(ctx, q.ix, q.heldAt)
			}
		}
	}
}

func (msg relayMsg) standalonePermission() bool {
	return msg.Card != "" && (msg.Tool == cardAgentPermission || msg.Tool == cardAgentQuestion || msg.Tool == cardExtensionApproval || msg.Tool == cardToolPermission || msg.Tool == cardAskUser || msg.Tool == cardConfirmOutbound)
}

// pendingStandalonePermission binds a relay to the same card and route that queued it.
func (s *Service) pendingStandalonePermission(to string, msg relayMsg, now time.Time) (proto.Interaction, bool) {
	ix, _, ok := s.pendingCardRelay(to, msg, now)
	return ix, ok
}

func (s *Service) pendingCardRelay(to string, msg relayMsg, now time.Time) (proto.Interaction, askRoute, bool) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[msg.Card]
	if !s.pendingCardWakeAt(msg, p, to, now) {
		return proto.Interaction{}, askRoute{}, false
	}
	return p.ix, *p.route, true
}

// pendingCardWakeAt checks the original occurrence and the current reviewer
// while holding fleet.mu. Moving a card to another rung invalidates old wakes.
func (s *Service) pendingCardWakeAt(msg relayMsg, p *pending, to string, now time.Time) bool {
	if p == nil || p.claimed || p.told || p.route == nil || !s.sameSupervisor(p.route.at(), to) || !now.Before(p.ix.ExpiresAt) {
		return false
	}
	if msg.CardRouted {
		return p.route.held.Equal(msg.At)
	}
	return p.route.routedAt.Equal(msg.At) && now.Before(p.route.standaloneUntil)
}
