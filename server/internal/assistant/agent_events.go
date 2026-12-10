package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/agentevent"
	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistant/references"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

const projectChildReportIdemPrefix = "tree-report|"

func projectChildReportIdemKey(eventKey, childMachine, childSession string) string {
	return projectChildReportIdemPrefix + string(proto.SessionEntityRef(childMachine, childSession)) + "|" + eventKey
}

func parseProjectChildReportIdemKey(idemKey string) (sessiontree.NodeKey, bool) {
	rest, ok := strings.CutPrefix(idemKey, projectChildReportIdemPrefix)
	if !ok {
		return sessiontree.NodeKey{}, false
	}
	ref, _, ok := strings.Cut(rest, "|")
	if !ok {
		return sessiontree.NodeKey{}, false
	}
	key := projects.ProjectNodeKey(ref)
	if key.MachineID == "" || key.SessionID == "" {
		return sessiontree.NodeKey{}, false
	}
	return key, true
}

func (s *Service) projectChildReportEventAllowed(ctx context.Context, machine, session string, ev db.AgentEvent) (bool, error) {
	if ev.Source != agentevent.SourceChildReport.String() || !sessiontree.IsProjectSessionID(session) {
		return true, nil
	}
	parentRef := s.referenceKey(machine, session)
	childKey, bound := parseProjectChildReportIdemKey(ev.IdemKey)
	if !bound {
		if !ev.Queued && (ev.IdemKey == "" || strings.HasPrefix(ev.IdemKey, "report:")) {
			return true, nil // a previously spilled supervision entry
		}
		if ev.IdemKey == "" {
			return false, nil
		}
		// System alerts and older child reports use the stored tree event key. Match the
		// original recipient as well as the key, including when recovering a re-routed alert.
		found := false
		page := assistantwire.SessionTreeEventPage{Limit: assistantwire.MaxSessionTreeEventLimit}
		for !found {
			events, next, more, err := s.sessionTreeStore().SessionTreeReadEvents(ctx, proto.SessionEntityRef(machine, session), "", page)
			if err != nil {
				return false, err
			}
			for _, treeEv := range events {
				if treeEv.EventKey != ev.IdemKey {
					continue
				}
				switch treeEv.Kind {
				case proto.SessionTreeEventErrorFinal:
					return true, nil
				case proto.SessionTreeEventReport:
					childKey = projects.ProjectNodeKey(string(treeEv.NodeRef))
				}
				found = true
				break
			}
			if !more || next <= page.AfterID {
				break
			}
			page.AfterID = next
		}
		if childKey.MachineID == "" || childKey.SessionID == "" {
			return false, nil
		}
	}
	err := s.checkTreeReportParent(ctx, s.referenceKey(childKey.MachineID, childKey.SessionID), parentRef)
	if _, denied := errors.AsType[references.ReferenceDenial](err); denied {
		return false, nil
	}
	return err == nil, err
}

func (s *Service) filterWaitingProjectReports(ctx context.Context, st agentEventStore, machine, session string, rows []db.AgentEvent, now time.Time) ([]db.AgentEvent, error) {
	if !sessiontree.IsProjectSessionID(session) {
		return rows, nil
	}
	var kept []db.AgentEvent
	var retired []string
	for _, r := range rows {
		ok, err := s.projectChildReportEventAllowed(ctx, machine, session, r)
		if err != nil {
			return nil, err
		}
		if !ok {
			retired = append(retired, r.ID)
			continue
		}
		kept = append(kept, r)
	}
	if len(retired) > 0 {
		if err := st.MarkAgentEventsDelivered(ctx, retired, now); err != nil {
			return nil, err
		}
	}
	return kept, nil
}

