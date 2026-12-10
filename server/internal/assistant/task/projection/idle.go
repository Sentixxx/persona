package projection

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/usagelimit"
	"github.com/nwverse/persona/server/internal/proto"
)

// Bound is a governed node and its current runtime observation. A nil node is
// the compatibility input for a manager running without persistent bindings.
type Bound struct {
	node      *proto.SessionTreeNode
	session   proto.Session
	listed    bool
	connected time.Time
}

func Observe(node *proto.SessionTreeNode, session proto.Session, listed bool, connected time.Time) Bound {
	if node != nil {
		session.MachineID = cmp.Or(node.RuntimeMachine.String(), node.MachineID)
		session.SessionID = cmp.Or(node.ResumeHandle, node.SessionID)
	}
	return Bound{node: node, session: session, listed: listed, connected: connected}
}

// BoundNodes adds task/launch receipts to the bound runtime observations.
type BoundNodes struct {
	nodes   []Bound
	since   time.Time
	someday *time.Time
	failure string
	queued  time.Time
}

func Bindings(nodes []Bound, since time.Time) BoundNodes {
	return BoundNodes{nodes: nodes, since: since}
}
func (b BoundNodes) WithLaunch(someday *time.Time, failure string, queued time.Time) BoundNodes {
	b.someday, b.failure, b.queued = someday, failure, queued
	return b
}

// IdleOf is pure. Priority: someday, start_failed, queued, computer_offline,
// stopped, finished, stopped_since, not_started. Intentional waits and any live
// worker veto idle; a nonterminal hibernated node is resumable, even offline.
// Terminal tree state wins over stale runtime listings and hibernation flags.
func IdleOf(boundNodes BoundNodes, machines map[string]bool, now time.Time) (reason string, since time.Time, idle bool) {
	if boundNodes.someday != nil && boundNodes.someday.After(now) {
		return "someday", boundNodes.since, false
	}
	rank := map[string]int{"start_failed": 1, "queued": 2, "computer_offline": 3, "stopped": 4, "finished": 5, "stopped_since": 6, "not_started": 7}
	choose := func(why string, at time.Time) {
		if at.IsZero() {
			at = now
		}
		if reason == "" || rank[why] < rank[reason] || why == reason && at.After(since) {
			reason, since = why, at
		}
	}
	for _, b := range boundNodes.nodes {
		why, at := idleNode(b, machines, now)
		if why == "" {
			return "", time.Time{}, false
		}
		choose(why, at)
	}
	if boundNodes.failure != "" {
		choose("start_failed", boundNodes.since)
	}
	if !boundNodes.queued.IsZero() {
		choose("queued", boundNodes.queued)
	}
	if reason == "" {
		choose("not_started", boundNodes.since)
	}
	return reason, since, true
}

func idleNode(b Bound, machines map[string]bool, now time.Time) (string, time.Time) {
	c := b.session
	if n := b.node; n != nil {
		switch n.State {
		case proto.SessionTreeStateFailed, proto.SessionTreeStateError:
			return "start_failed", n.UpdatedAt
		}
		if Resumable(*n) {
			return "", time.Time{}
		}
	}
	if !machines[c.MachineID] {
		return "computer_offline", now
	}
	if n := b.node; n != nil {
		switch n.State {
		case proto.SessionTreeStateArchived, proto.SessionTreeStateCanceled:
			return "stopped", n.UpdatedAt
		case proto.SessionTreeStateCompleted:
			return "finished", n.UpdatedAt
		}
	}
	if !b.connected.IsZero() && now.Sub(b.connected) < 2*time.Minute {
		return "", time.Time{}
	}
	if !b.listed {
		return "stopped_since", c.UpdatedAt
	}
	if c.Assistant || c.Starting || !Closed(c) || c.State == proto.StateNeedsYou || c.PendingInteractions > 0 || len(c.Queued) > 0 ||
		c.Work != nil && (c.Work.Phase == proto.WorkBlocked || c.Work.WakeAt != nil) || usagelimit.Waiting(c, now) {
		return "", time.Time{}
	}
	if c.TurnError != "" && !proto.SilentTurnKind(c.TurnErrorKind) {
		return "start_failed", c.UpdatedAt
	}
	if c.Status == proto.StatusInterrupted {
		return "stopped", c.UpdatedAt
	}
	if c.Work != nil && c.Work.Phase == proto.WorkDone {
		return "finished", c.UpdatedAt
	}
	return "stopped_since", c.UpdatedAt
}

// Closed retains the existing orphan predicate, including read-only stopped
// hosts. A live pane or an unsupported status is not evidence of closure.
func Closed(c proto.Session) bool {
	closed := c.PaneID == "" && c.Host == "" && !c.Starting && c.Status != proto.StatusWorking && c.Status != proto.StatusBlocked && c.State != proto.StateWorking && (c.SourceKind == "" || c.Status == proto.StatusOffline)
	return closed || c.PaneID == "" && !c.Starting && (c.Status == proto.StatusInterrupted || c.Status == proto.StatusOffline) && c.Capabilities != nil && c.Capabilities.Read && c.Capabilities.Terminal && !c.Capabilities.Send
}

// OrphanReason preserves the deployed wire vocabulary and signal kind.
func OrphanReason(reason string) string {
	switch reason {
	case "start_failed":
		return "error"
	case "queued":
		return "queued"
	case "computer_offline":
		return "offline"
	case "stopped", "finished", "stopped_since", "not_started":
		return "closed"
	}
	return ""
}

// Resumable tree work must not be mistaken for a missing live runtime.
func Resumable(n proto.SessionTreeNode) bool {
	return !n.State.Terminal() && (n.Hibernated || n.Hibernating || n.State == proto.SessionTreeStateRetrying || n.State == proto.SessionTreeStateInReview || n.State == proto.SessionTreeStateNeedsYou)
}

// IdleStretch keeps the existing reason-independent signal identity. Changes of
// explanation alone do not produce another signal; new work/bindings do.
func IdleStretch(boundNodes BoundNodes) string {
	ids := make([]string, 0, len(boundNodes.nodes))
	var moved time.Time
	for _, b := range boundNodes.nodes {
		ids = append(ids, b.session.MachineID+"/"+b.session.SessionID)
		if b.listed && b.session.UpdatedAt.After(moved) {
			moved = b.session.UpdatedAt
		}
	}
	slices.Sort(ids)
	return "orphaned:" + strings.Join(ids, ",") + "@" + moved.UTC().Format(time.RFC3339)
}

// Failure carries the current runtime error, or the durable launch failure when
// its terminal runtime is no longer listed. Callers retain their display limit.
func Failure(b Bound) string {
	if b.session.TurnError != "" {
		return b.session.TurnError
	}
	if b.node != nil {
		return b.node.LastError
	}
	return ""
}
