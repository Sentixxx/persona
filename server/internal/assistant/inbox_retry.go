package assistant

import (
	"context"
	"crypto/rand"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) inboxRetryRoutes() {
	s.handle("POST /api/v1/inbox/{id}/retry", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) && r.Header.Get(RoleHeader) != roleExtension {
			apierr.Write(w, http.StatusForbidden, errAnswerOnly)
			return
		}
		if !s.inboxUp(w, r) {
			return
		}
		it, status, code, err := s.retryInboxHandling(r.Context(), r.PathValue("id"))
		if status == http.StatusConflict {
			body := apierr.LocalizedBody(status, code, err, i18n.OfWriter(w))
			body["item"] = it
			apierr.WriteBody(w, status, body)
		} else if err != nil {
			apierr.Write(w, status, err)
		} else {
			apierr.WriteJSON(w, it)
		}
	})
}

// retryInboxHandling takes an open failed item once and saves its recovery before scheduling any work.
func (s *Service) retryInboxHandling(ctx context.Context, id string) (InboxItem, int, string, error) {
	inboxCfg := s.inboxConfig(ctx)
	cfg := inboxCfg.Agent
	policy := compileReplyPolicy(inboxCfg.ReplyPolicy)
	b := &s.inbox
	b.mu.Lock()
	it := b.items[id]
	if it == nil {
		b.mu.Unlock()
		return InboxItem{}, http.StatusNotFound, "", errNoInboxItem
	}
	failed := it.Handling != nil && it.Handling.State == HandlingFailed ||
		it.Handling == nil && it.Agent != nil && it.Agent.State == AgentFailed
	if !it.open() || !failed || currentSuggestion(it) != nil || (it.Agent != nil && it.Agent.savingRetry) {
		out := it.listed()
		b.mu.Unlock()
		return out, http.StatusConflict, "inbox_retry_stale", i18n.ErrEnglish("inbox-errors.retry_stale")
	}
	if !cfg.Enabled || b.policyTwin(it) == TwinNever {
		key := "assistant-inbox_agent.disabled"
		if cfg.Enabled {
			key = "assistant-inbox_agent.never"
		}
		out := it.listed()
		b.mu.Unlock()
		return out, http.StatusConflict, "inbox_retry_disabled", i18n.ErrEnglish(key)
	}
	if policy.enabled && !replyPolicyAllowsQueueLocked(it, policy) {
		out := it.listed()
		b.mu.Unlock()
		return out, http.StatusConflict, assistantwire.CodeInboxReplyPolicyBlocked, errReplyPolicyBlocked
	}

	w := beginWrite(it)
	now := time.Now().UTC()
	a := &InboxAgent{Task: it.Summary, Reason: it.Reason}
	if it.Agent != nil {
		*a = *it.Agent
		a.Pending = slices.Clone(a.Pending)
		// The explicit retry schedules delivery of every retained note, including held source notices.
		for i := range a.Pending {
			a.Pending[i].Deferred = false
		}
	}
	reason := a.Error
	if h := it.Handling; h != nil {
		reason = h.Error
		if a.SessionID == "" {
			a.MachineID, a.SessionID = h.MachineID, h.SessionID
		}
	}
	// The superseded turn cannot write suggestions or finish an in-flight delivery against the new attempt.
	a.ProcessingTurn = rand.Text()
	clearTurnRetry(a)
	a.Back, a.Wake, a.DeferredAt, a.WakeSlot = "", false, nil, false
	a.Attempts, a.RetryAfter, a.StartedAt, a.DraftedAt = 0, nil, &now, nil
	a.savingRetry = true
	it.Agent = a
	// Of advances when escalation queues source messages. The pending notes above already carry those messages.
	if a.SessionID != "" && a.Of != it.Last && it.Context != "" {
		b.tell(it, inboxNote{Name: prompts.NoteNewMessages, Context: it.Context}, false, now)
	}
	a.Of = it.Last
	resetInboxFollowChecks(it)
	b.chainAdd(it, InboxChainEntry{Kind: ChainInstructed, At: now, Via: ViaUser,
		Text: i18n.T(b.userLang(), "assistant-inbox_chain.retry_requested"), Detail: reason})
	b.tell(it, inboxNote{Name: prompts.NoteInstructed, Retry: true,
		Text: i18n.T(b.userLang(), "assistant-inbox_agent.retry_instruction", i18n.Args{"reason": reason})}, false, now)
	if inboxLatestAgentLink(it) != nil {
		// Sweep checks the linked Agent first. Its stop report will release the held retry note.
		a.State = AgentRunning
		b.setHandling(it, HandlingAgent, "", now)
	} else {
		b.wakeInboxRetry(it, now)
	}
	b.settle(w)
	b.mu.Unlock()

	failedWrites := s.saveWrites(ctx, []*inboxWrite{w}, "its handling retry")
	b.mu.Lock()
	a.savingRetry = false
	out := it.listed()
	b.mu.Unlock()
	if failedWrites[id] {
		return InboxItem{}, http.StatusServiceUnavailable, "", errInboxNotPersisted
	}
	s.handInbox(ctx)
	return out, http.StatusOK, "", nil
}

// wakeInboxRetry resumes processing after the linked Agent stopped or was found missing. The caller holds inbox.mu.
func (b *inboxBook) wakeInboxRetry(it *InboxItem, now time.Time) {
	b.wakeInboxConversation(it, now)
	it.Agent.Back = ""
	b.setHandling(it, HandlingLooking, "", now)
}

const (
	inboxNoDraft         = "assistant-inbox_agent.no_draft"
	inboxTurnFailed      = "assistant-inbox_agent.turn_failed"
	inboxTurnInterrupted = "assistant-inbox_agent.turn_interrupted"
)

