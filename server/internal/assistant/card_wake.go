package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const cardWakeKeep = 24 * time.Hour

// cardWake keeps the input the hub sent, keyed by its transcript delivery ID.
// The queue owns transport retries. This record owns the single follow-up after
// a delivered turn ends, including across a manager restart.
type cardWake struct {
	To       string   `json:"to"`
	Delivery string   `json:"delivery,omitempty"`
	Msg      relayMsg `json:"msg"`
	Done     bool     `json:"done,omitempty"`
}

// routedWake carries the manager's route proof to both ordinary and deferred sends.
type routedWake struct {
	To     string    `json:"to"`
	Card   string    `json:"card"`
	At     time.Time `json:"at"`
	Routed bool      `json:"routed,omitempty"`
}

type routedWakeKey struct{}

func (s *Service) checkRoutedWake(ctx context.Context, method string) error {
	w, ok := ctx.Value(routedWakeKey{}).(routedWake)
	if method != DeviceAssistantSend || !ok {
		return nil
	}
	msg := relayMsg{Card: w.Card, At: w.At, CardRouted: w.Routed}
	if _, pending := s.pendingStandalonePermission(w.To, msg, time.Now()); !pending {
		return errStandalonePermissionStale
	}
	return nil
}

func (m relayMsg) watchesCardWake() bool {
	return m.Tool == askAnswerTool && m.Owner || m.standalonePermission()
}

// cardWakesForRelay also takes the exact cards included in a supervision
// digest. A retry for one card must never replay the whole digest.
func (s *Service) cardWakesForRelay(to, delivery string, msg relayMsg) map[string]cardWake {
	if msg.watchesCardWake() {
		return map[string]cardWake{delivery: {To: to, Msg: msg}}
	}
	if msg.Tool != superviseTool {
		return nil
	}
	signals, _ := decodeDigestSignals(msg.Signals)
	var wakes map[string]cardWake
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for _, signal := range signals {
		if signal.Kind != sigAsk {
			continue
		}
		for _, card := range signal.Cards {
			p := s.fleet.interactions[card.ID]
			if p == nil || p.claimed || p.route == nil || !s.sameSupervisor(p.route.at(), to) || p.route.todo != signal.Todo ||
				(p.ix.Kind != proto.IxQuestion && p.ix.Kind != proto.IxPermission) {
				continue
			}
			if wakes == nil {
				wakes = make(map[string]cardWake)
			}
			src := cardAgentQuestion
			if p.ix.Kind == proto.IxPermission {
				src = cardAgentPermission
			}
			cardMsg := routedCardRelay(p.ix, src, p.route.held, prompts.RoutedCard{Supervisory: true})
			wakes[delivery+"-"+card.ID] = cardWake{Delivery: delivery, To: to, Msg: cardMsg}
		}
	}
	return wakes
}

func (s *Service) keepCardWakes(ctx context.Context, wakes map[string]cardWake) error {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(ctx) {
		return errors.New("the card wake could not be read")
	}
	if b.st.CardWakes == nil {
		b.st.CardWakes = make(map[string]cardWake)
	}
	var added []string
	for id, wake := range wakes {
		if _, exists := b.st.CardWakes[id]; !exists {
			// The route can be released between the send's admission and wake registration.
			if !wake.Msg.Owner {
				if _, pending := s.pendingStandalonePermission(wake.To, wake.Msg, time.Now()); !pending {
					wake = wake.retired()
				}
			}
			b.st.CardWakes[id] = wake
			added = append(added, id)
		}
	}
	if len(added) == 0 {
		return nil
	}
	if err := s.saveRelayLocked(); err != nil {
		for _, id := range added {
			delete(b.st.CardWakes, id)
		}
		return err
	}
	return nil
}

// retired preserves the identity until expiry so transport reconciliation cannot recreate a handled wake.
func (w cardWake) retired() cardWake {
	return cardWake{Done: true, To: w.To, Msg: relayMsg{At: w.Msg.At, Card: w.Msg.Card, CardRouted: w.Msg.CardRouted}}
}

// queuedRoutedWake recovers the route proof of a wake queued by an older manager.
// Its once_id is the key already saved before the original send entered the logical queue.
func (s *Service) queuedRoutedWake(ctx context.Context, to string, params map[string]any) (*routedWake, error) {
	id, _ := params["once_id"].(string)
	if id == "" {
		return nil, nil
	}
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(ctx) {
		return nil, errors.New("the card wake could not be read")
	}
	w := b.st.CardWakes[id]
	if w.To != to || w.Msg.Card == "" || w.Msg.Owner {
		return nil, nil
	}
	return &routedWake{To: to, Card: w.Msg.Card, At: w.Msg.At, Routed: w.Msg.CardRouted}, nil
}

