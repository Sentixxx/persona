package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

var agentSendOfflineGrace = 2 * time.Minute
var agentSendWaitTTL = 6 * time.Hour

type agentSendWaitKey struct {
	Supervisor string
	TodoID     string
}

type agentSendWaitTracker struct {
	mu      sync.Mutex
	epoch   uint64
	batches map[agentSendWaitKey]*agentSendWaitBatch
}

type agentSendWaitBatch struct {
	targets    map[SessionRef]*agentSendWaitTarget
	lastSentAt time.Time
	epoch      uint64
	// Keep the settled targets while the wake can still be retracted and expanded by another send.
	wakeKey string
}

type agentSendWaitTarget struct {
	sentAt            time.Time
	baselineRev       int64
	baselineUpdatedAt time.Time
	label             string
	sawWorking        bool
	settled           bool
	settledAt         time.Time
	outcome           string
}

func shouldTrackAgentSendWake(text string, attachments int, obs *agentWaitResult) bool {
	if attachments == 0 && exitText(text) {
		return false
	}
	return obs == nil || obs.State == "" || obs.State == "timeout" || obs.State == "unavailable"
}

func (s *Service) trackAgentSendReplyWait(ctx context.Context, self, machine string, pre proto.Session, sentAt time.Time) {
	key := agentSendWaitKey{Supervisor: self}
	if t, ok := s.taskOf(ctx, machine, pre.SessionID); ok {
		owner := t.Origin
		if t.Supervision != nil {
			owner = s.effectiveSupervisor(ctx, s.settings(ctx), t)
		}
		if owner == self {
			key.TodoID = t.ID
		}
	}
	ref := SessionRef{MachineID: machine, SessionID: pre.SessionID}
	w := &s.tasks.agentSendWaits
	w.mu.Lock()
	w.prune(sentAt)
	if w.batches == nil {
		w.batches = make(map[agentSendWaitKey]*agentSendWaitBatch)
	}
	batch := w.batches[key]
	if batch == nil {
		batch = &agentSendWaitBatch{targets: make(map[SessionRef]*agentSendWaitTarget)}
		w.batches[key] = batch
	}
	if target := batch.targets[ref]; target != nil && sentAt.Before(target.sentAt) {
		w.mu.Unlock()
		return // an older concurrent send finished its call after the newer send registered
	}
	oldWakeKey := batch.wakeKey
	w.epoch++
	batch.epoch, batch.wakeKey = w.epoch, ""
	if sentAt.After(batch.lastSentAt) {
		batch.lastSentAt = sentAt
	}
	batch.targets[ref] = &agentSendWaitTarget{
		sentAt: sentAt, baselineRev: pre.Rev, baselineUpdatedAt: pre.UpdatedAt, label: agentLabel(pre),
	}
	w.mu.Unlock()
	s.retractSuperviseSignal(superviseSignal{Todo: key.TodoID, Kind: sigAgentSendReplies, To: self, Key: oldWakeKey})
}

func (t *agentSendWaitTarget) settle(outcome string, now time.Time) {
	t.settled, t.outcome, t.settledAt = true, outcome, now
}

func agentSendTurnOutcome(sess proto.Session) string {
	if err, kind := latestTurnError(sess); err != "" || kind != "" {
		return "interrupted"
	}
	return "replied"
}

func (b *agentSendWaitBatch) completedSignal(key agentSendWaitKey) (superviseSignal, bool) {
	if b.wakeKey != "" {
		return superviseSignal{}, false
	}
	for _, target := range b.targets {
		if !target.settled {
			return superviseSignal{}, false
		}
	}
	var at time.Time
	incomplete := false
	details := make([]string, 0, len(b.targets))
	for ref, target := range b.targets {
		if target.settledAt.After(at) {
			at = target.settledAt
		}
		incomplete = incomplete || target.outcome != "replied"
		details = append(details, fmt.Sprintf("%s (%s/%s): %s",
			clip(oneLine(target.label), 80), ref.MachineID, ref.SessionID, target.outcome))
	}
	slices.Sort(details)
	b.wakeKey = fmt.Sprintf("%d@%d", b.lastSentAt.UnixNano(), b.epoch)
	return superviseSignal{
		Todo: key.TodoID, To: key.Supervisor, Kind: sigAgentSendReplies, At: at,
		Key: b.wakeKey, Detail: strings.Join(details, "; "), AgentSendIncomplete: incomplete, agentSendTracked: true,
	}, true
}

func (s *Service) noteAgentSendReplyObserved(machine string, sess proto.Session, now time.Time) {
	ref := SessionRef{MachineID: machine, SessionID: sess.SessionID}
	w := &s.tasks.agentSendWaits
	var wakes []superviseSignal
	w.mu.Lock()
	w.prune(now)
	for key, batch := range w.batches {
		target := batch.targets[ref]
		if target == nil || target.settled || now.Before(target.sentAt) {
			continue
		}
		outcome := agentSendTurnOutcome(sess)
		if agentSendNeedsYou(&sess) {
			outcome = "needs_you"
		}
		target.settle(outcome, now)
		if g, ok := batch.completedSignal(key); ok {
			wakes = append(wakes, g)
		}
	}
	w.mu.Unlock()
	for _, g := range wakes {
		s.signal(g)
	}
}

