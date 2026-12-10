package treeretry

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	retrySignalOwner    nodegraphwire.LeaseOwner = "treeretry"
	retrySignalLeaseTTL                          = 60 * time.Second
	retrySignalBatch                             = 8
)

type retrySignalPayload struct {
	MachineID   string `json:"machine_id"`
	SessionID   string `json:"session_id"`
	RetryAnchor string `json:"retry_anchor,omitempty"`
	RetryCount  int    `json:"retry_count,omitempty"`
}

// Host is the narrow capability set treeretry takes from the assistant Service.
type Host interface {
	platform.Base

	Graph() nodegraph.Port

	PhysicalAliases(machine string) []string
	IsMainRootSession(ctx context.Context, machine, session string) bool
	LiveSession(ctx context.Context, machine, sid string) (proto.Session, bool)
	LatestTurnError(sess proto.Session) (errText, errKind, errCode string)
	RuntimeConfig(ctx context.Context) proto.SessionTreeRuntimeConfig
	LifecycleCapable(ctx context.Context, machine string) bool
	RefusedWith(err error, code string) bool
	WithLifecycle(fn func() error) error
	PublishReport(ctx context.Context, child proto.SessionTreeNode, ev proto.SessionTreeEvent)
	BroadcastChanged(ctx context.Context)
}

// Component handles error transitions and bounded retry dispatch for session tree nodes.
type Component struct {
	host Host
}

// New constructs a treeretry Component backed by host. A nil host is a defect.
func New(host Host) *Component {
	if host == nil {
		defect.Raise("treeretry.New", "the host is nil")
	}
	return &Component{host: host}
}

// Module registers treeretry's GraphSubscriber through kernel/seam.
type Module struct {
	comp *Component
}

// NewModule wraps comp as a seam.Module. A nil comp is a defect.
func NewModule(comp *Component) Module {
	if comp == nil {
		defect.Raise("treeretry.NewModule", "the component is nil")
	}
	return Module{comp: comp}
}

// Name is the treeretry module's name in the kernel.
func (Module) Name() seam.ModuleName { return seam.NewModuleName("treeretry") }

// Register adds treeretry's GraphSubscriber through k.
func (m Module) Register(k seam.Kernel) {
	if m.comp == nil {
		defect.Raise("treeretry.Module.Register", "a Module comes from NewModule")
	}
	k.GraphSubscriber(retrySubscriber{comp: m.comp})
}

