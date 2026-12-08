package assistant

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/availability"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The availability metrics read the assistant's books through these projections.
// relayKind is what a queued message counts as: its message source, else a notice.
func relayKind(msg relayMsg) string {
	if src := msg.source(); src != nil {
		return src.Kind
	}
	return roundNotice
}

// queuedAs is msg taking queued message old's place: it has waited since old was queued.
func (msg relayMsg) queuedAs(old relayMsg) relayMsg {
	msg.QueuedAt, msg.Depth = old.QueuedAt, old.Depth
	return msg
}

// availOpenTasks is how many tasks are open now; -1 when the to-dos are not loaded.
func (s *Service) availOpenTasks() int {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	if !s.todos.loaded {
		return -1
	}
	n := 0
	for _, t := range s.todos.todos {
		if t != nil && t.DoneAt == nil && !t.Cancelled() {
			n++
		}
	}
	return n
}

// availQueueDelivered: queued message msg went into machine's conversation to.
func (s *Service) availQueueDelivered(machine, to string, msg relayMsg, now time.Time) {
	if msg.QueuedAt.IsZero() {
		return // queued by a manager from before the metric
	}
	s.workEvent(machine, to, availability.QueueWaitEvent, map[string]any{"kind": relayKind(msg), "wait": now.Sub(msg.QueuedAt).Seconds(),
		"depth": msg.Depth, "main": s.isMain(context.Background(), to)})
}

// availabilityAsks are the task cards (a supervised task's decision or conclusion, a deployed task's "Please verify")
// asked since since and answered, as the acceptance book still has them: by the owner, the task's supervisor, or by
// default at a reversible decision's deadline. A card whose task was closed or asked again is no longer in the book.
func (s *Service) availabilityAsks(ctx context.Context, since time.Time) []availability.TaskAsk {
	b := &s.accept
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.loadAcceptLocked(ctx) {
		return nil
	}
	var out []availability.TaskAsk
	for _, a := range b.asks {
		if a == nil || a.AskedAt.Before(since) || a.AcceptedAt.IsZero() {
			continue
		}
		t := availability.TaskAsk{Kind: "verify", Who: availability.AskByOwner, After: max(a.AcceptedAt.Sub(a.AskedAt).Seconds(), 0)}
		switch {
		case decideAsk(a):
			t.Kind = "decision"
		case a.Conclusion:
			t.Kind = "conclusion"
		}
		switch {
		case a.ByDefault:
			t.Who = availability.AskWhoDefault
		case a.BySupervisor, a.ByAssistant:
			t.Who = availability.AskWhoSupervisor
		case a.Superseded:
			// Its supervisor moved on or took it back (supersedeDecision): ended without the owner's answer, never theirs.
			t.Who = availability.AskWhoDismissed
		}
		out = append(out, t)
	}
	return out
}

// availabilityQueued are the conversations with system messages waiting now.
func (s *Service) availabilityQueued(ctx context.Context, now time.Time) []availability.QueuedNow {
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return nil
	}
	var out []availability.QueuedNow
	for id, q := range b.st.Queue {
		if len(q) == 0 {
			continue
		}
		oldest := now
		for _, msg := range q {
			at := msg.QueuedAt
			if at.IsZero() {
				at = msg.At
			}
			if !at.IsZero() && at.Before(oldest) {
				oldest = at
			}
		}
		out = append(out, availability.QueuedNow{Conversation: id, Depth: len(q), OldestSeconds: now.Sub(oldest).Seconds()})
	}
	b.mu.Unlock()
	for i := range out {
		out[i].Main = s.isMain(ctx, out[i].Conversation)
	}
	slices.SortFunc(out, func(a, b availability.QueuedNow) int {
		return cmp.Or(cmp.Compare(b.OldestSeconds, a.OldestSeconds), cmp.Compare(a.Conversation, b.Conversation))
	})
	return out
}

// supervisorRuns is the model and effort conversation id (of role) runs on: what its node lists for it, else, for the
// main conversation and the background supervisor, what their purpose is set to. Either may be "" (the launcher's
// own default, which nothing here can name).
func (s *Service) supervisorRuns(ctx context.Context, id, role string) (model, effort string) {
	if c, ok := s.nodeSession(s.settings(ctx).MachineID, id); ok {
		model, effort = c.Model, c.Effort
	}
	if model != "" && effort != "" {
		return model, effort
	}
	purpose := ""
	switch role {
	case availability.SupervisorMain:
		purpose = "assistant"
	case availability.SupervisorBackground:
		purpose = purposeSupervise
	}
	if purpose != "" {
		if b, err := s.resolveModel(ctx, purpose); err == nil {
			model, effort = cmp.Or(model, b.Model), cmp.Or(effort, b.Effort)
		}
	}
	return model, effort
}

