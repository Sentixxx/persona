package assistant

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The stuck watch is the hub's backstop for a supervised task nobody moves: one whose Agent did not start (after the
// automatic retries, start_auto_retry.go, or at once for a definite failure), that was handed out and never got an
// Agent, whose Agents all stopped, or whose Agent is open but showed no progress for stuckAfter. The watch wakes the
// task's own supervisor with a stuck signal. If the task remains untouched for stuckEscalateAfter, the main
// conversation receives stuck_escalated with the original wake's delivery evidence.
//
// Each stretch is told once (its key: what it is and since when), the escalation once per stretch, and both are kept
// in a durable ledger (stuckWatchKey) so a restart neither repeats nor forgets them. Waits that are someone's on
// purpose are left to their own mechanisms: a park whose time has not come, a decision with the owner (needs_user), the
// owner's check (user_check), a finished stretch waiting for review, an Agent waiting for an answer, a start that is
// queued or on its way.

const stuckWatchKey = "assistant.stuck_watch"

var (
	// stuckAfter is how long an open task may go with no Agent progress before its supervisor is woken.
	stuckAfter = 60 * time.Minute
	// stuckEscalateAfter is measured from issuing the wake, including time spent waiting to deliver it.
	stuckEscalateAfter = 30 * time.Minute
	// stuckFailedLookback: a failed start older than this is left to the to-do list (no wake after a long outage of
	// the watch itself, or on its first run, for starts nobody wanted any more).
	stuckFailedLookback = 24 * time.Hour
	// stuckWakesPerPass bounds new wakes in one pass, so a first run over many old tasks does not flood anyone.
	stuckWakesPerPass = 5
)

// The causes a stuck stretch has.
const (
	stuckFailed     = "failed"
	stuckNotStarted = "not_started"
	stuckStopped    = "stopped"
	stuckNoProgress = "no_progress"
	stuckOverdue    = "overdue"
)

// stuckIncident is one stuck stretch of one to-do: what was told, to whom and when.
type stuckIncident struct {
	Key         string    `json:"key"`
	Cause       string    `json:"cause"`
	Supervisor  string    `json:"supervisor,omitempty"`
	Detail      string    `json:"detail,omitempty"`
	WokeAt      time.Time `json:"woke_at"`
	EscalatedAt time.Time `json:"escalated_at,omitzero"`
	HandledAt   time.Time `json:"handled_at,omitzero"`
	ReceivedAt  time.Time `json:"received_at,omitzero"`
	QueuedAt    time.Time `json:"queued_at,omitzero"`
}

func (inc stuckIncident) matchesWake(g superviseSignal) bool {
	return g.Kind == sigStuck && g.Key == inc.Key ||
		g.Kind == sigFailed && inc.Cause == stuckFailed && g.Generation.Equal(inc.WokeAt)
}

func (s *Service) noteStuckWakeReceived(ctx context.Context, to string, msg relayMsg, signals []superviseSignal) {
	if !slices.ContainsFunc(signals, func(g superviseSignal) bool { return g.Kind == sigStuck || g.Kind == sigFailed }) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), relayWriteTimeout)
	defer cancel()
	s.updateStuckLedger(ctx, func(doc *stuckLedger) bool {
		changed := false
		for _, g := range signals {
			if inc := doc.Incidents[g.Todo]; inc != nil && inc.Supervisor == to && inc.ReceivedAt.IsZero() && inc.matchesWake(g) {
				inc.ReceivedAt, inc.QueuedAt, changed = time.Now().UTC(), msg.QueuedAt, true
			}
		}
		return changed
	})
}

type stuckWakeDelivery struct {
	Phase           WakePhase `json:"phase"`
	QueueAgeSeconds int64     `json:"queue_age_seconds"`
	Blocker         string    `json:"blocker"`
}