// ObserveTurnSettled inspects a settled turn for structured errors or clean-turn retry recovery.
func (c *Component) ObserveTurnSettled(ctx context.Context, machine, sid string) {
	g := c.host.Graph()
	if g == nil {
		return
	}
	node, _, isRoot, err := c.findNodeWithGraph(ctx, g, machine, sid)
	if err != nil || node == nil || node.Observed || node.State.Terminal() || node.Hibernated || node.Hibernating {
		return
	}
	if node.Depth == 0 && c.host.IsMainRootSession(ctx, node.MachineID, node.SessionID) {
		return
	}
	sess, ok := c.host.LiveSession(ctx, machine, sid)
	if !ok || sess.Status == proto.StatusWorking || sess.Starting {
		return
	}
	now := nowOf(g)
	k, hasKernel := nodegraph.AsKernel(g)
	turnErr, turnKind, turnCode := c.host.LatestTurnError(sess)
	if strings.TrimSpace(turnErr) != "" || strings.TrimSpace(turnKind) != "" || strings.TrimSpace(turnCode) != "" {
		anchor := sessiontree.RetryAnchor(sess, turnErr, turnKind, turnCode)
		cfg := c.host.RuntimeConfig(ctx)
		dec := sessiontree.NextErrorTransition(*node, anchor, turnErr, turnKind, turnCode, cfg, now)
		if dec.NoOp {
			return
		}
		st := dec.NextState
		if sessiontree.IsProjectSessionID(node.SessionID) && st.Terminal() {
			st = proto.SessionTreeStateActive
		}
		lastErr := textfmt.Clip(textfmt.OneLine(turnErr), 300)
		lastKind := cmp.Or(turnKind, string(dec.Class))
		var ev *proto.SessionTreeEvent
		var updated proto.SessionTreeNode

		if hasKernel {
			cur, curGN, curRoot, gerr := c.findNodeWithGraph(ctx, k, node.MachineID, node.SessionID)
			if gerr != nil || cur == nil {
				c.host.Logf("session_tree error transition %s: %v", node.EntityRef(), cmp.Or(gerr, sessiontree.ErrNodeNotFound))
				return
			}
			if verr := sessiontree.CheckRuntimeVersion(*cur, node.UpdatedAt); verr != nil {
				c.host.Logf("session_tree error transition %s: %v", node.EntityRef(), verr)
				return
			}
			next := *cur
			next.State = st
			next.RetryCount = dec.RetryCount
			next.RetryAfter = dec.RetryAfter
			next.RetryAnchor = dec.RetryAnchor
			next.LastError = lastErr
			next.LastErrorKind = lastKind
			if dec.EmitParentEvent {
				next.FinalFailureNotified = true
				if cur.ParentSessionID != "" {
					made := makeTreeEvent(proto.SessionTreeEvent{
						Kind: proto.SessionTreeEventErrorFinal, RootRef: cur.RootEntityRef(), ParentRef: cur.ParentEntityRef(), NodeRef: cur.EntityRef(),
						Text: lastErr, Suggestion: dec.Suggestion, CreatedAt: now,
					}, now)
					ev = &made
				}
			}
			next.UpdatedAt = now
			nodeID := nodegraphwire.SessionNodeID(next.MachineID, next.SessionID)
			lease, lerr := findLeaseEdge(ctx, k, nodeID)
			if lerr != nil {
				c.host.Logf("session_tree error transition %s: %v", node.EntityRef(), lerr)
				return
			}
			req := nodegraphwire.CommitRequest{
				CheckNodes: []nodegraphwire.NodeCheck{{
					ID:               nodeID,
					MustExist:        true,
					ExpectedRevision: revPtr(curGN.Revision),
				}},
				PutNodes: []nodegraphwire.Node{nodegraph.GraphNodeFromSessionTreeNode(next, curRoot)},
			}
			if next.State == proto.SessionTreeStateRetrying && !next.RetryAfter.IsZero() {
				if lease == nil {
					created := newLeaseEdge(nodeID, sessiontree.RuntimeMachine(next))
					lease = &created
					req.PutEdges = append(req.PutEdges, created)
				} else {
					req.CheckEdges = append(req.CheckEdges, nodegraphwire.EdgeCheck{
						ID:            lease.ID,
						MustExist:     true,
						ExpectedEpoch: epochPtr(lease.Epoch),
					})
				}
				req.Signals = []nodegraphwire.Signal{buildRetryDueSignal(next, next.RetryAfter, lease, 0, max(cfg.MaxRetries, 1), lastErr)}
			}
			if ev != nil {
				req.Events = []nodegraphwire.Event{{
					Kind:      nodegraphwire.TreeEventRecorded,
					NodeID:    nodeID,
					Timestamp: now,
					Payload:   nodegraph.MarshalSessionTreeEventPayload(*ev),
				}}
			}
			if _, cerr := k.Commit(ctx, req); cerr != nil {
				c.host.Logf("session_tree error transition %s: %v", node.EntityRef(), cerr)
				return
			}
			updated = next
			if ev != nil {
				c.host.PublishReport(ctx, updated, *ev)
			}
			c.host.BroadcastChanged(ctx)
			return
		}

		perr := c.host.WithLifecycle(func() error {
			cur, _, gerr := c.findNode(ctx, g, node.MachineID, node.SessionID)
			if gerr != nil || cur == nil {
				return cmp.Or(gerr, sessiontree.ErrNodeNotFound)
			}
			if err := sessiontree.CheckRuntimeVersion(*cur, node.UpdatedAt); err != nil {
				return err
			}
			next := *cur
			next.State = st
			next.RetryCount = dec.RetryCount
			next.RetryAfter = dec.RetryAfter
			next.RetryAnchor = dec.RetryAnchor
			next.LastError = lastErr
			next.LastErrorKind = lastKind
			if dec.EmitParentEvent {
				next.FinalFailureNotified = true
				if cur.ParentSessionID != "" {
					made := makeTreeEvent(proto.SessionTreeEvent{
						Kind: proto.SessionTreeEventErrorFinal, RootRef: cur.RootEntityRef(), ParentRef: cur.ParentEntityRef(), NodeRef: cur.EntityRef(),
						Text: lastErr, Suggestion: dec.Suggestion, CreatedAt: now,
					}, now)
					ev = &made
				}
			}
			next.UpdatedAt = now
			if _, uerr := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(next, isRoot)); uerr != nil {
				return uerr
			}
			updated = next
			return nil
		})
		if perr != nil {
			c.host.Logf("session_tree error transition %s: %v", node.EntityRef(), perr)
			return
		}
		if ev != nil {
			g.Emit(ctx, nodegraphwire.Event{
				Kind:    nodegraphwire.TreeEventRecorded,
				NodeID:  nodegraphwire.SessionNodeID(updated.MachineID, updated.SessionID),
				Payload: nodegraph.MarshalSessionTreeEventPayload(*ev),
			})
			c.host.PublishReport(ctx, updated, *ev)
		}
		c.host.BroadcastChanged(ctx)
		return
	}

	if node.State == proto.SessionTreeStateRetrying || node.RetryCount > 0 || node.LastError != "" {
		if hasKernel {
			cur, curGN, curRoot, gerr := c.findNodeWithGraph(ctx, k, node.MachineID, node.SessionID)
			if gerr != nil || cur == nil || sessiontree.CheckRuntimeVersion(*cur, node.UpdatedAt) != nil {
				return
			}
			next := *cur
			next.RetryCount = 0
			next.RetryAfter = time.Time{}
			next.LastError = ""
			next.LastErrorKind = ""
			if next.State == proto.SessionTreeStateRetrying && (next.Depth <= 0 || next.Workspace.Mode != proto.WorkspaceModeIsolatedWorktree || strings.TrimSpace(next.Workspace.Path) == "") {
				next.State = proto.SessionTreeStateActive
			}
			next.UpdatedAt = now
			nodeID := nodegraphwire.SessionNodeID(next.MachineID, next.SessionID)
			req := nodegraphwire.CommitRequest{
				CheckNodes: []nodegraphwire.NodeCheck{{
					ID:               nodeID,
					MustExist:        true,
					ExpectedRevision: revPtr(curGN.Revision),
				}},
				PutNodes: []nodegraphwire.Node{nodegraph.GraphNodeFromSessionTreeNode(next, curRoot)},
			}
			if _, cerr := k.Commit(ctx, req); cerr == nil {
				c.host.BroadcastChanged(ctx)
			}
			return
		}
		err := c.host.WithLifecycle(func() error {
			cur, _, gerr := c.findNode(ctx, g, node.MachineID, node.SessionID)
			if gerr != nil || cur == nil {
				return gerr
			}
			if err := sessiontree.CheckRuntimeVersion(*cur, node.UpdatedAt); err != nil {
				return err
			}
			next := *cur
			next.RetryCount = 0
			next.RetryAfter = time.Time{}
			next.LastError = ""
			next.LastErrorKind = ""
			if next.State == proto.SessionTreeStateRetrying && (next.Depth <= 0 || next.Workspace.Mode != proto.WorkspaceModeIsolatedWorktree || strings.TrimSpace(next.Workspace.Path) == "") {
				next.State = proto.SessionTreeStateActive
			}
			next.UpdatedAt = now
			_, uerr := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(next, isRoot))
			return uerr
		})
		if err == nil {
			c.host.BroadcastChanged(ctx)
		}
	}
}