// Agent event delivery (docs/assistant/agent-work.md, "Agent event delivery"). What the manager puts into a running
// Agent besides its owner's own words is a machine event: a worker's report for its lead, a reminder, a stall nudge,
// an Inbox follow-up. Two rules keep those from flooding the Agent's context:
//
//   - Spill: an event longer than assistant.agent_event_runes (an initial task brief: assistant.agent_brief_runes) is cut
//     to a preview that ends on a pointer line; the full text is kept in agent_events and read back with the Agent's
//     show_event tool or `personad agent event <id>` (GET /api/v1/agents/events/{id}). A protocol tail (how to report back, the closeout form) stays whole.
//   - Timing: a machine event for an Agent that is mid-turn is queued (agent_events.queued) and goes out at its next idle
//     as one batch of at most assistant.agent_event_batch_max events. The owner's own messages never pass through here:
//     they reach the Agent through the hub's send path (SendParams), so the queue cannot delay them.
//
// The queue is durable: it is the agent_events table, and a restarted manager reads the waiting targets back
// (recoverAgentEvents). The in-memory book below only remembers which targets have events waiting, to wake them when
// their session list changes.

// agentEventStore is what agent event delivery needs of the store (db.DB). A store without it (an older test double)
// delivers as before: nothing is spilled or queued.
type agentEventStore interface {
	PutAgentEvent(ctx context.Context, e db.AgentEvent) (db.AgentEvent, bool, error)
	AgentEventByID(ctx context.Context, id string) (db.AgentEvent, error)
	WaitingAgentEvents(ctx context.Context, machine, session string, limit int) ([]db.AgentEvent, error)
	AgentEventTargets(ctx context.Context) ([]db.AgentEventTarget, error)
	MarkAgentEventsDelivered(ctx context.Context, ids []string, at time.Time) error
	DropAgentEvents(ctx context.Context, machine, session string, at time.Time) (int64, error)
	PruneAgentEvents(ctx context.Context, cutoff time.Time) (int64, error)
}

func (s *Service) agentEventStore() (agentEventStore, bool) {
	st, ok := s.store().(agentEventStore)
	return st, ok
}

// agentEventsKept is how long an event's full text stays readable, and how long an event waits for a target that is
// never listed again before it is pruned.
const agentEventsKept = 30 * 24 * time.Hour

// agentEventsEvery is how often waiting targets are looked at without a session change (MaxHold, a missed update).
const agentEventsEvery = time.Minute

// agentDeliveryBook is the process's view of agent event delivery: the targets with events waiting, the flushes
// running, and each lead's stall escalation (lead_stall.go).
type agentDeliveryBook struct {
	mu       sync.Mutex
	waiting  map[[2]string]bool
	flushing map[[2]string]bool
	leads    map[[2]string]agentevent.Escalation
	screens  map[[2]string]string // the last screen fingerprint of a stalled lead
	probing  map[[2]string]bool
	held     map[[2]string]time.Time // a task leader's digest held while it is mid-turn, since (agent_events_leader.go)
}

func (b *agentDeliveryBook) initLocked() {
	if b.waiting == nil {
		b.waiting, b.flushing = map[[2]string]bool{}, map[[2]string]bool{}
		b.leads, b.screens, b.probing = map[[2]string]agentevent.Escalation{}, map[[2]string]string{}, map[[2]string]bool{}
		b.held = map[[2]string]time.Time{}
	}
}

// agentEventLimits are the configured limits, each held to its bounds (agentevent.Clamp).
type agentEventLimits struct{ event, brief, batch int }

func (s *Service) agentEventLimits(ctx context.Context) agentEventLimits {
	return agentEventLimitsOf(s.settings(ctx))
}

func agentEventLimitsOf(v Settings) agentEventLimits {
	return agentEventLimits{
		event: agentevent.Clamp(v.AgentEventRunes, agentevent.DefaultEventRunes, agentevent.MinEventRunes, agentevent.MaxEventRunes),
		brief: agentevent.Clamp(v.AgentBriefRunes, agentevent.DefaultBriefRunes, agentevent.MinBriefRunes, agentevent.MaxBriefRunes),
		batch: agentevent.Clamp(v.AgentEventBatchMax, agentevent.DefaultBatchMax, agentevent.MinBatchMax, agentevent.MaxBatchMax),
	}
}

func newAgentEventID() string { return "ev_" + randomHex(12) }