// retireRoutedCardWakes completes only wakes for the route occurrence the reviewer just released.
func (s *Service) retireRoutedCardWakes(ctx context.Context, to, card string, route askRoute) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(ctx) {
		return
	}
	changed := false
	for id, wake := range b.st.CardWakes {
		msg := wake.Msg
		if wake.Done || msg.Owner || !s.sameSupervisor(wake.To, to) || msg.Card != card {
			continue
		}
		at := route.routedAt
		if msg.CardRouted {
			at = route.held
		}
		if msg.At.Equal(at) {
			b.st.CardWakes[id] = wake.retired()
			changed = true
		}
	}
	if changed {
		s.saveRelayBestEffortLocked()
	}
}

// cardWakeTurns reads the exact automated input and its output. Never treat a
// queued input, a user quote or output from the next turn as this wake's work.
func cardWakeTurns(items []proto.Item) map[string][]proto.Item {
	out := make(map[string][]proto.Item)
	start, id := 0, ""
	for i, item := range items {
		input := item.Role == "user" && item.ToolUseID == "" &&
			(item.Kind == proto.KindText || item.Kind == proto.KindImage)
		if !input && !item.Wake {
			continue
		}
		if id != "" && i > start {
			out[id] = items[start:i]
		}
		start, id = i+1, ""
		if input && !item.Queued && item.ClientMsgID == "" {
			id = prompts.RelayMessageID(item.Text)
		}
	}
	if id != "" && (start < len(items) || out[id] == nil) {
		out[id] = items[start:]
	}
	return out
}

// An arbitrary owner choice may be carried out by a native tool or an
// extension. A potentially state-changing call makes replay unsafe even
// when the transcript did not receive its result.
func cardAnswerAttempted(items []proto.Item) bool {
	for _, item := range items {
		if item.Kind != proto.KindToolUse {
			continue
		}
		name := item.ToolName
		if inner, _, ok := compat.FoldInnerCall(name, item.ToolInput); ok && inner == "supervision_finish" {
			continue
		}
		if persona, ok := compat.PersonaMCPTool(name); ok {
			name = persona
		}
		name = strings.ToLower(name)
		switch name {
		case "read", "glob", "grep", "websearch", "webfetch", "conversation_read", "conversations_list",
			"agent_read", "agents_list", "todo_get", "todo_list", "todos_list", "interaction_list",
			"supervision_finish", "todowrite", "update_plan", "toolsearch", "tool_search":
			continue
		default:
			return true
		}
	}
	return false
}

func (s *Service) recoverCardWakes(ctx context.Context, machine string, sess proto.Session) {
	if missingReplyStopped(sess) || sess.Status == proto.StatusWorking || sess.Starting ||
		sess.TurnError != "" && sess.TurnErrorKind != proto.TurnErrorNoOutput || backgroundRunning(sess) || len(sess.Queued) > 0 {
		return
	}
	recipient := sess.SessionID
	to := recipient
	if base, ok := s.backgroundForkBase(ctx, machine, recipient); ok {
		to = base
	}
	b := &s.relays
	// A fast retry can itself settle while the first reconciliation is
	// publishing. Wait for that observer instead of dropping its turn end.
	b.cardWakeActions.acquire(to)
	defer b.cardWakeActions.release(to)
	b.mu.Lock()
	if !s.relayLocked(ctx) || len(b.st.CardWakes) == 0 {
		b.mu.Unlock()
		return
	}
	wakes := make(map[string]cardWake)
	for id, wake := range b.st.CardWakes {
		if !wake.Done && wake.To == to && time.Since(wake.Msg.At) < cardWakeKeep {
			wakes[id] = wake
		}
	}
	b.mu.Unlock()
	if len(wakes) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, relayCheckWait)
	defer cancel()
	var page struct{ Items []proto.Item }
	if err := s.historySource(ctx, machine, DeviceSessionItems, map[string]any{
		"session_id": recipient, "turns": 3, "lazy_images": true,
	}, &page); err != nil || len(page.Items) >= handoffTurnMost {
		return
	}
	turns := cardWakeTurns(page.Items)
	for id, wake := range wakes {
		delivery := wake.Delivery
		if delivery == "" {
			delivery = id
		}
		turn, delivered := turns[delivery]
		if !delivered || len(turn) == 0 && sess.TurnErrorKind != proto.TurnErrorNoOutput {
			continue
		}
		msg := wake.Msg
		if channel.Stopped(turn) != "" || msg.Owner && cardAnswerAttempted(turn) {
			s.finishCardWake(ctx, id, wake, nil)
			continue
		}
		var todo string
		if !msg.Owner {
			s.fleet.mu.Lock()
			p := s.fleet.interactions[msg.Card]
			pending := s.pendingCardWakeAt(msg, p, to, time.Now())
			if pending {
				todo = p.route.todo
			}
			s.fleet.mu.Unlock()
			if !pending {
				s.finishCardWake(ctx, id, wake, nil)
				continue
			}
		}
		if !msg.CardRetried {
			retryID := id + "-retry"
			if msg.CardRouted {
				retryID = relayMsgID(to, msg) + "-retry"
			}
			retry := relayMsg{From: msg.From, FromTitle: msg.FromTitle, Tool: msg.Tool,
				At: msg.At, Owner: msg.Owner, Internal: msg.Internal, Card: msg.Card,
				OnceID: retryID, CardRetried: true, CardRouted: msg.CardRouted, Text: prompts.RenderCardWakeRetry(prompts.CardWakeRetry{
					Language: s.lang(ctx).Name(), Original: msg.Text, OwnerAnswer: msg.Owner, TodoID: todo,
				})}
			if s.finishCardWake(ctx, id, wake, &retry) {
				s.logf("card wake %s in %s: retrying after a turn without action", id, short(to))
				s.drainAfter(machine, to, 0)
				s.publish(ctx)
			}
			continue
		}
		if s.escalateCardWake(ctx, machine, wake) && s.finishCardWake(ctx, id, wake, nil) {
			s.logf("card wake %s in %s: escalated after the retry ended without action", id, short(to))
		}
	}
}