// RunPass dispatches due bounded retries for nodes in state='retrying'.
func (c *Component) RunPass(ctx context.Context, now time.Time) int {
	g := c.host.Graph()
	if g == nil {
		return 0
	}
	if now.IsZero() {
		now = nowOf(g)
	}
	cfg := c.host.RuntimeConfig(ctx)
	if k, ok := nodegraph.AsKernel(g); ok {
		return c.runPassKernel(ctx, k, now, cfg)
	}
	gnodes, err := g.ListNodes(ctx, nodegraphwire.NodeFilter{})
	if err != nil {
		return 0
	}
	retried := 0
	for _, gn := range gnodes {
		n, ok := nodegraph.SessionTreeNodeFromGraphNode(gn)
		if !ok {
			continue
		}
		if n.State != proto.SessionTreeStateRetrying || n.Hibernated || n.Hibernating || now.Before(n.RetryAfter) {
			continue
		}
		if n.RetryAfter.IsZero() && now.Sub(n.UpdatedAt) <= 30*time.Second {
			continue
		}
		if c.DispatchRetry(ctx, n, cfg.MaxRetries) {
			retried++
		}
	}
	return retried
}

func (c *Component) runPassKernel(ctx context.Context, k nodegraph.Kernel, now time.Time, cfg proto.SessionTreeRuntimeConfig) int {
	retried := 0
	handled := make(map[nodegraphwire.NodeID]bool)

	for range retrySignalBatch {
		deliveries, err := k.ClaimDue(ctx, []nodegraphwire.SignalKind{nodegraphwire.SignalRetryDue}, retrySignalOwner, 1, retrySignalLeaseTTL)
		if err != nil || len(deliveries) == 0 {
			break
		}
		del := deliveries[0]
		handled[del.Signal.Dst] = true
		if c.dispatchRetryKernel(ctx, k, del.Signal.Dst, cfg.MaxRetries, &del, nil) {
			retried++
		}
	}

	gnodes, err := k.ListNodes(ctx, nodegraphwire.NodeFilter{})
	if err != nil {
		return retried
	}
	for _, gn := range gnodes {
		if handled[gn.ID] {
			continue
		}
		n, ok := nodegraph.SessionTreeNodeFromGraphNode(gn)
		if !ok {
			continue
		}
		if n.State != proto.SessionTreeStateRetrying || n.Hibernated || n.Hibernating || now.Before(n.RetryAfter) {
			continue
		}
		if n.RetryAfter.IsZero() && now.Sub(n.UpdatedAt) <= 30*time.Second {
			continue
		}
		if hasActiveRetrySignal(ctx, k, gn.ID, now) {
			continue
		}
		if c.dispatchRetryKernel(ctx, k, gn.ID, cfg.MaxRetries, nil, &n.UpdatedAt) {
			retried++
		}
	}
	return retried
}