// spillAgentText is body and tail as an Agent on machine/session should get them: whole within limit runes, else the
// body cut to a preview whose full text is kept under a new event of source (agentevent.Spill). idem, when set, keeps one
// event for a text told again (the same report in a later digest). Without a store that keeps events, or when keeping
// fails, the whole text goes: an event is never cut without its full text being readable.
func (s *Service) spillAgentText(ctx context.Context, machine, session string, source agentevent.Source, idem, body, tail string, limit int) string {
	whole, _ := agentevent.Spill(body, tail, 0, "") // a limit of 0 never cuts: body and tail joined
	if _, cut := agentevent.Spill(body, tail, limit, ""); !cut {
		return whole
	}
	st, ok := s.agentEventStore()
	if !ok {
		return whole
	}
	kept, _, err := st.PutAgentEvent(ctx, db.AgentEvent{ID: newAgentEventID(), Machine: machine, Session: session,
		Source: source.String(), IdemKey: idem, Body: body, Tail: tail, CreatedAt: time.Now().UTC()})
	if err != nil {
		s.logf("agent events: keeping a long %s event for %s: %v; sending it whole", source, short(session), err)
		return whole
	}
	text, _ := agentevent.Spill(body, tail, limit, s.agentEventPointer(ctx, kept.ID))
	return text
}

func (s *Service) agentEventPointer(ctx context.Context, id string) string {
	return prompts.RenderAgentEventPointer(prompts.AgentEventPointer{Lang: string(s.lang(ctx)), ID: id})
}

// spillBrief is an initial task brief, prompt then its protocol tail, cut at assistant.agent_brief_runes. The Agent's
// session does not exist yet, so the event has no target: its id is the capability to read it.
func (s *Service) spillBrief(ctx context.Context, prompt, tail string) string {
	return s.spillAgentText(ctx, "", "", agentevent.SourceBrief, "", prompt, tail, s.agentEventLimits(ctx).brief)
}

// agentEvent is one machine event for a running Agent.
type agentEvent struct {
	Machine, Session string
	Source           agentevent.Source
	// Key is the sender's idempotency key, required: the same key for the same target is one event, a duplicate is
	// dropped.
	Key        string
	Body, Tail string
	// Now delivers at once whatever the Agent is doing, through the ordinary send path (a stall nudge: a stalled Agent
	// reads as working and would never be idle). It is still kept, spilled and deduplicated.
	Now bool
}

var errAgentEventInvalid = errors.New("agent event: a known source, a target and an idempotency key are required")

// deliverAgentEvent keeps ev and delivers it by the timing rule: queued for a busy Agent's next idle, else at once
// (Now, or a store that cannot queue: the event goes as before, whole). duplicate says an event with the same key was
// kept before and already went out or still waits in the queue: nothing was sent or queued for this one. A Now event
// kept before whose send failed is sent again under its first id, through session.send_once, so a retry after a lost
// acknowledgement is not typed in twice.
func (s *Service) deliverAgentEvent(ctx context.Context, ev agentEvent) (duplicate bool, err error) {
	if !ev.Source.Known() || ev.Source == agentevent.SourceBrief || ev.Machine == "" || ev.Session == "" || ev.Key == "" {
		return false, errAgentEventInvalid
	}
	st, ok := s.agentEventStore()
	if !ok {
		whole, _ := agentevent.Spill(ev.Body, ev.Tail, 0, "")
		return false, s.sendToSession(ctx, ev.Machine, ev.Session, whole)
	}
	now := time.Now().UTC()
	kept, created, err := st.PutAgentEvent(ctx, db.AgentEvent{ID: newAgentEventID(), Machine: ev.Machine, Session: ev.Session,
		Source: ev.Source.String(), IdemKey: ev.Key, Body: ev.Body, Tail: ev.Tail, CreatedAt: now, Queued: !ev.Now})
	if err != nil {
		return false, err
	}
	if !created && (kept.DeliveredAt != nil || kept.Queued || !ev.Now) {
		return true, nil
	}
	if !ev.Now {
		s.noteAgentEventsWaiting(ev.Machine, ev.Session)
		go s.flushAgentEvents(context.WithoutCancel(ctx), ev.Machine, ev.Session)
		return false, nil
	}
	text, _ := agentevent.Spill(kept.Body, kept.Tail, s.agentEventLimits(ctx).event, s.agentEventPointer(ctx, kept.ID))
	if err := s.sendAgentEventText(ctx, ev.Machine, ev.Session, agentEventOnceID([]string{kept.ID}), text); err != nil {
		return false, err
	}
	if err := st.MarkAgentEventsDelivered(ctx, []string{kept.ID}, time.Now().UTC()); err != nil {
		s.logf("agent events: %s reached %s, not recorded: %v", kept.ID, short(ev.Session), err)
	}
	return false, nil
}