func (s *Service) stuckWakeDelivery(ctx context.Context, cfg Settings, escalation superviseSignal, inc stuckIncident) stuckWakeDelivery {
	now, lang := escalation.At, s.lang(ctx)
	since, until := inc.WokeAt, now
	phase, reason := WakeConfirming(), "assistant-conversations.stuck_wait_unconfirmed"
	var msg relayMsg
	var pos, total int
	b := &s.relays
	b.mu.Lock()
	turn := b.ownerTurns[inc.Supervisor]
	if s.relayLocked(ctx) {
		q := b.st.Queue[inc.Supervisor]
		for i, m := range q {
			signals, _ := decodeDigestSignals(m.Signals)
			if slices.ContainsFunc(signals, func(g superviseSignal) bool { return g.Todo == escalation.Todo && inc.matchesWake(g) }) {
				msg, pos, total = m, i+1, len(q)
				break
			}
		}
		for _, kind := range []string{sigStuck, sigFailed} {
			key := (superviseSignal{Todo: escalation.Todo, Kind: kind}).id()
			if inc.matchesWake(b.st.SupervisePending[key]) {
				phase, reason = WakeQueued(), "assistant-conversations.stuck_wait_dispatch"
				break
			}
		}
	}
	b.mu.Unlock()
	// A receipt is recorded before a confirmed relay leaves the queue.
	s.readStuckLedger(ctx, func(doc *stuckLedger) {
		if current := doc.Incidents[escalation.Todo]; current != nil && current.Key == inc.Key && current.WokeAt.Equal(inc.WokeAt) {
			inc.ReceivedAt, inc.QueuedAt = current.ReceivedAt, current.QueuedAt
		}
	})
	if !inc.ReceivedAt.IsZero() {
		since = cmp.Or(inc.QueuedAt, since)
		until, phase, reason = inc.ReceivedAt, WakeDelivered(), "assistant-conversations.stuck_wait_action"
	} else if pos > 0 {
		since = msg.queuedSince()
		machine := s.conversationMachine(ctx, inc.Supervisor, cfg.MachineID)
		if reason = msg.attemptWaitKey(); reason != "" {
			msg.TriedAt = cmp.Or(msg.TriedAt, msg.DoubtedAt)
			if arrived, err := s.relayArrived(machine, inc.Supervisor, msg); arrived {
				phase, reason = WakeDelivered(), "assistant-conversations.stuck_wait_action"
			} else if msg.DeliveryQueued && err == nil {
				phase = WakeQueued()
			} else {
				phase = WakeConfirming()
			}
		} else {
			c, _ := s.session(ctx, machine, inc.Supervisor)
			blocker := DescribeRelayWait(lang, c.Status == proto.StatusWorking, c.Starting,
				!turn.at.IsZero() && now.Sub(turn.at) < ownerTurnMax, false, msg.Due.After(now),
				c.Status == proto.StatusOffline || s.historyMachineOffline(ctx, machine), pos, total)
			return stuckWakeDelivery{Phase: WakeQueued(), QueueAgeSeconds: int64(max(now.Sub(since), 0) / time.Second), Blocker: blocker}
		}
	}
	return stuckWakeDelivery{Phase: phase, QueueAgeSeconds: int64(max(until.Sub(since), 0) / time.Second), Blocker: i18n.T(lang, reason)}
}

// stuckLedger is the durable document of the stuck watch: incidents and automatic start retries, by to-do.
type stuckLedger struct {
	Incidents map[string]*stuckIncident    `json:"incidents,omitempty"`
	Retries   map[string]*startAutoRetries `json:"retries,omitempty"`
}

type stuckBook struct {
	mu     sync.Mutex
	loaded bool
	doc    stuckLedger
}

// loadStuckLocked reads the ledger once (b.mu held). A failed read is tried again on the next use.
func (s *Service) loadStuckLocked(ctx context.Context) bool {
	b := &s.stuck
	if b.loaded {
		return true
	}
	if st := s.store(); st != nil {
		var doc stuckLedger
		if _, err := st.Setting(ctx, stuckWatchKey, &doc); err != nil {
			s.logf("stuck watch: read ledger: %v", err)
			return false
		}
		b.doc = doc
	}
	b.loaded = true
	return true
}

// updateStuckLedger changes the ledger under its lock and saves it when change says it changed.
func (s *Service) updateStuckLedger(ctx context.Context, change func(*stuckLedger) bool) {
	b := &s.stuck
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.loadStuckLocked(ctx) || !change(&b.doc) {
		return
	}
	if st := s.store(); st != nil {
		if err := st.PutSetting(ctx, stuckWatchKey, b.doc); err != nil {
			s.logf("stuck watch: save ledger: %v", err)
		}
	}
}