// DispatchRetry claims and sends one retry attempt for n, respecting MaxRetries and agent_busy backoff.
func (c *Component) DispatchRetry(ctx context.Context, n proto.SessionTreeNode, limit int) bool {
	g := c.host.Graph()
	if g == nil {
		return false
	}
	if k, ok := nodegraph.AsKernel(g); ok {
		return c.dispatchRetryKernel(ctx, k, nodegraphwire.SessionNodeID(n.MachineID, n.SessionID), limit, nil, &n.UpdatedAt)
	}
	var publish func()
	ok := false
	_ = c.host.WithLifecycle(func() error {
		gn, gerr := g.GetNode(ctx, nodegraphwire.SessionNodeID(n.MachineID, n.SessionID))
		if gerr != nil || gn == nil {
			return gerr
		}
		cur, valid := nodegraph.SessionTreeNodeFromGraphNode(*gn)
		if !valid || sessiontree.CheckRuntimeVersion(cur, n.UpdatedAt) != nil {
			return sessiontree.ErrInvalidState
		}
		isRoot := gn.Labels["role"] == "project_root"
		runtimeMachine := sessiontree.RuntimeMachine(n)
		terminal := n.RetryAfter.IsZero() || n.RetryCount < 1 || n.RetryCount > limit
		if !terminal && !c.host.LifecycleCapable(ctx, runtimeMachine) {
			return nil
		}
		claim := cur
		claim.RetryAfter = time.Time{}
		claim.UpdatedAt = nowOf(g)
		if _, uerr := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(claim, isRoot)); uerr != nil {
			return uerr
		}

		nextState := proto.SessionTreeStateActive
		var failure string
		var deferUntil *time.Time
		if terminal {
			failure = claim.LastError
			if failure == "" {
				failure = string(proto.SessionTreeStateError)
			}
		} else {
			sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			opID := sessiontree.OperationID("retry", n.MachineID, n.SessionID, n.RetryAnchor, strconv.Itoa(n.RetryCount))
			err := c.host.Call(sctx, runtimeMachine, assistantwire.DeviceSessionTreeIdleSend, map[string]any{
				"session_id":    cmp.Or(n.ResumeHandle, n.SessionID),
				"text":          "Previous turn hit a transient error. Please retry and continue from where you left off.",
				"client_msg_id": opID,
			}, nil)
			cancel()
			if err != nil {
				if c.host.RefusedWith(err, "agent_busy") {
					retryAt := nowOf(g).Add(c.retryBackoffDelay(ctx))
					nextState = proto.SessionTreeStateRetrying
					deferUntil = &retryAt
				} else {
					failure = textfmt.Clip(textfmt.OneLine(err.Error()), 300)
				}
			}
		}

		updated := claim
		updated.State = nextState
		if deferUntil != nil {
			updated.RetryAfter = *deferUntil
		} else {
			updated.RetryAfter = time.Time{}
		}
		var ev *proto.SessionTreeEvent
		now := nowOf(g)
		if failure != "" {
			nextState = proto.SessionTreeStateError
			if sessiontree.IsProjectSessionID(n.SessionID) {
				nextState = proto.SessionTreeStateActive
			}
			updated.State = nextState
			updated.LastError = failure
			updated.FinalFailureNotified = true
			if !n.FinalFailureNotified && n.ParentSessionID != "" {
				made := makeTreeEvent(proto.SessionTreeEvent{
					Kind: proto.SessionTreeEventErrorFinal, RootRef: n.RootEntityRef(), ParentRef: n.ParentEntityRef(), NodeRef: n.EntityRef(), Text: failure,
				}, now)
				ev = &made
			}
		}
		updated.UpdatedAt = now
		keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, uerr := g.UpsertNode(keep, nodegraph.GraphNodeFromSessionTreeNode(updated, isRoot)); uerr != nil {
			return uerr
		}
		publish = func() {
			bctx := context.WithoutCancel(ctx)
			if ev != nil {
				g.Emit(bctx, nodegraphwire.Event{
					Kind:    nodegraphwire.TreeEventRecorded,
					NodeID:  nodegraphwire.SessionNodeID(updated.MachineID, updated.SessionID),
					Payload: nodegraph.MarshalSessionTreeEventPayload(*ev),
				})
				c.host.PublishReport(bctx, updated, *ev)
			}
			c.host.BroadcastChanged(bctx)
		}
		ok = failure == "" && deferUntil == nil
		return nil
	})
	if publish != nil {
		publish()
	}
	return ok
}