// sendAgentEventText sends text to machine/session as the manager (the turn it starts is the manager's doing, as
// sendToSession's), once per onceID: a retry of the same event or batch after a lost acknowledgement is not typed in
// again.
func (s *Service) sendAgentEventText(ctx context.Context, machine, session, onceID, text string) error {
	s.work.mu.Lock()
	s.work.init()
	s.work.sent[[2]string{machine, session}] = time.Now()
	s.work.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, s.workSendWait(machine, session))
	defer cancel()
	return s.call(ctx, machine, DeviceSessionSendOnce, map[string]any{"session_id": session, "text": text, "client_msg_id": onceID}, nil)
}

// agentEventOnceID is the send-once id of one event or one batch: the same members, the same id.
func agentEventOnceID(ids []string) string {
	if len(ids) == 1 {
		return "agent-event:" + ids[0]
	}
	sum := sha256.Sum256([]byte(strings.Join(ids, ",")))
	return "agent-events:" + hex.EncodeToString(sum[:12])
}

func (s *Service) noteAgentEventsWaiting(machine, session string) {
	b := &s.agentDelivery
	b.mu.Lock()
	b.initLocked()
	b.waiting[[2]string{machine, session}] = true
	b.mu.Unlock()
}

// agentEventsSessionsChanged wakes the waiting targets on machine that list goes idle on (sessionsChanged).
func (s *Service) agentEventsSessionsChanged(machine string, list []proto.Session) {
	b := &s.agentDelivery
	b.mu.Lock()
	b.initLocked()
	var due []string
	for _, c := range list {
		if b.waiting[[2]string{machine, c.SessionID}] && !agentWorking(c) {
			due = append(due, c.SessionID)
		}
	}
	b.mu.Unlock()
	for _, sid := range due {
		go s.flushAgentEvents(context.Background(), machine, sid)
	}
}

func agentWorking(c proto.Session) bool {
	return c.State == proto.StateWorking || c.Status == proto.StatusWorking
}

// agentEventTarget is what the timing rule needs to know of a target now.
func (s *Service) agentEventTarget(machine, session string, oldest time.Duration) agentevent.Target {
	c, listed := s.nodeSession(machine, session)
	if !listed {
		// Not listed (its computer away, or a list that does not have it yet): it waits. Absence is never read as an
		// end: a session the node lists late would lose its events. What waits past agentEventsKept is pruned.
		return agentevent.Away(oldest)
	}
	switch {
	case stoppedAgent(c):
		return agentevent.Gone()
	case agentWorking(c):
		return agentevent.Busy(oldest)
	}
	return agentevent.Idle(oldest)
}

// flushAgentEvents delivers one batch of target machine/session's waiting events when the timing rule allows, and
// goes on with the next batch while more wait and the target stays idle. One flush per target runs at a time.
func (s *Service) flushAgentEvents(ctx context.Context, machine, session string) {
	st, ok := s.agentEventStore()
	if !ok {
		return
	}
	key := [2]string{machine, session}
	b := &s.agentDelivery
	b.mu.Lock()
	b.initLocked()
	if b.flushing[key] {
		b.mu.Unlock()
		return
	}
	b.flushing[key] = true
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.flushing, key)
		b.mu.Unlock()
	}()
	for range agentevent.MaxBatchMax { // bounded: a target that keeps taking batches yields to the next pass
		more, err := s.flushAgentEventBatch(ctx, st, machine, session, s.agentEventTarget)
		if err != nil {
			s.logf("agent events: %s on %s: %v; kept for the next idle", short(session), machine, err)
			return
		}
		if !more {
			return
		}
	}
}