// readStuckLedger reads the ledger under its lock.
func (s *Service) readStuckLedger(ctx context.Context, read func(*stuckLedger)) {
	b := &s.stuck
	b.mu.Lock()
	defer b.mu.Unlock()
	if s.loadStuckLocked(ctx) {
		read(&b.doc)
	}
}

// stuckCase is what the watch found stuck about one to-do now.
type stuckCase struct {
	cause   string
	since   time.Time
	key     string
	minutes int
}

// stuckHandledAt is the latest time its supervisor did something with the task: a review of any verdict (rework,
// park, cancel, accept, needs_user…) or a message to its Agent.
func stuckHandledAt(v *Supervision) time.Time {
	var at time.Time
	if v == nil {
		return at
	}
	if r := triageLatestReview(v); r != nil && r.At.After(at) {
		at = r.At
	}
	if v.FollowedUpAt != nil && v.FollowedUpAt.After(at) {
		at = *v.FollowedUpAt
	}
	return at
}

func stuckLater(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// stuckOf says whether supervised to-do t is stuck now, and how. agents are its listed sessions (taskAgentsIn),
// starting that a start of its Agent is queued or on its way, progressAt the latest real progress the hub saw of its
// Agents (supervise_progress.go). Pure: the watch and the tests share it.
func stuckOf(t Todo, agents []proto.Session, starting bool, progressAt, now time.Time) (stuckCase, bool) {
	v := t.Supervision
	if v == nil || t.Cancelled() {
		return stuckCase{}, false
	}
	handled := stuckHandledAt(v)
	if t.failedStart() {
		failed := *t.DoneAt
		if now.Sub(failed) > stuckFailedLookback {
			return stuckCase{}, false
		}
		if st := v.state(t); st == reviewAccepted || st == reviewCancelled {
			return stuckCase{}, false
		}
		// At once after the failure; once its supervisor did something with it and it still did not start, again
		// after stuckAfter.
		since, after := failed, time.Duration(0)
		if handled.After(failed) {
			since, after = handled, stuckAfter
		}
		if now.Sub(since) < after {
			return stuckCase{}, false
		}
		return stuckCase{cause: stuckFailed, since: since, minutes: int(now.Sub(failed).Minutes()),
			key: stuckFailed + "@" + failed.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano) + "@" +
				since.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)}, true
	}
	if t.DoneAt != nil {
		return stuckCase{}, false
	}
	clock := stuckLater(stuckLater(t.CreatedAt, handled), progressAt)
	if t.ReopenedAt != nil {
		clock = stuckLater(clock, *t.ReopenedAt)
	}
	switch v.state(t) {
	case "", reviewRework:
	case reviewParked:
		p := v.parked()
		if p == nil || p.Until.IsZero() || p.Until.After(now) {
			return stuckCase{}, false // waits on purpose until its time (a legacy park with no time: parked_due's)
		}
		// Its time came: parked_due wakes its supervisor then, and the watch is the backstop an hour after.
		clock = stuckLater(clock, p.Until.Add(stuckAfter))
	default:
		return stuckCase{}, false // with the owner, the owner's check, waiting for review, or closing: their own rules
	}
	if v.Waits != nil || starting {
		return stuckCase{}, false
	}
	if v.Progress != nil {
		clock = stuckLater(clock, v.Progress.At)
	}
	active := activeTodoAgents(t)
	for _, a := range active {
		clock = stuckLater(clock, a.LinkedAt)
	}
	working := false
	for _, c := range agents {
		if c.State == proto.StateNeedsYou || c.PendingInteractions > 0 || aliveBackgroundWork(c, now) {
			return stuckCase{}, false // waits for an answer (needs_you), or has live background work
		}
		clock = stuckLater(clock, stalledSessionMoved(c))
		working = working || c.State == proto.StateWorking
	}
	if now.Sub(clock) < stuckAfter {
		return stuckCase{}, false
	}
	cause := stuckNoProgress
	switch {
	case len(t.Agents) == 0:
		cause = stuckNotStarted
	case !working:
		cause = stuckStopped
	}
	return stuckCase{cause: cause, since: clock, minutes: int(now.Sub(clock).Minutes()),
		key: cause + "@" + clock.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)}, true
}