// dispatchRetryKernel executes a two-phase Claim Commit -> lock-free RPC -> Settle Commit
// with ConnLease Epoch fencing and SignalRetryDue outbox scheduling.
func (c *Component) dispatchRetryKernel(
	ctx context.Context,
	k nodegraph.Kernel,
	nodeID nodegraphwire.NodeID,
	limit int,
	delivery *nodegraphwire.Delivery,
	expectedUpdatedAt *time.Time,
) bool {
	gn, gerr := k.GetNode(ctx, nodeID)
	if gerr != nil || gn == nil {
		if delivery != nil && gerr == nil {
			_ = k.Discard(ctx, delivery.Claim, nodegraphwire.SignalCancelled, "node not found")
		}
		return false
	}
	cur, valid := nodegraph.SessionTreeNodeFromGraphNode(*gn)
	if !valid || cur.State != proto.SessionTreeStateRetrying || cur.Hibernated || cur.Hibernating || cur.State.Terminal() {
		if delivery != nil {
			_ = k.Discard(ctx, delivery.Claim, nodegraphwire.SignalCancelled, "node no longer retrying")
		}
		return false
	}
	if expectedUpdatedAt != nil && sessiontree.CheckRuntimeVersion(cur, *expectedUpdatedAt) != nil {
		return false
	}
	lease, lerr := findLeaseEdge(ctx, k, nodeID)
	if lerr != nil {
		if delivery != nil {
			_ = k.RetryAfter(ctx, delivery.Claim, 5*time.Second, lerr.Error())
		}
		return false
	}
	if delivery != nil && (delivery.Signal.LeaseEdge != "" || delivery.Signal.Epoch > 0) {
		if lease == nil || (delivery.Signal.LeaseEdge != "" && lease.ID != delivery.Signal.LeaseEdge) || int64(delivery.Signal.Epoch) != lease.Epoch {
			_ = k.Discard(ctx, delivery.Claim, nodegraphwire.SignalFenced, "lease epoch fenced")
			return false
		}
	}

	isRoot := gn.Labels["role"] == "project_root"
	runtimeMachine := sessiontree.RuntimeMachine(cur)
	terminal := cur.RetryCount < 1 || cur.RetryCount > limit || (delivery == nil && cur.RetryAfter.IsZero())
	if !terminal && !c.host.LifecycleCapable(ctx, runtimeMachine) {
		if delivery != nil {
			_ = k.RetryAfter(ctx, delivery.Claim, c.retryBackoffDelay(ctx), "machine not lifecycle capable")
		}
		return false
	}

	// Phase 1: Claim Commit (no RPC inside Commit or WithLifecycle).
	claimTime := nowOf(k)
	claim := cur
	claim.RetryAfter = time.Time{}
	claim.UpdatedAt = claimTime
	claimReq := nodegraphwire.CommitRequest{
		CheckNodes: []nodegraphwire.NodeCheck{{
			ID:               nodeID,
			MustExist:        true,
			ExpectedRevision: revPtr(gn.Revision),
		}},
		PutNodes: []nodegraphwire.Node{nodegraph.GraphNodeFromSessionTreeNode(claim, isRoot)},
	}
	if lease != nil {
		claimReq.CheckEdges = []nodegraphwire.EdgeCheck{{
			ID:            lease.ID,
			MustExist:     true,
			ExpectedEpoch: epochPtr(lease.Epoch),
		}}
	}
	claimReceipt, cerr := k.Commit(ctx, claimReq)
	if cerr != nil {
		if delivery != nil {
			if errors.Is(cerr, nodegraph.ErrFenced) {
				_ = k.Discard(ctx, delivery.Claim, nodegraphwire.SignalFenced, cerr.Error())
			} else {
				_ = k.RetryAfter(ctx, delivery.Claim, 5*time.Second, cerr.Error())
			}
		}
		return false
	}
	claimedRev := committedNodeRev(claimReceipt, nodeID, gn.Revision+1)

	// Phase 2: Send retry RPC completely outside locks and transactions.
	nextState := proto.SessionTreeStateActive
	var failure string
	var deferUntil *time.Time
	if terminal {
		failure = claim.LastError
		if failure == "" {
			failure = string(proto.SessionTreeStateError)
		}
	} else {
		sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		opID := sessiontree.OperationID("retry", cur.MachineID, cur.SessionID, cur.RetryAnchor, strconv.Itoa(cur.RetryCount))
		err := c.host.Call(sctx, runtimeMachine, assistantwire.DeviceSessionTreeIdleSend, map[string]any{
			"session_id":    cmp.Or(cur.ResumeHandle, cur.SessionID),
			"text":          "Previous turn hit a transient error. Please retry and continue from where you left off.",
			"client_msg_id": opID,
		}, nil)
		cancel()
		if err != nil {
			if c.host.RefusedWith(err, "agent_busy") {
				retryAt := nowOf(k).Add(c.retryBackoffDelay(ctx))
				nextState = proto.SessionTreeStateRetrying
				deferUntil = &retryAt
			} else {
				failure = textfmt.Clip(textfmt.OneLine(err.Error()), 300)
			}
		}
	}

	// Phase 3: Settle Commit atomically with optimistic node revision + lease epoch checks.
	settleTime := nowOf(k)
	updated := claim
	updated.State = nextState
	if deferUntil != nil {
		updated.RetryAfter = *deferUntil
	} else {
		updated.RetryAfter = time.Time{}
	}
	var ev *proto.SessionTreeEvent
	if failure != "" {
		nextState = proto.SessionTreeStateError
		if sessiontree.IsProjectSessionID(cur.SessionID) {
			nextState = proto.SessionTreeStateActive
		}
		updated.State = nextState
		updated.LastError = failure
		updated.FinalFailureNotified = true
		if !cur.FinalFailureNotified && cur.ParentSessionID != "" {
			made := makeTreeEvent(proto.SessionTreeEvent{
				Kind: proto.SessionTreeEventErrorFinal, RootRef: cur.RootEntityRef(), ParentRef: cur.ParentEntityRef(), NodeRef: cur.EntityRef(), Text: failure,
			}, settleTime)
			ev = &made
		}
	}
	updated.UpdatedAt = settleTime

	settleReq := nodegraphwire.CommitRequest{
		CheckNodes: []nodegraphwire.NodeCheck{{
			ID:               nodeID,
			MustExist:        true,
			ExpectedRevision: revPtr(claimedRev),
		}},
		PutNodes: []nodegraphwire.Node{nodegraph.GraphNodeFromSessionTreeNode(updated, isRoot)},
	}
	if lease != nil {
		settleReq.CheckEdges = []nodegraphwire.EdgeCheck{{
			ID:            lease.ID,
			MustExist:     true,
			ExpectedEpoch: epochPtr(lease.Epoch),
		}}
	}
	if delivery != nil {
		claimCopy := delivery.Claim
		settleReq.Ack = &claimCopy
	}
	if deferUntil != nil {
		nextAttempts := 1
		if delivery != nil {
			nextAttempts = delivery.Signal.Attempts + 1
		}
		sigLease := lease
		if sigLease == nil {
			created := newLeaseEdge(nodeID, runtimeMachine)
			sigLease = &created
			settleReq.PutEdges = append(settleReq.PutEdges, created)
		}
		settleReq.Signals = []nodegraphwire.Signal{
			buildRetryDueSignal(updated, *deferUntil, sigLease, nextAttempts, max(limit, 1), "agent_busy"),
		}
	}
	if ev != nil {
		settleReq.Events = []nodegraphwire.Event{{
			Kind:      nodegraphwire.TreeEventRecorded,
			NodeID:    nodeID,
			Timestamp: settleTime,
			Payload:   nodegraph.MarshalSessionTreeEventPayload(*ev),
		}}
	}

	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, serr := k.Commit(keep, settleReq); serr != nil {
		if delivery != nil && errors.Is(serr, nodegraph.ErrFenced) {
			_ = k.Discard(keep, delivery.Claim, nodegraphwire.SignalFenced, serr.Error())
		}
		return false
	}

	bctx := context.WithoutCancel(ctx)
	if ev != nil {
		c.host.PublishReport(bctx, updated, *ev)
	}
	c.host.BroadcastChanged(bctx)
	return failure == "" && deferUntil == nil
}