// flushAgentEventBatch sends one batch; more says further events wait and the target may take them now. target says
// what the target is doing now (agentEventTarget).
func (s *Service) flushAgentEventBatch(ctx context.Context, st agentEventStore, machine, session string,
	target func(machine, session string, oldest time.Duration) agentevent.Target) (more bool, err error) {
	limits := s.agentEventLimits(ctx)
	rows, err := st.WaitingAgentEvents(ctx, machine, session, limits.batch+1)
	if err != nil {
		return false, err
	}
	key := [2]string{machine, session}
	if len(rows) == 0 {
		b := &s.agentDelivery
		b.mu.Lock()
		delete(b.waiting, key)
		b.mu.Unlock()
		return false, nil
	}
	now := time.Now().UTC()
	totalRows := len(rows)
	rows, err = s.filterWaitingProjectReports(ctx, st, machine, session, rows, now)
	if err != nil {
		return false, err
	}
	var runtimeMachine, runtime string
	if len(rows) != 0 {
		runtimeMachine, runtime, err = s.projects().ProjectEventRuntime(ctx, machine, session)
		if err != nil {
			return false, err
		}
		switch agentevent.Decide(target(runtimeMachine, runtime, now.Sub(rows[0].CreatedAt))) {
		case agentevent.Wait:
			return false, nil
		case agentevent.Drop:
			n, err := st.DropAgentEvents(ctx, machine, session, now)
			s.logf("agent events: %s on %s has ended; %d waiting event(s) dropped (their text stays readable)", short(session), machine, n)
			b := &s.agentDelivery
			b.mu.Lock()
			delete(b.waiting, key)
			b.mu.Unlock()
			return false, err
		}
		// A child may have been refiled while activating the project manager.
		rows, err = s.filterWaitingProjectReports(ctx, st, machine, session, rows, time.Now().UTC())
		if err != nil {
			return false, err
		}
	}
	if len(rows) == 0 {
		if totalRows <= limits.batch {
			b := &s.agentDelivery
			b.mu.Lock()
			delete(b.waiting, key)
			b.mu.Unlock()
			return false, nil
		}
		return true, nil
	}
	batch := agentevent.Batch(rows, func(r db.AgentEvent) time.Time { return r.CreatedAt },
		func(r db.AgentEvent) string { return r.ID }, limits.batch)
	text := s.renderAgentEventBatch(ctx, batch, limits, len(rows) > len(batch))
	ids := make([]string, 0, len(batch))
	for _, r := range batch {
		ids = append(ids, r.ID)
	}
	if err := s.sendAgentEventText(ctx, runtimeMachine, runtime, agentEventOnceID(ids), text); err != nil {
		return false, err
	}
	if err := st.MarkAgentEventsDelivered(ctx, ids, time.Now().UTC()); err != nil {
		// Delivered but not recorded: the next pass sends the same batch again under the same send-once id.
		return false, fmt.Errorf("batch delivered, not recorded: %w", err)
	}
	s.logf("agent events: %d event(s) to %s on %s", len(batch), short(session), machine)
	return totalRows > limits.batch, nil
}

// renderAgentEventBatch is the one message for batch: each event under its compact header, its text spilled.
func (s *Service) renderAgentEventBatch(ctx context.Context, batch []db.AgentEvent, limits agentEventLimits, more bool) string {
	loc := s.location(ctx)
	lang := string(s.lang(ctx))
	items := make([]prompts.AgentEventBatchItem, 0, len(batch))
	for _, r := range batch {
		pointer := prompts.RenderAgentEventPointer(prompts.AgentEventPointer{Lang: lang, ID: r.ID})
		text, _ := agentevent.Spill(r.Body, r.Tail, limits.event, pointer)
		items = append(items, prompts.AgentEventBatchItem{ID: r.ID, Source: r.Source, At: r.CreatedAt.In(loc).Format("15:04"), Text: text})
	}
	return prompts.RenderAgentEventBatch(prompts.AgentEventBatch{Lang: lang, Events: items, More: more})
}