// reworkedSinceAccepted is how many times the task was sent back since it was last accepted (by anyone: a
// conversation, a task leader, the independent reviewer), the review just written counted when it is a rework and
// passed over when it is the acceptance being recorded. Out of the ledger's reviews, of which it keeps the last 20.
func (v Supervision) reworkedSinceAccepted() int {
	n := 0
	for i := len(v.Reviews) - 1; i >= 0; i-- {
		switch r := v.Reviews[i]; {
		case r.Verdict == reviewRework:
			n++
		case r.Verdict == reviewAccepted && i < len(v.Reviews)-1:
			return n
		}
	}
	return n
}

// taskReviewed records conversation self's review of task todo: verdict as written, v the task's ledger after it.
func (s *Service) taskReviewed(ctx context.Context, self, todo, verdict string, v Supervision) {
	role := s.availability().SupervisorRole(ctx, self)
	model, effort := s.supervisorRuns(ctx, self, role)
	s.reviewRecorded(todo, verdict, v, self, role, model, effort)
}

// leaderTaskReviewed records task leader agent lead's review of its worker task todo, by what the agent's node lists
// it running on.
func (s *Service) leaderTaskReviewed(lead TodoAgent, todo, verdict string, v Supervision) {
	var model, effort string
	if c, ok := s.nodeSession(lead.MachineID, lead.SessionID); ok {
		model, effort = c.Model, c.Effort
	}
	s.reviewRecorded(todo, verdict, v, lead.SessionID, availability.SupervisorTaskLeader, model, effort)
}

func (s *Service) reviewRecorded(todo, verdict string, v Supervision, reviewer, role, model, effort string) {
	detail := map[string]any{"todo": todo, "verdict": verdict, "round": v.Round, "rework_rounds": v.reworkedSinceAccepted(),
		"conversation": reviewer, "role": role}
	if model != "" {
		detail["model"] = model
	}
	if effort != "" {
		detail["effort"] = effort
	}
	s.workEvent("", "", availability.TaskReviewedEvent, detail)
}

func (s *Service) availabilityAssistantConversation(machine, session string) bool {
	m, ok := s.fleetMachine(machine)
	if !ok {
		return false
	}
	c, ok := s.nodeSession(machine, session)
	return ok && m.isAssistant(c)
}

func (s *Service) availabilityWorkEvents(ctx context.Context, since time.Time) ([]db.WorkEvent, bool, error) {
	st := s.workDB()
	if st == nil {
		return nil, false, nil
	}
	events, err := st.WorkEvents(ctx, since)
	return events, true, err
}

func (s *Service) availSeen(machine string, sess *proto.Session, was turnPrev, now time.Time) {
	s.availability().AvailSeenObservation(machine, sess, was.Status, was.LastText, now)
}

// availabilityHost is the availability component's Host: the Service it forwards to, held in a field so that the compiler
// writes the adapter no wrapper for each of the Service's methods.
type availabilityHost struct {
	platform.Base
	s *Service
}

var _ availability.Host = availabilityHost{}

func (h availabilityHost) AssistantConversation(machine string, session string) bool {
	return h.s.availabilityAssistantConversation(machine, session)
}

func (h availabilityHost) Handle(pattern string, fn http.HandlerFunc) { h.s.handle(pattern, fn) }

func (h availabilityHost) IsBackground(ctx context.Context, id string) bool {
	return h.s.isBackground(ctx, id)
}

func (h availabilityHost) IsLeader(ctx context.Context, id string) bool { return h.s.isLeader(ctx, id) }

func (h availabilityHost) IsMain(ctx context.Context, id string) bool { return h.s.isMain(ctx, id) }

func (h availabilityHost) NodeSession(machine string, id string) (proto.Session, bool) {
	return h.s.nodeSession(machine, id)
}

func (h availabilityHost) OpenTasks() int { return h.s.availOpenTasks() }

func (h availabilityHost) QueuedConversations(ctx context.Context, now time.Time) []availability.QueuedNow {
	return h.s.availabilityQueued(ctx, now)
}

func (h availabilityHost) TaskAsks(ctx context.Context, since time.Time) []availability.TaskAsk {
	return h.s.availabilityAsks(ctx, since)
}

func (h availabilityHost) WorkEvent(machine string, session string, kind string, detail map[string]any) {
	h.s.workEvent(machine, session, kind, detail)
}

func (h availabilityHost) WorkEvents(ctx context.Context, since time.Time) ([]db.WorkEvent, bool, error) {
	return h.s.availabilityWorkEvents(ctx, since)
}

// availability is also initialized lazily for tests constructing a Service literal.
func (s *Service) availability() *availability.Component {
	if c := s.availabilityComponent.Load(); c != nil {
		return c
	}
	s.availabilityComponent.CompareAndSwap(nil, availability.New(availabilityHost{s, s}))
	return s.availabilityComponent.Load()
}