func clearTurnRetry(agent *InboxAgent) {
	if agent == nil {
		return
	}
	agent.TurnRetries, agent.TurnRetryAfter = 0, time.Time{}
	agent.Pending = slices.DeleteFunc(agent.Pending, func(note inboxNote) bool { return note.Name == prompts.NoteContinue })
}

func (book *inboxBook) retryInterruptedTurn(item *InboxItem, now time.Time) bool {
	agent := item.Agent
	if agent.TurnRetries >= 3 || agent.SessionID == "" {
		return false
	}
	agent.TurnRetries = max(0, agent.TurnRetries) + 1
	book.tell(item, inboxNote{Name: prompts.NoteContinue}, true, now)
	agent.TurnRetryAfter = time.Time{}
	if agent.TurnRetries > 1 {
		agent.TurnRetryAfter = now.Add(5 * time.Second * time.Duration(agent.TurnRetries-1))
	}
	return true
}

func (book *inboxBook) stopDeliveryWake() {
	if book.deliveryWake != nil {
		book.deliveryWake.Stop()
		book.deliveryWake = nil
	}
}

func (service *Service) syncInboxDeliveryWake(passStarted time.Time) {
	book := &service.inbox
	book.mu.Lock()
	defer book.mu.Unlock()
	book.stopDeliveryWake()
	ctx := service.runCtx()
	if ctx.Err() != nil {
		return
	}
	var next time.Time
	for _, item := range book.items {
		agent := item.Agent
		if !item.open() || item.VisibilityExcluded || agent == nil || !agent.Wake || agent.SessionID == "" ||
			!agent.TurnRetryAfter.After(passStarted) || !agent.hasReadyPending() {
			continue
		}
		if next.IsZero() || agent.TurnRetryAfter.Before(next) {
			next = agent.TurnRetryAfter
		}
	}
	if next.IsZero() {
		return
	}
	var alarm *time.Timer
	alarm = time.AfterFunc(time.Until(next), func() {
		book.mu.Lock()
		defer book.mu.Unlock()
		if book.deliveryWake == alarm && ctx.Err() == nil {
			book.deliveryWake = nil
			service.handInbox(ctx)
		}
	})
	book.deliveryWake = alarm
}

var inboxQuotaLine = lazyre.New(`^(?:⚠\x{FE0F}?[ \t]*)?(?:RESOURCE_EXHAUSTED(?: \(code 429\))?:[ \t]*)?(?:Individual|Third-party) quota reached\b`)

func inboxLookingReason(sess proto.Session) string {
	text := strings.TrimSpace(sess.TurnError)
	kind := strings.TrimSpace(sess.TurnErrorKind)
	code := strings.TrimSpace(sess.TurnErrorCode)
	if text == "" {
		if last := strings.TrimSpace(sess.LastText); assistantwire.CutOff(last) || inboxQuotaLine.MatchString(last) {
			text = last
		}
	}
	if text == "" && kind == "" && code == "" {
		return inboxNoDraft
	}
	if proto.UnrecoverableTurnErrorCode(text) != "" || kind == proto.TurnErrorUnrecoverable ||
		kind == proto.TurnErrorUser || kind == proto.TurnErrorUsageLimit || assistantwire.UsageLimitText(text) || inboxQuotaLine.MatchString(text) ||
		sess.TurnErrorResumes || (sess.TurnErrorResetsAt != nil && !sess.TurnErrorResetsAt.IsZero()) ||
		code == proto.TurnErrorUpstreamInvalidArgument || isPermanentTurnErrorCode(code, text) ||
		safetyRefusalText(text) ||
		assistantwire.ImageLimitErrorText(text) || assistantwire.ContextTooLongErrorText(text) || assistantwire.ToolSearchRefused(text) {
		return inboxTurnFailed
	}
	if code == proto.TurnErrorRuntimeStepDesync {
		if kind == proto.TurnErrorTransient && desyncError.MatchString(text) {
			return inboxTurnInterrupted
		}
		return inboxTurnFailed
	}
	if kind == "" || kind == proto.TurnErrorStopped {
		if isRecoverableWorkerInterrupt(text) {
			return inboxTurnInterrupted
		}
		if kind == proto.TurnErrorStopped {
			return inboxTurnFailed
		}
	}
	if kind == proto.TurnErrorNoOutput {
		return inboxTurnInterrupted
	}
	if modelretry.Permanent(text) || modelretry.LocalNetworkFailure(text) {
		return inboxTurnFailed
	}
	if kind == proto.TurnErrorTransient || isTransientTurnErrorCode(code) || modelretry.Temporary(text) {
		return inboxTurnInterrupted
	}
	return inboxTurnFailed
}

func isPermanentTurnErrorCode(code, text string) bool {
	switch code {
	case proto.TurnErrorNotLoggedIn,
		proto.TurnErrorAuthFailed,
		proto.TurnErrorModelFallbackUnavailable,
		proto.TurnErrorImagesTooLarge,
		proto.TurnErrorContextTooLong,
		proto.TurnErrorToolSearchUnsupported,
		proto.TurnErrorCompactionSealed:
		return true
	case proto.TurnErrorModelRoute:
		return !modelretry.GatewayOrUpstreamFailure(text)
	default:
		return false
	}
}

func isTransientTurnErrorCode(code string) bool {
	switch code {
	case proto.TurnErrorRateLimited, "capacity_unavailable", proto.TurnErrorUpstreamUnavailable:
		return true
	default:
		return false
	}
}

func isRecoverableWorkerInterrupt(text string) bool {
	if strings.EqualFold(text, "the Antigravity CLI signed in again") {
		return true
	}
	switch text {
	case "agy acp exited (0)", "agy acp exited (SIGTERM)", "agy acp exited (SIGKILL)":
		return true
	default:
		return false
	}
}
