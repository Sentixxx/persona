package assistant

import (
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const reportedBlockRecheck = time.Hour

// taskRuntimeBlock is saved with the task runtime so a restart keeps its deadline.
type taskRuntimeBlock struct {
	Agent   SessionRef `json:"agent"`
	Reason  string     `json:"reason"`
	Target  string     `json:"target,omitempty"`
	Since   time.Time  `json:"since"`
	Due     time.Time  `json:"due,omitzero"`
	Recheck bool       `json:"recheck,omitempty"` // unsupported target, subject to the default timeout
}

func sameRuntimeBlock(a, b *taskRuntimeBlock) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.sameWait(*b) && a.Reason == b.Reason && a.Since.Equal(b.Since) && a.Due.Equal(b.Due)
}

func (b taskRuntimeBlock) sameWait(other taskRuntimeBlock) bool {
	return b.Agent == other.Agent && b.Target == other.Target && b.Recheck == other.Recheck
}

func fillReportedWaitTime(w *assistantwire.TaskWaitState) {
	if w != nil && w.Until.IsZero() && (w.WaitingOn == assistantwire.WaitDate || w.Target.Kind == assistantwire.WaitTargetTime) {
		if at, err := time.Parse(time.RFC3339, strings.TrimSpace(w.Target.Ref)); err == nil {
			w.Until = at.UTC()
		}
	}
}

func newTaskRuntimeBlock(t Todo, a SessionRef, w *assistantwire.TaskWaitState, pr, reason string, now time.Time) (*taskRuntimeBlock, bool) {
	b := &taskRuntimeBlock{Agent: a, Reason: clip(oneLine(reason), 200), Since: now.UTC(), Due: now.Add(reportedBlockRecheck).UTC()}
	if w == nil {
		return b, true
	}
	b.Target, b.Reason = w.Target.Ref, clip(oneLine(w.Reason), 200)
	if !w.Until.IsZero() {
		b.Due = w.Until
		return b, false
	}
	if w.WaitingOn == assistantwire.WaitUser {
		b.Due = time.Time{}
		return b, true
	}
	ref, checksTab := runtimeWaitPR(w.Target.Ref)
	if w.WaitingOn == assistantwire.WaitExternal && (runtimeWaitSource(t, w) != "" || sameReplyPR(pr, ref)) {
		if !checksTab {
			b.Due = time.Time{}
		}
		return b, false
	}
	b.Recheck = true
	return b, true // A named check or lock alone is still not a subscription.
}

func (t Todo) currentRuntimeBlock() *taskRuntimeBlock {
	b := t.runtimeBlock
	if b == nil || t.DoneAt != nil || t.runtimeObservedWait || t.ReopenedAt != nil && b.Since.Before(*t.ReopenedAt) {
		return nil
	}
	if linked := taskRepositoryAgentLinkedAt(t, b.Agent.MachineID, b.Agent.SessionID); linked.IsZero() || linked.After(b.Since) {
		return nil
	}
	if b.Target != "" && (t.Phase != assistantwire.TaskPhaseWaiting || t.WaitState == nil || t.WaitState.Target.Ref != b.Target) {
		return nil
	}
	return b
}

func (t Todo) stoppedRuntimeBlock(agents []proto.Session) *taskRuntimeBlock {
	b := t.currentRuntimeBlock()
	if b != nil {
		for _, c := range currentTaskAgents(agents, supersededAgents(t, agents)) {
			if c.MachineID == b.Agent.MachineID && c.SessionID == b.Agent.SessionID && c.State != proto.StateWorking &&
				!c.Starting && !c.AwaitsReply && len(c.Queued) == 0 && taskAgentSettledIn(t, agents, c) {
				return b
			}
		}
	}
	return nil
}

func (b taskRuntimeBlock) stalledSignal(t Todo, now time.Time) superviseSignal {
	return superviseSignal{Todo: t.ID, Kind: sigStalled, Report: upReportBlocked, Machine: b.Agent.MachineID,
		Session: b.Agent.SessionID, Key: b.key(), Detail: b.Reason, Minutes: int(now.Sub(b.Since).Minutes())}
}

func (b taskRuntimeBlock) key() string {
	return b.Agent.SessionID + "@blocked:" + b.Since.UTC().Format(time.RFC3339Nano) + ":" + b.Due.UTC().Format(time.RFC3339Nano)
}

func (b taskRuntimeBlock) health(now time.Time) string {
	return fmt.Sprintf("blocked, waiting for %s, since %s", b.Reason, b.Since.In(now.Location()).Format("15:04"))
}

func (g superviseSignal) reportedBlock() bool {
	return g.Kind == sigStalled && g.Report == upReportBlocked
}