// agentEventsLoop delivers what a manager before this one left waiting, then looks at the waiting targets every
// agentEventsEvery (an Agent that went idle without a session update, MaxHold) and prunes old events daily.
func (s *Service) agentEventsLoop(ctx context.Context) {
	s.recoverAgentEvents(ctx)
	tick := time.NewTicker(agentEventsEvery)
	defer tick.Stop()
	var pruned time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			// Re-read who waits from the table: an event kept while a flush of its target was finishing would
			// otherwise lose its wake until the next restart.
			s.recoverAgentEvents(ctx)
			s.agentDelivery.mu.Lock()
			s.agentDelivery.initLocked()
			targets := make([][2]string, 0, len(s.agentDelivery.waiting))
			for k := range s.agentDelivery.waiting {
				targets = append(targets, k)
			}
			s.agentDelivery.mu.Unlock()
			for _, k := range targets {
				s.flushAgentEvents(ctx, k[0], k[1])
			}
			if now.Sub(pruned) >= 24*time.Hour {
				pruned = now
				if st, ok := s.agentEventStore(); ok {
					if _, err := st.PruneAgentEvents(ctx, now.Add(-agentEventsKept)); err != nil {
						s.logf("agent events: prune: %v", err)
					}
				}
			}
		}
	}
}

// recoverAgentEvents rebuilds the waiting targets from agent_events: the queue itself is durable, only the process's
// note of who waits is not.
func (s *Service) recoverAgentEvents(ctx context.Context) {
	st, ok := s.agentEventStore()
	if !ok {
		return
	}
	targets, err := st.AgentEventTargets(ctx)
	if err != nil {
		s.logf("agent events: recover: %v", err)
		return
	}
	for _, t := range targets {
		s.noteAgentEventsWaiting(t.Machine, t.Session)
	}
}

// ---- reading an event back ----

// agentEventText is an event's full text: body and tail as they were kept.
func agentEventText(e db.AgentEvent) string {
	whole, _ := agentevent.Spill(e.Body, e.Tail, 0, "")
	return whole
}

// toolShowEvent is show_event for the Agent machine/session: an event sent to it, or a task brief (no target: its
// id is the capability). Any other id reads as not found, so an Agent cannot tell another's ids from unknown ones.
func (s *Service) toolShowEvent(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	var a struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(args, &a)
	id := strings.TrimSpace(a.ID)
	st, ok := s.agentEventStore()
	if !ok {
		return "", errors.New("events are not kept on this hub")
	}
	e, err := st.AgentEventByID(ctx, id)
	if err == nil && sessiontree.IsProjectSessionID(e.Session) && !agentEventReadableBy(e, machine, session) {
		node, resolveErr := s.projects().ProjectSessionNode(ctx, machine, session)
		if resolveErr != nil {
			return "", resolveErr
		}
		if node != nil {
			machine, session = node.MachineID, node.SessionID
		}
	}
	if errors.Is(err, db.ErrAgentEventNotFound) || err == nil && !agentEventReadableBy(e, machine, session) {
		return "", fmt.Errorf("there is no event %q for this session", id)
	}
	if err != nil {
		return "", err
	}
	allowed, err := s.projectChildReportEventAllowed(ctx, machine, session, e)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", fmt.Errorf("there is no event %q for this session", id)
	}
	return agentEventText(e), nil
}

func agentEventReadableBy(e db.AgentEvent, machine, session string) bool {
	return e.Session == "" || e.Machine == machine && e.Session == session
}

// agentEventRoutes: GET /api/v1/agents/events/{id}, an event as the owner reads it (`personad agent event`): the
// user's own full-access clients only, as the events can carry anything an Agent was told.
func (s *Service) agentEventRoutes() {
	s.handle(assistantwire.RouteAgentEvent, func(w http.ResponseWriter, r *http.Request) {
		if !userOnly(w, r) {
			return
		}
		st, ok := s.agentEventStore()
		if !ok {
			apierr.Write(w, http.StatusServiceUnavailable, errors.New(i18n.T(s.lang(r.Context()), "assistant-agent_events.not_kept")))
			return
		}
		e, err := st.AgentEventByID(r.Context(), r.PathValue("id"))
		if errors.Is(err, db.ErrAgentEventNotFound) {
			apierr.Write(w, http.StatusNotFound, errors.New(i18n.T(s.lang(r.Context()), "assistant-agent_events.not_found")))
			return
		}
		if err != nil {
			apierr.Call(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"id": e.ID, "machine_id": e.Machine, "session_id": e.Session, "source": e.Source,
			"created_at": e.CreatedAt, "queued": e.Queued, "delivered_at": e.DeliveredAt, "text": agentEventText(e)})
	})
}