func stuckDetail(t Todo, c stuckCase, retries *startAutoRetries) string {
	switch c.cause {
	case stuckFailed:
		d := "its Agent did not start: " + clip(oneLine(t.StartError), 200)
		if sum := autoRetrySummary(retries); sum != "" {
			d += "; " + sum
		} else {
			d += "; not a passing failure, so the hub did not retry it"
		}
		return d + "; retry it (task_retry), move it, re-plan or cancel it"
	case stuckNotStarted:
		return fmt.Sprintf("handed out %d minutes ago and no Agent has started on it", c.minutes)
	case stuckStopped:
		return fmt.Sprintf("its Agents stopped %d minutes ago with nothing scheduled to wake them", c.minutes)
	case stuckOverdue:
		return fmt.Sprintf("it is %d minutes past its due time and still open; finish or close it, or move its due "+
			"with todo_update if more time is right", c.minutes)
	}
	return fmt.Sprintf("its Agent is open but showed no progress (no reply, tool call or report) for %d minutes", c.minutes)
}

// realProgressAt is the latest real progress the hub saw of t's listed Agents (supervise_progress.go).
func (s *Service) realProgressAt(agents []proto.Session) time.Time {
	var at time.Time
	b := &s.progress
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range agents {
		if w := b.m[[2]string{c.MachineID, c.SessionID}]; w != nil {
			at = stuckLater(at, w.progressAt)
		}
	}
	return at
}

// stuckStartQueued: t's start waits in a queue (admission, a workspace, prerequisites, a gateway's quota) or is on its
// way: not stuck, those waits are told by their own rules (tasks_orphan.go's queued orphan).
func (s *Service) stuckStartQueued(ctx context.Context, t Todo) bool {
	if s.taskStartOnWay(t.ID) {
		return true
	}
	if len(t.Agents) > 0 || t.PlanID == "" {
		return false
	}
	p, i, err := s.currentPlanAssignment(ctx, t)
	if err != nil {
		return true // unknown is not evidence of a task nobody started
	}
	return p.Tasks[i].Queue != nil
}

func movingWithin(agents []proto.Session, progress []time.Time, now time.Time, window time.Duration) bool {
	var last time.Time
	for _, at := range progress {
		last = stuckLater(last, at)
	}
	working := false
	for _, session := range agents {
		if session.Status == proto.StatusOffline {
			continue
		}
		if aliveBackgroundWork(session, now) {
			return true
		}
		if session.State == proto.StateWorking {
			working = true
			last = stuckLater(last, stalledSessionMoved(session))
		}
	}
	return working && now.Sub(last) < window
}