func (c *Component) retryBackoffDelay(ctx context.Context) time.Duration {
	delay := 15 * time.Second
	if cfg := c.host.RuntimeConfig(ctx); len(cfg.RetryBackoffSeconds) > 0 && cfg.RetryBackoffSeconds[0] > 0 {
		delay = time.Duration(cfg.RetryBackoffSeconds[0]) * time.Second
	}
	return delay
}

func (c *Component) findNode(ctx context.Context, g nodegraph.Reader, machine, session string) (*proto.SessionTreeNode, bool, error) {
	n, _, isRoot, err := c.findNodeWithGraph(ctx, g, machine, session)
	return n, isRoot, err
}

func (c *Component) findNodeWithGraph(ctx context.Context, g nodegraph.Reader, machine, session string) (*proto.SessionTreeNode, *nodegraphwire.Node, bool, error) {
	aliases := c.host.PhysicalAliases(machine)
	if !slices.Contains(aliases, strings.TrimSpace(machine)) {
		aliases = append([]string{strings.TrimSpace(machine)}, aliases...)
	}
	for _, m := range aliases {
		gn, err := g.GetNode(ctx, nodegraphwire.SessionNodeID(m, strings.TrimSpace(session)))
		if err != nil {
			return nil, nil, false, err
		}
		if gn != nil {
			if n, ok := nodegraph.SessionTreeNodeFromGraphNode(*gn); ok {
				return &n, gn, gn.Labels["role"] == "project_root", nil
			}
		}
	}
	gnodes, err := g.ListNodes(ctx, nodegraphwire.NodeFilter{})
	if err != nil {
		return nil, nil, false, err
	}
	trimmed := strings.TrimSpace(session)
	var latest *proto.SessionTreeNode
	var latestGN *nodegraphwire.Node
	var latestRoot bool
	for i := range gnodes {
		gn := gnodes[i]
		n, ok := nodegraph.SessionTreeNodeFromGraphNode(gn)
		if !ok || n.ResumeHandle != trimmed {
			continue
		}
		if !slices.Contains(aliases, n.MachineID) && !slices.Contains(aliases, sessiontree.RuntimeMachine(n)) {
			continue
		}
		if latest == nil || n.UpdatedAt.After(latest.UpdatedAt) || n.UpdatedAt.Equal(latest.UpdatedAt) && n.SessionID < latest.SessionID {
			cp := n
			gnCopy := gn
			latest = &cp
			latestGN = &gnCopy
			latestRoot = gn.Labels["role"] == "project_root"
		}
	}
	return latest, latestGN, latestRoot, nil
}