func agentSendNeedsYou(sess *proto.Session) bool {
	return sess.Status == proto.StatusBlocked || sess.State == proto.StateNeedsYou || sess.PendingInteractions > 0
}

func (t *agentSendWaitTarget) reconcile(sess *proto.Session, now time.Time) bool {
	if sess != nil && sess.Status == proto.StatusWorking {
		t.sawWorking = true
		return false
	}
	if sess != nil && agentSendNeedsYou(sess) {
		t.settle("needs_you", now)
		return true
	}
	if sess == nil || sess.Status == proto.StatusOffline {
		if now.Sub(t.sentAt) < agentSendOfflineGrace {
			return false
		}
		t.settle("offline", now)
		return true
	}
	if !t.sawWorking && sess.Rev <= t.baselineRev && !sess.UpdatedAt.After(t.baselineUpdatedAt) {
		return false // an unchanged idle row can still be the one from before the send
	}
	switch sess.Status {
	case proto.StatusDone, proto.StatusIdle:
		t.settle(agentSendTurnOutcome(*sess), now)
	case proto.StatusInterrupted:
		t.settle("interrupted", now)
	}
	return t.settled
}

func (s *Service) reconcileAgentSendReplyWaits(machine string, list []proto.Session, now time.Time) {
	w := &s.tasks.agentSendWaits
	var wakes []superviseSignal
	var listed map[string]*proto.Session
	w.mu.Lock()
	w.prune(now)
	for key, batch := range w.batches {
		settled := false
		for ref, target := range batch.targets {
			if ref.MachineID != machine || target.settled || now.Before(target.sentAt) {
				continue
			}
			if listed == nil {
				listed = make(map[string]*proto.Session, len(list))
				for i := range list {
					if !list[i].IsDeleted() {
						listed[list[i].SessionID] = &list[i]
					}
				}
			}
			if target.reconcile(listed[ref.SessionID], now) {
				settled = true
			}
		}
		if settled {
			if g, ok := batch.completedSignal(key); ok {
				wakes = append(wakes, g)
			}
		}
	}
	w.mu.Unlock()
	for _, g := range wakes {
		s.signal(g)
	}
}

// sweepAgentSendReplyWaits reuses cached rows: the node sends no new event for an unchanged inventory, even after
// an offline target has passed its grace period or a fast turn has ended before its send registered.
func (s *Service) sweepAgentSendReplyWaits(now time.Time) {
	if s.devs == nil {
		return
	}
	w := &s.tasks.agentSendWaits
	w.mu.Lock()
	machines := map[string]bool{}
	for _, batch := range w.batches {
		for ref, target := range batch.targets {
			if !target.settled {
				machines[ref.MachineID] = true
			}
		}
	}
	w.mu.Unlock()
	for machine := range machines {
		if !s.devs.ConnectedAt(machine).IsZero() {
			if list, ok := s.devs.Sessions(machine); ok {
				s.reconcileAgentSendReplyWaits(machine, list, now)
			}
		}
	}
}

func (w *agentSendWaitTracker) prune(now time.Time) {
	for key, batch := range w.batches {
		if now.Sub(batch.lastSentAt) >= agentSendWaitTTL {
			delete(w.batches, key)
		}
	}
}

func (s *Service) pruneExpiredAgentSendWaits(now time.Time) {
	w := &s.tasks.agentSendWaits
	w.mu.Lock()
	w.prune(now)
	w.mu.Unlock()
}

// The generation check covers an observation or digest retry racing with a later send's retraction.
func (s *Service) agentSendReplyWakeCurrent(g superviseSignal) bool {
	if g.Kind != sigAgentSendReplies {
		return true
	}
	w := &s.tasks.agentSendWaits
	w.mu.Lock()
	defer w.mu.Unlock()
	if batch := w.batches[agentSendWaitKey{Supervisor: g.To, TodoID: g.Todo}]; batch != nil {
		return batch.wakeKey != "" && batch.wakeKey == g.Key
	}
	return !g.agentSendTracked // a wake restored from durable pending has no in-memory tracker
}

func (s *Service) retireAgentSendReplyWakes(list []superviseSignal) {
	w := &s.tasks.agentSendWaits
	for _, g := range list {
		if g.Kind != sigAgentSendReplies {
			continue
		}
		key := agentSendWaitKey{Supervisor: g.To, TodoID: g.Todo}
		w.mu.Lock()
		if batch := w.batches[key]; batch != nil && batch.wakeKey == g.Key {
			delete(w.batches, key)
		}
		w.mu.Unlock()
	}
}