// stuckWatch is one pass of the stuck watch (see above) at now, with the machines' lists read in this pass. It
// returns the signals it raised.
func (s *Service) stuckWatch(ctx context.Context, now time.Time, lists machineSessions) []superviseSignal {
	if lists == nil {
		lists = machineSessions{}
	}
	cfg, loc := s.settings(ctx), s.location(ctx)
	tasks := s.todosWhere(ctx, "*", func(t *Todo) bool {
		return t.Supervision != nil && (t.DoneAt == nil || t.failedStart())
	})
	type found struct {
		t   Todo
		c   stuckCase
		sup string
	}
	var cases []found
	open := map[string]bool{}
	unread := map[string]bool{} // its machines could not be asked: its stretch, if any, is kept as it is
	for _, t := range tasks {
		open[t.ID] = true
		if t.Supervision.state(t) == reviewUserCheck {
			continue
		}
		var agents []proto.Session
		starting := false
		if t.DoneAt == nil {
			unknown := false
			for _, a := range activeTodoAgents(t) {
				l, ok := lists[a.MachineID]
				if !ok {
					l.list, l.err = s.sessions(ctx, a.MachineID)
					lists[a.MachineID] = l
				}
				unknown = unknown || l.err != nil
			}
			if unknown {
				unread[t.ID] = true
				continue // a machine that did not answer is not evidence of a stop
			}
			agents = s.taskAgentsIn(ctx, t, lists)
			if len(t.Agents) == 0 {
				starting = s.stuckStartQueued(ctx, t)
			}
		}
		progress := s.realProgressAt(agents)
		c, ok := stuckOf(t, agents, starting, progress, now)
		if due, has := t.dueBy(loc); !ok && has {
			c, ok = overdueStuckOf(t, due, starting, now) // past its deadline and still open (plan_due.go)
			if ok {
				moved := []time.Time{progress}
				for _, agent := range activeTodoAgents(t) {
					moved = append(moved, agent.LinkedAt)
				}
				if report := t.Supervision.Progress; report != nil {
					moved = append(moved, report.At)
				}
				if movingWithin(agents, moved, now, stuckAfter) {
					plan, index, err := s.currentPlanAssignment(ctx, t)
					if err == nil {
						task := plan.Tasks[index]
						ok = task.DueSource != dueAuto || task.Due != todoDueString(t)
					}
				}
			}
		}
		if ok {
			cases = append(cases, found{t: t, c: c, sup: s.effectiveSupervisor(ctx, cfg, t)})
		}
	}
	retries := map[string]*startAutoRetries{}
	for _, f := range cases {
		if f.c.cause == stuckFailed {
			retries[f.t.ID] = s.startAutoRetriesOf(ctx, f.t.ID)
		}
	}
	var out []superviseSignal
	escalating := map[string]stuckIncident{}
	s.updateStuckLedger(ctx, func(doc *stuckLedger) bool {
		changed := false
		stuck := map[string]bool{}
		woke := 0
		for _, f := range cases {
			t, c := f.t, f.c
			stuck[t.ID] = true
			inc := doc.Incidents[t.ID]
			if inc == nil || inc.Key != c.key {
				if woke >= stuckWakesPerPass {
					continue // the next pass takes it
				}
				woke++
				inc = &stuckIncident{Key: c.key, Cause: c.cause, Supervisor: f.sup, WokeAt: now.UTC(),
					Detail: stuckDetail(t, c, retries[t.ID])}
				if doc.Incidents == nil {
					doc.Incidents = map[string]*stuckIncident{}
				}
				doc.Incidents[t.ID], changed = inc, true
				out = append(out, superviseSignal{Todo: t.ID, Kind: sigStuck, Key: c.key, Detail: inc.Detail,
					Minutes: c.minutes, At: now})
				continue
			}
			if !inc.HandledAt.IsZero() || !inc.EscalatedAt.IsZero() {
				continue
			}
			if stuckHandledAt(t.Supervision).After(inc.WokeAt) || f.sup != inc.Supervisor {
				inc.HandledAt, changed = now.UTC(), true // its supervisor took it up, or it went to another one
				continue
			}
			if now.Sub(inc.WokeAt) < stuckEscalateAfter || cfg.Main == "" {
				continue
			}
			inc.EscalatedAt, changed = now.UTC(), true
			escalating[t.ID] = *inc
			out = append(out, superviseSignal{Todo: t.ID, Kind: sigStuckEscalated, To: cfg.Main, Recipient: inc.Supervisor,
				Key: "escalated@" + inc.Key, Minutes: int(now.Sub(inc.WokeAt).Minutes()), At: now,
				Detail: inc.Detail})
		}
		for id := range doc.Incidents {
			if !stuck[id] && !unread[id] {
				delete(doc.Incidents, id) // moving again, closed, or waiting on purpose: the stretch is over
				changed = true
			}
		}
		for id := range doc.Retries {
			if !open[id] {
				delete(doc.Retries, id) // closed for good: its retries are history
				changed = true
			}
		}
		return changed
	})
	for i, g := range out {
		if inc, ok := escalating[g.Todo]; ok {
			delivery := s.stuckWakeDelivery(ctx, cfg, g, inc)
			g.WakeDelivery = &delivery
			g.Detail = delivery.Phase.Detail(s.lang(ctx), time.Duration(delivery.QueueAgeSeconds)*time.Second, short(g.Recipient), delivery.Blocker, g.Detail)
			out[i] = g
		}
		s.signal(g)
	}
	return out
}

// stuckSignalHolds: stuck signal g still names the to-do's current stretch, and for an escalation, one its supervisor
// has not taken up since.
func (s *Service) stuckSignalHolds(ctx context.Context, g superviseSignal) bool {
	t, ok := s.todoNow(g.Todo)
	if !ok || t.Supervision == nil || t.Cancelled() || t.Supervision.state(t) == reviewUserCheck {
		return false
	}
	holds := false
	s.readStuckLedger(ctx, func(doc *stuckLedger) {
		inc := doc.Incidents[g.Todo]
		if inc == nil {
			return
		}
		switch g.Kind {
		case sigStuck:
			holds = inc.Key == g.Key
		case sigStuckEscalated:
			holds = "escalated@"+inc.Key == g.Key && inc.HandledAt.IsZero()
		}
	})
	return holds
}