func nowOf(g nodegraph.Port) time.Time {
	if k, ok := nodegraph.AsKernel(g); ok {
		if clk := k.Clock(); clk != nil {
			return instantNowToTime(clk.Now())
		}
	}
	return time.Now().UTC()
}

func instantNowToTime(n instant.Now) time.Time {
	at := n.Stamp()
	var lo int64 = math.MinInt64
	var hi int64 = math.MaxInt64
	for lo < hi {
		mid := lo + int64((uint64(hi)-uint64(lo))/2)
		if at.Before(instant.At(time.Unix(0, mid+1))) {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return time.Unix(0, lo).UTC()
}

func findLeaseEdge(ctx context.Context, r nodegraph.Reader, nodeID nodegraphwire.NodeID) (*nodegraphwire.Connection, error) {
	conns, err := r.ListConnections(ctx, nodegraphwire.ConnFilter{
		Src:  &nodeID,
		Kind: nodegraphwire.ConnLease,
	})
	if err != nil || len(conns) == 0 {
		return nil, err
	}
	cp := conns[0]
	return &cp, nil
}

func newLeaseEdge(nodeID nodegraphwire.NodeID, runtimeMachine string) nodegraphwire.Connection {
	dst := nodegraphwire.MachineNodeID(runtimeMachine)
	return nodegraphwire.Connection{
		ID:     nodegraphwire.ConnectionID("lease:" + nodeID.String() + "->" + dst.String()),
		Src:    nodeID,
		Dst:    dst,
		Kind:   nodegraphwire.ConnLease,
		Source: nodegraphwire.SourceRuntime,
		Epoch:  1,
	}
}

// hasActiveRetrySignal reports a retry signal that will still deliver: leased, or pending and not yet due at now. A
// pending signal already due at now is the pass's own to act on, as the pass's now says it is time.
func hasActiveRetrySignal(ctx context.Context, k nodegraph.Kernel, nodeID nodegraphwire.NodeID, now time.Time) bool {
	sigs, err := k.ListSignals(ctx, nodegraphwire.SignalFilter{
		Dst:  &nodeID,
		Kind: nodegraphwire.SignalRetryDue,
	})
	if err != nil {
		return false
	}
	for _, s := range sigs {
		if s.State == nodegraphwire.SignalLeased || s.State == nodegraphwire.SignalPending && s.DeliverAt.After(now) {
			return true
		}
	}
	return false
}

func buildRetryDueSignal(n proto.SessionTreeNode, deliverAt time.Time, lease *nodegraphwire.Connection, attempts, maxAttempts int, lastErr string) nodegraphwire.Signal {
	nodeID := nodegraphwire.SessionNodeID(n.MachineID, n.SessionID)
	payload, _ := json.Marshal(retrySignalPayload{
		MachineID:   n.MachineID,
		SessionID:   n.SessionID,
		RetryAnchor: n.RetryAnchor,
		RetryCount:  n.RetryCount,
	})
	keyParts := []string{"retry_due", n.MachineID, n.SessionID, n.RetryAnchor, strconv.Itoa(n.RetryCount)}
	if attempts > 0 {
		keyParts = append(keyParts, strconv.Itoa(attempts), strconv.FormatInt(deliverAt.UTC().UnixNano(), 10))
	}
	sig := nodegraphwire.Signal{
		Kind:           nodegraphwire.SignalRetryDue,
		Src:            nodeID,
		Dst:            nodeID,
		DeliverAt:      deliverAt.UTC(),
		IdempotencyKey: nodegraphwire.IdempotencyKey(sessiontree.OperationID(keyParts...)),
		CorrelationID:  nodegraphwire.CorrelationID(n.RetryAnchor),
		State:          nodegraphwire.SignalPending,
		Payload:        payload,
		Attempts:       attempts,
		MaxAttempts:    maxAttempts,
		LastError:      nodegraphwire.SignalFailure{Code: nodegraphwire.SignalFailureRetry, Message: lastErr},
	}
	if lease != nil {
		sig.LeaseEdge = lease.ID
		sig.Epoch = nodegraphwire.Epoch(lease.Epoch)
	}
	return sig
}

func revPtr(rev int64) *int64 {
	if rev <= 0 {
		return nil
	}
	v := rev
	return &v
}

func epochPtr(ep int64) *nodegraphwire.Epoch {
	v := nodegraphwire.Epoch(ep)
	return &v
}

func committedNodeRev(receipt nodegraphwire.CommitReceipt, id nodegraphwire.NodeID, fallback int64) int64 {
	for _, nc := range receipt.Nodes {
		if nc.ID == id && nc.ExpectedRevision != nil && *nc.ExpectedRevision > 0 {
			return *nc.ExpectedRevision
		}
	}
	return fallback
}

func makeTreeEvent(ev proto.SessionTreeEvent, now time.Time) proto.SessionTreeEvent {
	if ev.EventKey == "" {
		var b [16]byte
		_, _ = rand.Read(b[:])
		ev.EventKey = "ste_" + hex.EncodeToString(b[:])
	}
	if ev.CreatedAt.IsZero() {
		if !now.IsZero() {
			ev.CreatedAt = now.UTC()
		} else {
			ev.CreatedAt = time.Now().UTC()
		}
	}
	return ev
}

type retrySubscriber struct {
	comp *Component
}

func (retrySubscriber) Name() string { return "treeretry" }

func (s retrySubscriber) OnGraphEvent(ctx context.Context, ev nodegraphwire.Event) {
	if ev.Kind == nodegraphwire.TurnSettled && ev.NodeID.Kind == nodegraphwire.KindSession {
		s.comp.ObserveTurnSettled(ctx, string(ev.NodeID.Scope), string(ev.NodeID.Entity))
	}
}