// finishCardWake makes the retry and retirement of the original input one
// durable write, so repeated turn-end events cannot start another retry.
func (s *Service) finishCardWake(ctx context.Context, id string, wake cardWake, retry *relayMsg) bool {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(ctx) || b.st.CardWakes[id] != wake {
		return false
	}
	old := b.st.Queue[wake.To]
	if retry != nil {
		_, started := b.st.CardWakes[retry.OnceID]
		if started || slices.ContainsFunc(old, func(m relayMsg) bool { return m.OnceID == retry.OnceID }) {
			retry = nil // another digest already queued the retry for this rung
		}
	}
	if retry != nil {
		retry.QueuedAt, retry.Depth = time.Now().UTC(), len(old)+1
		b.st.Queue[wake.To] = append(slices.Clone(old), *retry)
	}
	b.st.CardWakes[id] = wake.retired()
	if err := s.saveRelayLocked(); err != nil {
		b.st.CardWakes[id] = wake
		if retry != nil {
			if len(old) == 0 {
				delete(b.st.Queue, wake.To)
			} else {
				b.st.Queue[wake.To] = old
			}
		}
		return false
	}
	return true
}

func (s *Service) escalateCardWake(ctx context.Context, machine string, wake cardWake) bool {
	msg := wake.Msg
	if msg.Owner {
		// The original question is already answered. Surface a distinct review
		// item using the existing question-to-do path, without another authorization.
		lang := s.lang(ctx)
		details := i18n.T(lang, "assistant-ask_todo.followup_details", i18n.Args{
			"link": sessionLink(s.webBase(ctx), machine, wake.To, true),
		})
		ix := proto.Interaction{
			ID: "ix_followup_" + msg.From, MachineID: machine, SessionID: wake.To, CreatedAt: msg.At,
			Kind: proto.IxQuestion,
			Questions: []proto.Question{{
				Question: i18n.T(lang, "assistant-ask_todo.followup_title"),
				Options: []proto.QuestionOption{{
					Label:       i18n.T(lang, "assistant-ask_todo.followup_reviewed"),
					Description: details,
				}},
			}},
		}
		if _, err := s.questionTodo(ctx, ix, details); err != nil {
			s.logf("card answer %s: could not record the unhandled follow-up: %v", msg.From, err)
			return false
		}
		s.askChanged(ctx)
		return true
	}
	// An internal card falls back to the in-app controls. No approval is
	// inferred and no out-of-app notification is sent.
	s.fleet.mu.Lock()
	p := s.fleet.interactions[msg.Card]
	now := time.Now()
	if !s.pendingCardWakeAt(msg, p, wake.To, now) {
		s.fleet.mu.Unlock()
		return true
	}
	r := p.route
	ix := p.ix
	if msg.CardRouted && !r.parked && r.step+1 < len(r.ladder) {
		var eligible []bool
		if questionNeedsMessage(ix) {
			checked := *r
			s.fleet.mu.Unlock()
			eligible = s.questionRungAccess(ctx, ix, checked.machine, checked.ladder)
			s.fleet.mu.Lock()
			p = s.fleet.interactions[msg.Card]
			now = time.Now()
			if !s.pendingCardWakeAt(msg, p, wake.To, now) || !p.ix.CreatedAt.Equal(ix.CreatedAt) {
				s.fleet.mu.Unlock()
				return true
			}
			r = p.route
		}
		if step := r.nextStep(r.step+1, eligible); step < len(r.ladder) {
			r.step = step
			r.since, r.held, r.delivered = now, now, false
			todo, next := r.todo, r.at()
			s.fleet.mu.Unlock()
			s.signalAsk(todo, next, ix, step)
			s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_escalated", map[string]any{"id": ix.ID, "from": wake.To, "to": next})
			return true
		}
	}
	p.route, p.ix.Delegating, p.told = nil, false, true
	if r.todo != "" {
		if s.askUp.escalated == nil {
			s.askUp.escalated = make(map[string]escalatedCard)
		}
		s.askUp.escalated[ix.ID] = escalatedCard{todo: r.todo, at: now}
	}
	ix.Delegating = false
	s.fleet.mu.Unlock()
	s.tellApps(ix)
	s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_escalated", map[string]any{"id": ix.ID, "from": wake.To, "to": "owner"})
	return true
}
