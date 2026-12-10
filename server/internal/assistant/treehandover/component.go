package treehandover

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Host is the narrow capability set treehandover takes from the assistant Service.
type Host interface {
	platform.Base

	Graph() nodegraph.Port

	PhysicalAliases(machine string) []string
	FleetMachineIDs() []string
	DecoratedSessions(machine string) []proto.Session
	FleetShownSessions() map[string][]proto.Session
	DeviceInfo(ctx context.Context, machine string) (assistantwire.Device, bool)
	LifecycleCapable(ctx context.Context, machine string) bool
	RuntimeSessionBusy(sess proto.Session) bool
	RefusedWith(err error, code string) bool
	IsNoTerminalStopError(err error) bool
	RuntimeConfig(ctx context.Context) proto.SessionTreeRuntimeConfig
	LookupEffectivePool(ctx context.Context, idOrAlias string) (proto.ExecutionPoolConfig, bool)
	ResolveExecutionPool(ctx context.Context, req proto.ExecutionPoolResolveRequest, lang i18n.Lang) (proto.ExecutionPoolResolveResult, error)
	CompactRecoveryExtra(ctx context.Context, machine, session string, remaining int) string
	PendingBrief(machine, session string) (string, bool)
	WithLifecycle(fn func() error) error
	LaunchSettled(ctx context.Context, n proto.SessionTreeNode) bool
	LaunchResult(ctx context.Context, opID assistantwire.SessionTreeOperationID, fenced ...bool) (proto.SessionTreeNode, bool, error)
	StartParams(ctx context.Context, m assistantwire.Device, planned proto.SessionTreeNode, req proto.SessionTreeSpawnRequest, poolRes *proto.ExecutionPoolResolveResult, op assistantwire.SessionTreeLaunchOperation) (json.RawMessage, error)
	DispatchReservedLaunch(ctx context.Context, m assistantwire.Device, reserved, planned proto.SessionTreeNode, req proto.SessionTreeSpawnRequest, pool *proto.ExecutionPoolResolveResult, op assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error)
	ContinueNode(ctx context.Context, machine, oldSession string, expected time.Time, reservation assistantwire.SessionTreeLaunchReservation, aliases ...string) (proto.SessionTreeNode, error)
	CloseProcess(ctx context.Context, machine, handle, fence string, assistant bool) error
	BroadcastChanged(ctx context.Context)
}

// Component owns handover prompt dispatch, snapshot assembly, and continuation transitions.
type Component struct {
	host Host
	// completing serializes CompleteHandover per node: a second caller for the same node waits for the first, then
	// finds its successor through the launch result instead of racing it for the claim.
	completing sync.Map // node entity ref -> *sync.Mutex
}

// New constructs a treehandover Component backed by host. A nil host is a defect.
func New(host Host) *Component {
	if host == nil {
		defect.Raise("treehandover.New", "the host is nil")
	}
	return &Component{host: host}
}

// Module registers the handover HTTP route and GraphSubscriber through kernel/seam.
type Module struct {
	comp *Component
}

// NewModule wraps comp as a seam.Module. A nil comp is a defect.
func NewModule(comp *Component) Module {
	if comp == nil {
		defect.Raise("treehandover.NewModule", "the component is nil")
	}
	return Module{comp: comp}
}

// Name is the treehandover module's name in the kernel.
func (Module) Name() seam.ModuleName { return seam.NewModuleName("treehandover") }

// Register adds the handover route and GraphSubscriber through k.
func (m Module) Register(k seam.Kernel) {
	if m.comp == nil {
		defect.Raise("treehandover.Module.Register", "a Module comes from NewModule")
	}
	m.comp.registerRoutes(k)
	k.GraphSubscriber(handoverSubscriber{comp: m.comp})
}

const (
	handoverSignalOwner    nodegraphwire.LeaseOwner = "treehandover"
	handoverSignalLeaseTTL                          = 60 * time.Second
	handoverSignalBatch                             = 8
)

type handoverPromptSignalPayload struct {
	MachineID string   `json:"machine_id"`
	SessionID string   `json:"session_id"`
	Handle    string   `json:"handle,omitempty"`
	Kids      []string `json:"kids,omitempty"`
}

// RunPass checks long-lived parent nodes whose context usage has passed HandoverContextPct.
func (c *Component) RunPass(ctx context.Context) int {
	g := c.host.Graph()
	if g == nil {
		return 0
	}
	requested := 0
	handled := make(map[nodegraphwire.NodeID]bool)
	if k, ok := nodegraph.AsKernel(g); ok {
		requested += c.drainHandoverSignalsKernel(ctx, k, handled)
	}
	all, err := listGraphTreeNodes(ctx, g)
	if err != nil || len(all) == 0 {
		return requested
	}
	cfg := c.host.RuntimeConfig(ctx)
	openChildrenByParent := make(map[sessiontree.NodeKey][]string)
	for _, n := range all {
		if n.ParentMachineID == "" || n.ParentSessionID == "" || n.State.Terminal() {
			continue
		}
		pk := sessiontree.NodeKey{MachineID: n.ParentMachineID, SessionID: n.ParentSessionID}
		label := fmt.Sprintf("%s (%s, state=%s)", cmp.Or(n.Title, n.SessionID), n.EntityRef(), n.State)
		openChildrenByParent[pk] = append(openChildrenByParent[pk], label)
	}
	liveByKey := make(map[sessiontree.NodeKey]proto.Session)
	for _, ls := range c.liveFleetSessions() {
		liveByKey[sessiontree.NodeKey{MachineID: ls.MachineID, SessionID: ls.SessionID}] = ls
	}
	for _, n := range all {
		nodeID := nodegraphwire.SessionNodeID(n.MachineID, n.SessionID)
		if handled[nodeID] {
			continue
		}
		kids := openChildrenByParent[sessiontree.KeyOf(n)]
		if len(kids) == 0 || n.Observed || sessiontree.IsProjectSessionID(n.SessionID) {
			continue
		}
		if !c.host.LifecycleCapable(ctx, n.MachineID) {
			continue
		}
		handle := cmp.Or(n.ResumeHandle, n.SessionID)
		ls, ok := liveByKey[sessiontree.NodeKey{MachineID: n.MachineID, SessionID: handle}]
		if !ok {
			continue
		}
		if snapshot, ready := sessiontree.HandoverReply(n, ls.LastText); ready && !c.nodeBusy(ls) {
			_, _ = c.CompleteHandover(ctx, proto.SessionTreeHandoverRequest{
				Machine: n.MachineID, Session: n.SessionID,
				Snapshot: proto.SessionTreeHandoverSnapshot{NodeRef: n.EntityRef(), State: snapshot},
			}, n.UpdatedAt)
			continue
		}
		idle := !c.host.RuntimeSessionBusy(ls) && ls.Status != proto.StatusOffline && !sessiontree.StoppedAgent(ls)
		queued := len(ls.Queued)
		if _, hasBrief := c.host.PendingBrief(n.MachineID, handle); hasBrief {
			queued++
		}
		if !sessiontree.ShouldHandover(n, int(ls.ContextTokens), int(ls.ContextWindow), idle, queued, true, cfg) {
			continue
		}
		if c.DispatchHandoverPrompt(ctx, n, handle, kids) {
			requested++
		}
	}
	return requested
}

func (c *Component) drainHandoverSignalsKernel(ctx context.Context, k nodegraph.Kernel, handled map[nodegraphwire.NodeID]bool) int {
	requested := 0
	for range handoverSignalBatch {
		deliveries, err := k.ClaimDue(ctx, []nodegraphwire.SignalKind{nodegraphwire.SignalHandoverPrompt}, handoverSignalOwner, 1, handoverSignalLeaseTTL)
		if err != nil || len(deliveries) == 0 {
			break
		}
		del := deliveries[0]
		handled[del.Signal.Dst] = true
		if c.executeHandoverPromptSignalKernel(ctx, k, del) {
			requested++
		}
	}
	for range handoverSignalBatch {
		deliveries, err := k.ClaimDue(ctx, []nodegraphwire.SignalKind{nodegraphwire.SignalHandoverFinish}, handoverSignalOwner, 1, handoverSignalLeaseTTL)
		if err != nil || len(deliveries) == 0 {
			break
		}
		del := deliveries[0]
		handled[del.Signal.Dst] = true
		c.executeHandoverFinishSignalKernel(ctx, k, del)
	}
	return requested
}

func (c *Component) executeHandoverPromptSignalKernel(ctx context.Context, k nodegraph.Kernel, del nodegraphwire.Delivery) bool {
	var payload handoverPromptSignalPayload
	if len(del.Signal.Payload) > 0 {
		_ = json.Unmarshal(del.Signal.Payload, &payload)
	}
	gn, err := k.GetNode(ctx, del.Signal.Dst)
	if err != nil {
		_ = k.RetryAfter(ctx, del.Claim, 5*time.Second, err.Error())
		return false
	}
	if gn == nil {
		_ = k.Discard(ctx, del.Claim, nodegraphwire.SignalCancelled, "node not found")
		return false
	}
	cur, valid := nodegraph.SessionTreeNodeFromGraphNode(*gn)
	if !valid || cur.Observed || cur.HandoverPending || cur.State.Terminal() || cur.State == proto.SessionTreeStateInReview || sessiontree.IsProjectSessionID(cur.SessionID) {
		_ = k.Discard(ctx, del.Claim, nodegraphwire.SignalCancelled, "node no longer eligible for handover prompt")
		return false
	}
	lease, lerr := findLeaseEdge(ctx, k, gn.ID)
	if lerr != nil {
		_ = k.RetryAfter(ctx, del.Claim, 5*time.Second, lerr.Error())
		return false
	}
	if del.Signal.LeaseEdge != "" || del.Signal.Epoch > 0 {
		if lease == nil || (del.Signal.LeaseEdge != "" && lease.ID != del.Signal.LeaseEdge) || int64(del.Signal.Epoch) != lease.Epoch {
			_ = k.Discard(ctx, del.Claim, nodegraphwire.SignalFenced, "lease epoch fenced")
			return false
		}
	}
	if !c.host.LifecycleCapable(ctx, cur.MachineID) || !c.host.LaunchSettled(ctx, cur) {
		_ = k.RetryAfter(ctx, del.Claim, 15*time.Second, "handover prompt preconditions not ready")
		return false
	}
	handle := cmp.Or(payload.Handle, cur.ResumeHandle, cur.SessionID)
	kids := payload.Kids
	if len(kids) == 0 {
		if all, lerr := listGraphTreeNodes(ctx, k); lerr == nil {
			for _, child := range all {
				if child.ParentMachineID == cur.MachineID && child.ParentSessionID == cur.SessionID && !child.State.Terminal() {
					kids = append(kids, fmt.Sprintf("%s (%s, state=%s)", cmp.Or(child.Title, child.SessionID), child.EntityRef(), child.State))
				}
			}
		}
	}

	// Send handover prompt RPC outside WithLifecycle and outside any transaction.
	marker := sessiontree.HandoverMarker(cur)
	prompt := sessiontree.HandoverPrompt(cur, kids) + "\nBegin the snapshot with this line: " + marker
	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	err = c.host.Call(sctx, cur.MachineID, assistantwire.DeviceSessionTreeIdleSend, map[string]any{
		"session_id": handle, "text": prompt, "client_msg_id": marker,
	}, nil)
	cancel()
	if err != nil {
		_ = k.RetryAfter(ctx, del.Claim, 15*time.Second, err.Error())
		return false
	}

	// Settle Commit atomically with optimistic node revision + lease epoch check + Ack.
	next := cur
	next.HandoverPending = true
	next.UpdatedAt = nowOf(k)
	claimCopy := del.Claim
	req := nodegraphwire.CommitRequest{
		CheckNodes: []nodegraphwire.NodeCheck{{
			ID:               gn.ID,
			MustExist:        true,
			ExpectedRevision: revPtr(gn.Revision),
		}},
		PutNodes: []nodegraphwire.Node{nodegraph.GraphNodeFromSessionTreeNode(next, false)},
		Ack:      &claimCopy,
	}
	if lease != nil {
		req.CheckEdges = []nodegraphwire.EdgeCheck{{
			ID:            lease.ID,
			MustExist:     true,
			ExpectedEpoch: epochPtr(lease.Epoch),
		}}
	}
	if _, cerr := k.Commit(ctx, req); cerr != nil {
		if errors.Is(cerr, nodegraph.ErrFenced) {
			_ = k.Discard(ctx, del.Claim, nodegraphwire.SignalFenced, cerr.Error())
		} else {
			_ = k.RetryAfter(ctx, del.Claim, 5*time.Second, cerr.Error())
		}
		return false
	}
	return true
}

func (c *Component) executeHandoverFinishSignalKernel(ctx context.Context, k nodegraph.Kernel, del nodegraphwire.Delivery) {
	gn, err := k.GetNode(ctx, del.Signal.Dst)
	if err != nil {
		_ = k.RetryAfter(ctx, del.Claim, 5*time.Second, err.Error())
		return
	}
	if gn == nil {
		_ = k.Discard(ctx, del.Claim, nodegraphwire.SignalCancelled, "node not found")
		return
	}
	cur, valid := nodegraph.SessionTreeNodeFromGraphNode(*gn)
	if !valid || !cur.HandoverPending || cur.State.Terminal() || cur.SuccessorRef != "" {
		_ = k.Discard(ctx, del.Claim, nodegraphwire.SignalCancelled, "node no longer pending handover finish")
		return
	}
	lease, lerr := findLeaseEdge(ctx, k, gn.ID)
	if lerr != nil {
		_ = k.RetryAfter(ctx, del.Claim, 5*time.Second, lerr.Error())
		return
	}
	if del.Signal.LeaseEdge != "" || del.Signal.Epoch > 0 {
		if lease == nil || (del.Signal.LeaseEdge != "" && lease.ID != del.Signal.LeaseEdge) || int64(del.Signal.Epoch) != lease.Epoch {
			_ = k.Discard(ctx, del.Claim, nodegraphwire.SignalFenced, "lease epoch fenced")
			return
		}
	}
	_, _ = c.finishHandoverKernel(ctx, k, *gn, cur, lease, &del.Claim)
}

// DispatchHandoverPrompt sends an idle handover snapshot prompt to n and marks HandoverPending.
func (c *Component) DispatchHandoverPrompt(ctx context.Context, n proto.SessionTreeNode, handle string, kids []string) bool {
	g := c.host.Graph()
	if g == nil {
		return false
	}
	if k, ok := nodegraph.AsKernel(g); ok {
		return c.dispatchHandoverPromptKernel(ctx, k, n, handle, kids)
	}
	dispatched := false
	_ = c.host.WithLifecycle(func() error {
		current, err := getGraphTreeNode(ctx, g, n.MachineID, n.SessionID)
		if err != nil || current == nil || !c.host.LifecycleCapable(ctx, n.MachineID) ||
			sessiontree.CheckRuntimeVersion(*current, n.UpdatedAt) != nil ||
			current.State.Terminal() || current.State == proto.SessionTreeStateInReview || !c.host.LaunchSettled(ctx, *current) {
			return nil
		}
		marker := sessiontree.HandoverMarker(n)
		prompt := sessiontree.HandoverPrompt(n, kids) + "\nBegin the snapshot with this line: " + marker
		sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err = c.host.Call(sctx, n.MachineID, assistantwire.DeviceSessionTreeIdleSend, map[string]any{
			"session_id": handle, "text": prompt, "client_msg_id": marker,
		}, nil)
		cancel()
		if err != nil {
			return nil
		}
		next := *current
		next.HandoverPending = true
		next.UpdatedAt = nowOf(g)
		if _, uerr := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(next, false)); uerr != nil {
			return uerr
		}
		dispatched = true
		return nil
	})
	return dispatched
}

// dispatchHandoverPromptKernel runs handover prompt dispatch outside WithLifecycle using
// optimistic Commit + ConnLease Epoch fencing and enqueues SignalHandoverPrompt on agent_busy.
func (c *Component) dispatchHandoverPromptKernel(ctx context.Context, k nodegraph.Kernel, n proto.SessionTreeNode, handle string, kids []string) bool {
	nodeID := nodegraphwire.SessionNodeID(n.MachineID, n.SessionID)
	gn, err := k.GetNode(ctx, nodeID)
	if err != nil || gn == nil {
		return false
	}
	current, valid := nodegraph.SessionTreeNodeFromGraphNode(*gn)
	if !valid || !c.host.LifecycleCapable(ctx, n.MachineID) ||
		sessiontree.CheckRuntimeVersion(current, n.UpdatedAt) != nil ||
		current.State.Terminal() || current.State == proto.SessionTreeStateInReview || !c.host.LaunchSettled(ctx, current) {
		return false
	}
	lease, err := findLeaseEdge(ctx, k, nodeID)
	if err != nil {
		return false
	}

	// Send RPC completely outside locks and transactions.
	marker := sessiontree.HandoverMarker(n)
	prompt := sessiontree.HandoverPrompt(n, kids) + "\nBegin the snapshot with this line: " + marker
	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	err = c.host.Call(sctx, n.MachineID, assistantwire.DeviceSessionTreeIdleSend, map[string]any{
		"session_id": handle, "text": prompt, "client_msg_id": marker,
	}, nil)
	cancel()
	if err != nil {
		if c.host.RefusedWith(err, "agent_busy") {
			now := nowOf(k)
			deliverAt := now.Add(15 * time.Second)
			payload, _ := json.Marshal(handoverPromptSignalPayload{
				MachineID: current.MachineID,
				SessionID: current.SessionID,
				Handle:    handle,
				Kids:      kids,
			})
			sig := nodegraphwire.Signal{
				Kind:           nodegraphwire.SignalHandoverPrompt,
				Src:            nodeID,
				Dst:            nodeID,
				DeliverAt:      deliverAt,
				IdempotencyKey: nodegraphwire.IdempotencyKey(sessiontree.OperationID("handover_prompt", current.MachineID, current.SessionID, deliverAt.Format(time.RFC3339Nano))),
				State:          nodegraphwire.SignalPending,
				Payload:        payload,
				LastError:      nodegraphwire.SignalFailure{Code: nodegraphwire.SignalFailureRetry, Message: "agent_busy"},
				MaxAttempts:    3,
			}
			schedReq := nodegraphwire.CommitRequest{
				CheckNodes: []nodegraphwire.NodeCheck{{
					ID:               nodeID,
					MustExist:        true,
					ExpectedRevision: revPtr(gn.Revision),
				}},
			}
			if lease != nil {
				sig.LeaseEdge = lease.ID
				sig.Epoch = nodegraphwire.Epoch(lease.Epoch)
				schedReq.CheckEdges = []nodegraphwire.EdgeCheck{{
					ID:            lease.ID,
					MustExist:     true,
					ExpectedEpoch: epochPtr(lease.Epoch),
				}}
			} else {
				created := newLeaseEdge(nodeID, sessiontree.RuntimeMachine(current))
				sig.LeaseEdge = created.ID
				sig.Epoch = nodegraphwire.Epoch(created.Epoch)
				schedReq.PutEdges = []nodegraphwire.Connection{created}
			}
			schedReq.Signals = []nodegraphwire.Signal{sig}
			_, _ = k.Commit(ctx, schedReq)
		}
		return false
	}

	// Settle Commit atomically with optimistic node revision + lease epoch check.
	next := current
	next.HandoverPending = true
	next.UpdatedAt = nowOf(k)
	req := nodegraphwire.CommitRequest{
		CheckNodes: []nodegraphwire.NodeCheck{{
			ID:               nodeID,
			MustExist:        true,
			ExpectedRevision: revPtr(gn.Revision),
		}},
		PutNodes: []nodegraphwire.Node{nodegraph.GraphNodeFromSessionTreeNode(next, false)},
	}
	if lease != nil {
		req.CheckEdges = []nodegraphwire.EdgeCheck{{
			ID:            lease.ID,
			MustExist:     true,
			ExpectedEpoch: epochPtr(lease.Epoch),
		}}
	}
	if _, uerr := k.Commit(ctx, req); uerr != nil {
		return false
	}
	return true
}

// CompleteHandover stores the handover snapshot and launches a continuation session.
func (c *Component) CompleteHandover(ctx context.Context, req proto.SessionTreeHandoverRequest, expected time.Time) (proto.SessionTreeNode, error) {
	if sessiontree.IsProjectSessionID(req.Session) {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	lock, _ := c.completing.LoadOrStore(strings.TrimSpace(req.Machine)+"/"+strings.TrimSpace(req.Session), new(sync.Mutex))
	lock.(*sync.Mutex).Lock()
	defer lock.(*sync.Mutex).Unlock()
	if g := c.host.Graph(); g != nil {
		if k, ok := nodegraph.AsKernel(g); ok {
			return c.completeHandoverKernel(ctx, k, req, expected)
		}
	}
	var out proto.SessionTreeNode
	err := c.host.WithLifecycle(func() error {
		g := c.host.Graph()
		if g == nil {
			return sessiontree.ErrNodeNotFound
		}
		mid := strings.TrimSpace(req.Machine)
		sid := strings.TrimSpace(req.Session)
		if mid == "" || sid == "" {
			return fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
		}
		node, err := getGraphTreeNode(ctx, g, mid, sid)
		if err != nil {
			return err
		}
		if node == nil {
			return fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, sid)
		}
		if !expected.IsZero() && (node.State == proto.SessionTreeStateInReview ||
			!node.HandoverPending || sessiontree.CheckRuntimeVersion(*node, expected) != nil) {
			return sessiontree.ErrInvalidState
		}
		if target, exists := strings.CutPrefix(string(node.SuccessorRef), string(proto.SessionEntityRef(mid, ""))); exists {
			opID := assistantwire.SessionTreeOperationID(sessiontree.OperationID("handover", mid, sid, target))
			if next, found, err := c.host.LaunchResult(ctx, opID, true); found || err != nil {
				out = next
				return err
			}
			if next, found, err := c.host.LaunchResult(ctx, assistantwire.SessionTreeOperationID(sessiontree.OperationID("handover", mid, sid)), true); found || err != nil {
				out = next
				return err
			}
		}
		if !c.host.LaunchSettled(ctx, *node) {
			return fmt.Errorf("%w: predecessor start is awaiting confirmation", sessiontree.ErrInvalidState)
		}
		if node.HandoverPending && node.Hibernated && !node.State.Terminal() {
			out, err = c.FinishHandoverLocked(ctx, *node)
			return err
		}
		if node.Hibernating || node.State.Terminal() {
			return fmt.Errorf("%w: cannot hand over terminal node (%s)", sessiontree.ErrInvalidState, node.State)
		}

		snap := req.Snapshot
		if snap.NodeRef == "" {
			snap.NodeRef = node.EntityRef()
		}
		if len(snap.OpenChildren) == 0 {
			if all, err := listGraphTreeNodes(ctx, g); err == nil {
				for _, child := range sessiontree.FilterNodesByRoot(all, node.RootMachineID, node.RootSessionID) {
					if child.ParentMachineID == node.MachineID && child.ParentSessionID == node.SessionID && !child.State.Terminal() {
						snap.OpenChildren = append(snap.OpenChildren, fmt.Sprintf("%s (%s, state=%s)",
							cmp.Or(child.Title, child.SessionID), child.EntityRef(), child.State))
					}
				}
			}
		}

		cfg := c.host.RuntimeConfig(ctx)
		artifact := sessiontree.AssembleHandoverArtifact(snap, cfg.HandoverBudgetBytes)
		startupContext := artifact
		if remaining := cfg.HandoverBudgetBytes - len(artifact) - 2; remaining >= 512 {
			if extra := strings.TrimSpace(c.host.CompactRecoveryExtra(ctx, node.MachineID, node.SessionID, remaining)); extra != "" {
				if len(artifact)+2+len(extra) <= cfg.HandoverBudgetBytes {
					startupContext = artifact + "\n\n" + extra
				}
			}
		}
		if !c.host.LifecycleCapable(ctx, node.MachineID) {
			return sessiontree.ErrInvalidState
		}
		claim := *node
		claim.HandoverPending = true
		claim.HandoverArtifact = startupContext
		claim.Hibernated = true
		claim.Hibernating = !node.Hibernated
		claim.HibernatedAt = nowOf(g)
		claim.UpdatedAt = claim.HibernatedAt
		saved, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(claim, false))
		if err != nil {
			return err
		}
		if decoded, ok := nodegraph.SessionTreeNodeFromGraphNode(saved); ok {
			claim = decoded
		}
		out, err = c.FinishHandoverLocked(ctx, claim)
		return err
	})
	return out, err
}

func (c *Component) completeHandoverKernel(ctx context.Context, k nodegraph.Kernel, req proto.SessionTreeHandoverRequest, expected time.Time) (proto.SessionTreeNode, error) {
	mid := strings.TrimSpace(req.Machine)
	sid := strings.TrimSpace(req.Session)
	if mid == "" || sid == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
	}
	nodeID := nodegraphwire.SessionNodeID(mid, sid)
	gn, err := k.GetNode(ctx, nodeID)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if gn == nil {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, sid)
	}
	nodeVal, ok := nodegraph.SessionTreeNodeFromGraphNode(*gn)
	if !ok {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, sid)
	}
	node := &nodeVal
	if !expected.IsZero() && (node.State == proto.SessionTreeStateInReview ||
		!node.HandoverPending || sessiontree.CheckRuntimeVersion(*node, expected) != nil) {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	if target, exists := strings.CutPrefix(string(node.SuccessorRef), string(proto.SessionEntityRef(mid, ""))); exists {
		opID := assistantwire.SessionTreeOperationID(sessiontree.OperationID("handover", mid, sid, target))
		if next, found, err := c.host.LaunchResult(ctx, opID, true); found || err != nil {
			return next, err
		}
		if next, found, err := c.host.LaunchResult(ctx, assistantwire.SessionTreeOperationID(sessiontree.OperationID("handover", mid, sid)), true); found || err != nil {
			return next, err
		}
	}
	if !c.host.LaunchSettled(ctx, *node) {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: predecessor start is awaiting confirmation", sessiontree.ErrInvalidState)
	}
	lease, err := findLeaseEdge(ctx, k, nodeID)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if node.HandoverPending && node.Hibernated && !node.State.Terminal() {
		return c.finishHandoverKernel(ctx, k, *gn, *node, lease, nil)
	}
	if node.Hibernating || node.State.Terminal() {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: cannot hand over terminal node (%s)", sessiontree.ErrInvalidState, node.State)
	}

	snap := req.Snapshot
	if snap.NodeRef == "" {
		snap.NodeRef = node.EntityRef()
	}
	if len(snap.OpenChildren) == 0 {
		if all, err := listGraphTreeNodes(ctx, k); err == nil {
			for _, child := range sessiontree.FilterNodesByRoot(all, node.RootMachineID, node.RootSessionID) {
				if child.ParentMachineID == node.MachineID && child.ParentSessionID == node.SessionID && !child.State.Terminal() {
					snap.OpenChildren = append(snap.OpenChildren, fmt.Sprintf("%s (%s, state=%s)",
						cmp.Or(child.Title, child.SessionID), child.EntityRef(), child.State))
				}
			}
		}
	}

	cfg := c.host.RuntimeConfig(ctx)
	artifact := sessiontree.AssembleHandoverArtifact(snap, cfg.HandoverBudgetBytes)
	startupContext := artifact
	if remaining := cfg.HandoverBudgetBytes - len(artifact) - 2; remaining >= 512 {
		if extra := strings.TrimSpace(c.host.CompactRecoveryExtra(ctx, node.MachineID, node.SessionID, remaining)); extra != "" {
			if len(artifact)+2+len(extra) <= cfg.HandoverBudgetBytes {
				startupContext = artifact + "\n\n" + extra
			}
		}
	}
	if !c.host.LifecycleCapable(ctx, node.MachineID) {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}

	// Phase 1: Claim Commit (no RPC inside Commit or WithLifecycle).
	now := nowOf(k)
	claim := *node
	claim.HandoverPending = true
	claim.HandoverArtifact = startupContext
	claim.Hibernated = true
	claim.Hibernating = !node.Hibernated
	claim.HibernatedAt = now
	claim.UpdatedAt = now
	claimReq := nodegraphwire.CommitRequest{
		CheckNodes: []nodegraphwire.NodeCheck{{
			ID:               nodeID,
			MustExist:        true,
			ExpectedRevision: revPtr(gn.Revision),
		}},
		PutNodes: []nodegraphwire.Node{nodegraph.GraphNodeFromSessionTreeNode(claim, false)},
	}
	if lease != nil {
		claimReq.CheckEdges = []nodegraphwire.EdgeCheck{{
			ID:            lease.ID,
			MustExist:     true,
			ExpectedEpoch: epochPtr(lease.Epoch),
		}}
	}
	receipt, err := k.Commit(ctx, claimReq)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	claimedGN := *gn
	claimedGN.Revision = committedNodeRev(receipt, nodeID, gn.Revision+1)
	return c.finishHandoverKernel(ctx, k, claimedGN, claim, lease, nil)
}

// FinishHandover acquires the lifecycle lock and completes a pending handover for node.
func (c *Component) FinishHandover(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	if g := c.host.Graph(); g != nil {
		if k, ok := nodegraph.AsKernel(g); ok {
			nodeID := nodegraphwire.SessionNodeID(node.MachineID, node.SessionID)
			gn, err := k.GetNode(ctx, nodeID)
			if err != nil {
				return proto.SessionTreeNode{}, err
			}
			if gn == nil {
				return proto.SessionTreeNode{}, sessiontree.ErrNodeNotFound
			}
			cur := node
			if decoded, valid := nodegraph.SessionTreeNodeFromGraphNode(*gn); valid {
				cur = decoded
			}
			lease, err := findLeaseEdge(ctx, k, nodeID)
			if err != nil {
				return proto.SessionTreeNode{}, err
			}
			return c.finishHandoverKernel(ctx, k, *gn, cur, lease, nil)
		}
	}
	var out proto.SessionTreeNode
	err := c.host.WithLifecycle(func() error {
		var err error
		out, err = c.FinishHandoverLocked(ctx, node)
		return err
	})
	return out, err
}

// finishHandoverKernel runs two-phase handover completion outside WithLifecycle:
// Phase 2 RPC (CloseProcess) -> Settle Commit (ConnContinues + HandoverCompleted + Ack atomically) -> DispatchContinuation.
func (c *Component) finishHandoverKernel(
	ctx context.Context,
	k nodegraph.Kernel,
	gn nodegraphwire.Node,
	node proto.SessionTreeNode,
	lease *nodegraphwire.Connection,
	claim *nodegraphwire.Claim,
) (proto.SessionTreeNode, error) {
	m, ok := c.host.DeviceInfo(ctx, node.MachineID)
	if !ok || !m.Reachable || !m.SessionTreeLifecycle {
		if claim != nil {
			_ = k.RetryAfter(ctx, *claim, 15*time.Second, "device unavailable for handover finish")
		}
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	if node.SuccessorRef != "" || !c.host.LaunchSettled(ctx, node) {
		if claim != nil {
			_ = k.Discard(ctx, *claim, nodegraphwire.SignalCancelled, "handover already finished or unsettled")
		}
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}

	// Phase 2: Close predecessor process RPC outside locks and transactions.
	if err := c.host.CloseProcess(ctx, node.MachineID, cmp.Or(node.ResumeHandle, node.SessionID), sessiontree.HandoverFence(node), false); err != nil {
		if c.host.RefusedWith(err, "not_retirable") || c.host.IsNoTerminalStopError(err) {
			reverted := node
			reverted.HandoverPending = false
			reverted.Hibernated = !node.Hibernating
			reverted.Hibernating = false
			reverted.UpdatedAt = nowOf(k)
			revReq := nodegraphwire.CommitRequest{
				CheckNodes: []nodegraphwire.NodeCheck{{
					ID:               gn.ID,
					MustExist:        true,
					ExpectedRevision: revPtr(gn.Revision),
				}},
				PutNodes: []nodegraphwire.Node{nodegraph.GraphNodeFromSessionTreeNode(reverted, false)},
			}
			if lease != nil {
				revReq.CheckEdges = []nodegraphwire.EdgeCheck{{
					ID:            lease.ID,
					MustExist:     true,
					ExpectedEpoch: epochPtr(lease.Epoch),
				}}
			}
			if claim != nil {
				cp := *claim
				revReq.Ack = &cp
			}
			_, _ = k.Commit(ctx, revReq)
		} else if claim != nil {
			_ = k.RetryAfter(ctx, *claim, 15*time.Second, err.Error())
		} else {
			// Enqueue SignalHandoverFinish so a subsequent RunPass completes the handover after transient stop failure.
			deliverAt := nowOf(k).Add(15 * time.Second)
			sig := nodegraphwire.Signal{
				Kind:           nodegraphwire.SignalHandoverFinish,
				Src:            gn.ID,
				Dst:            gn.ID,
				DeliverAt:      deliverAt,
				IdempotencyKey: nodegraphwire.IdempotencyKey(sessiontree.OperationID("handover_finish", node.MachineID, node.SessionID, deliverAt.Format(time.RFC3339Nano))),
				State:          nodegraphwire.SignalPending,
				LastError:      nodegraphwire.SignalFailure{Code: nodegraphwire.SignalFailureRetry, Message: err.Error()},
				MaxAttempts:    3,
			}
			schedReq := nodegraphwire.CommitRequest{
				CheckNodes: []nodegraphwire.NodeCheck{{
					ID:               gn.ID,
					MustExist:        true,
					ExpectedRevision: revPtr(gn.Revision),
				}},
			}
			if lease != nil {
				sig.LeaseEdge = lease.ID
				sig.Epoch = nodegraphwire.Epoch(lease.Epoch)
				schedReq.CheckEdges = []nodegraphwire.EdgeCheck{{
					ID:            lease.ID,
					MustExist:     true,
					ExpectedEpoch: epochPtr(lease.Epoch),
				}}
			} else {
				created := newLeaseEdge(gn.ID, sessiontree.RuntimeMachine(node))
				sig.LeaseEdge = created.ID
				sig.Epoch = nodegraphwire.Epoch(created.Epoch)
				schedReq.PutEdges = []nodegraphwire.Connection{created}
			}
			schedReq.Signals = []nodegraphwire.Signal{sig}
			_, _ = k.Commit(ctx, schedReq)
		}
		return proto.SessionTreeNode{}, err
	}

	if node.Hibernating {
		stopped := node
		stopped.Hibernating = false
		stopped.UpdatedAt = nowOf(k)
		stopReq := nodegraphwire.CommitRequest{
			CheckNodes: []nodegraphwire.NodeCheck{{
				ID:               gn.ID,
				MustExist:        true,
				ExpectedRevision: revPtr(gn.Revision),
			}},
			PutNodes: []nodegraphwire.Node{nodegraph.GraphNodeFromSessionTreeNode(stopped, false)},
		}
		if lease != nil {
			stopReq.CheckEdges = []nodegraphwire.EdgeCheck{{
				ID:            lease.ID,
				MustExist:     true,
				ExpectedEpoch: epochPtr(lease.Epoch),
			}}
		}
		receipt, err := k.Commit(ctx, stopReq)
		if err != nil {
			if claim != nil && errors.Is(err, nodegraph.ErrFenced) {
				_ = k.Discard(ctx, *claim, nodegraphwire.SignalFenced, err.Error())
			}
			return proto.SessionTreeNode{}, err
		}
		gn.Revision = committedNodeRev(receipt, gn.ID, gn.Revision+1)
		node = stopped
	}

	if !node.Hibernating && lease != nil {
		// Verify node revision and lease epoch before mutating continuation state via ContinueNode.
		if _, err := k.Commit(ctx, nodegraphwire.CommitRequest{
			CheckNodes: []nodegraphwire.NodeCheck{{
				ID:               gn.ID,
				MustExist:        true,
				ExpectedRevision: revPtr(gn.Revision),
			}},
			CheckEdges: []nodegraphwire.EdgeCheck{{
				ID:            lease.ID,
				MustExist:     true,
				ExpectedEpoch: epochPtr(lease.Epoch),
			}},
		}); err != nil {
			if claim != nil && errors.Is(err, nodegraph.ErrFenced) {
				_ = k.Discard(ctx, *claim, nodegraphwire.SignalFenced, err.Error())
			}
			return proto.SessionTreeNode{}, err
		}
	}

	target := newStartSessionID()
	reservation := assistantwire.SessionTreeLaunchReservation{
		OperationID: assistantwire.SessionTreeOperationID(sessiontree.OperationID("handover", node.MachineID, node.SessionID, target)), Target: wireids.SessionID(target),
		Brief: node.HandoverArtifact, MachineCap: c.host.RuntimeConfig(ctx).MaxLiveChildrenPerMachine,
	}
	aliases := slices.Concat(c.host.PhysicalAliases(node.MachineID), c.host.PhysicalAliases(sessiontree.RuntimeMachine(node)))
	continued, err := c.host.ContinueNode(ctx, node.MachineID, node.SessionID, node.UpdatedAt, reservation, aliases...)
	if err != nil {
		if claim != nil {
			_ = k.RetryAfter(ctx, *claim, 15*time.Second, err.Error())
		}
		return proto.SessionTreeNode{}, err
	}

	// Phase 3: Atomic Settle Commit for ConnContinues + HandoverCompleted + Ack.
	// If PutEdges fails any constraint or epoch check, Commit fails and emits NO HandoverCompleted event.
	predID := nodegraphwire.SessionNodeID(node.MachineID, node.SessionID)
	succID := nodegraphwire.SessionNodeID(continued.MachineID, continued.SessionID)
	continuesConn := nodegraphwire.Connection{
		Src:    predID,
		Dst:    succID,
		Kind:   nodegraphwire.ConnContinues,
		Source: nodegraphwire.SourceRuntime,
	}
	connCopy := continuesConn
	settleReq := nodegraphwire.CommitRequest{
		CheckNodes: []nodegraphwire.NodeCheck{
			{ID: predID, MustExist: true},
			{ID: succID, MustExist: true},
		},
		PutEdges: []nodegraphwire.Connection{continuesConn},
		Events: []nodegraphwire.Event{{
			Kind:      nodegraphwire.HandoverCompleted,
			NodeID:    succID,
			Timestamp: nowOf(k),
			Conn:      &connCopy,
		}},
	}
	if lease != nil {
		settleReq.CheckEdges = []nodegraphwire.EdgeCheck{{
			ID:            lease.ID,
			MustExist:     true,
			ExpectedEpoch: epochPtr(lease.Epoch),
		}}
	}
	if claim != nil {
		cp := *claim
		settleReq.Ack = &cp
	}
	if _, err := k.Commit(ctx, settleReq); err != nil {
		if claim != nil {
			if errors.Is(err, nodegraph.ErrFenced) {
				_ = k.Discard(ctx, *claim, nodegraphwire.SignalFenced, err.Error())
			} else {
				_ = k.RetryAfter(ctx, *claim, 15*time.Second, err.Error())
			}
		}
		return proto.SessionTreeNode{}, err
	}

	op := assistantwire.SessionTreeLaunchOperation{
		OperationID: reservation.OperationID, MachineID: wireids.MachineID(continued.MachineID), SessionID: wireids.SessionID(continued.SessionID), Target: reservation.Target, Phase: assistantwire.SessionTreeLaunchReserved,
	}
	return c.DispatchContinuation(ctx, m, continued, op)
}

// FinishHandoverLocked completes a pending handover while the caller holds the lifecycle lock.
func (c *Component) FinishHandoverLocked(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	g := c.host.Graph()
	if g == nil {
		return proto.SessionTreeNode{}, sessiontree.ErrNodeNotFound
	}
	m, ok := c.host.DeviceInfo(ctx, node.MachineID)
	if !ok || !m.Reachable || !m.SessionTreeLifecycle {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	if node.SuccessorRef != "" || !c.host.LaunchSettled(ctx, node) {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	if err := c.host.CloseProcess(ctx, node.MachineID, cmp.Or(node.ResumeHandle, node.SessionID), sessiontree.HandoverFence(node), false); err != nil {
		if c.host.RefusedWith(err, "not_retirable") || c.host.IsNoTerminalStopError(err) {
			reverted := node
			reverted.HandoverPending = false
			reverted.Hibernated = !node.Hibernating
			reverted.Hibernating = false
			reverted.UpdatedAt = nowOf(g)
			_, _ = g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(reverted, false))
		}
		return proto.SessionTreeNode{}, err
	}
	if node.Hibernating {
		stopped := node
		stopped.Hibernating = false
		stopped.UpdatedAt = nowOf(g)
		saved, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(stopped, false))
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		if decoded, ok := nodegraph.SessionTreeNodeFromGraphNode(saved); ok {
			node = decoded
		} else {
			node = stopped
		}
	}
	target := newStartSessionID()
	reservation := assistantwire.SessionTreeLaunchReservation{
		OperationID: assistantwire.SessionTreeOperationID(sessiontree.OperationID("handover", node.MachineID, node.SessionID, target)), Target: wireids.SessionID(target),
		Brief: node.HandoverArtifact, MachineCap: c.host.RuntimeConfig(ctx).MaxLiveChildrenPerMachine,
	}
	aliases := slices.Concat(c.host.PhysicalAliases(node.MachineID), c.host.PhysicalAliases(sessiontree.RuntimeMachine(node)))
	continued, err := c.host.ContinueNode(ctx, node.MachineID, node.SessionID, node.UpdatedAt, reservation, aliases...)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	continuesConn := nodegraphwire.Connection{
		Src:    nodegraphwire.SessionNodeID(node.MachineID, node.SessionID),
		Dst:    nodegraphwire.SessionNodeID(continued.MachineID, continued.SessionID),
		Kind:   nodegraphwire.ConnContinues,
		Source: nodegraphwire.SourceRuntime,
	}
	if k, ok := nodegraph.AsKernel(g); ok {
		connCopy := continuesConn
		if _, err := k.Commit(ctx, nodegraphwire.CommitRequest{
			CheckNodes: []nodegraphwire.NodeCheck{
				{ID: continuesConn.Src, MustExist: true},
				{ID: continuesConn.Dst, MustExist: true},
			},
			PutEdges: []nodegraphwire.Connection{continuesConn},
			Events: []nodegraphwire.Event{{
				Kind:      nodegraphwire.HandoverCompleted,
				NodeID:    continuesConn.Dst,
				Timestamp: nowOf(k),
				Conn:      &connCopy,
			}},
		}); err != nil {
			return proto.SessionTreeNode{}, err
		}
	} else {
		savedConn, err := g.PutConnection(ctx, continuesConn)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		if savedConn.ID == "" {
			savedConn = continuesConn
		}
		g.Emit(ctx, nodegraphwire.Event{
			Kind:   nodegraphwire.HandoverCompleted,
			NodeID: continuesConn.Dst,
			Conn:   &savedConn,
		})
	}
	op := assistantwire.SessionTreeLaunchOperation{
		OperationID: reservation.OperationID, MachineID: wireids.MachineID(continued.MachineID), SessionID: wireids.SessionID(continued.SessionID), Target: reservation.Target, Phase: assistantwire.SessionTreeLaunchReserved,
	}
	return c.DispatchContinuation(ctx, m, continued, op)
}

// IsLegacyCommittedContinuation reports whether next's predecessor was committed under the legacy handover flow.
func (c *Component) IsLegacyCommittedContinuation(ctx context.Context, next proto.SessionTreeNode) bool {
	if next.PredecessorRef == "" {
		return false
	}
	oldID, ok := strings.CutPrefix(string(next.PredecessorRef), string(proto.SessionEntityRef(next.MachineID, "")))
	if !ok || oldID == "" {
		return false
	}
	g := c.host.Graph()
	if g == nil {
		return false
	}
	old, err := getGraphTreeNode(ctx, g, next.MachineID, oldID)
	return err == nil && old != nil && old.SuccessorRef == next.EntityRef() && !old.HandoverPending && old.State == proto.SessionTreeStateCompleted
}

// EnsureContinuationFence verifies and closes next's predecessor process before continuation start.
func (c *Component) EnsureContinuationFence(ctx context.Context, next proto.SessionTreeNode) error {
	oldID, _ := strings.CutPrefix(string(next.PredecessorRef), string(proto.SessionEntityRef(next.MachineID, "")))
	g := c.host.Graph()
	if g == nil {
		return sessiontree.ErrNodeNotFound
	}
	oldNodeID := nodegraphwire.SessionNodeID(next.MachineID, oldID)
	gn, err := g.GetNode(ctx, oldNodeID)
	if err != nil {
		return err
	}
	var old *proto.SessionTreeNode
	if gn != nil {
		if decoded, ok := nodegraph.SessionTreeNodeFromGraphNode(*gn); ok {
			old = &decoded
		}
	}
	legacyCommitted := old != nil && old.SuccessorRef == next.EntityRef() && !old.HandoverPending && old.State == proto.SessionTreeStateCompleted
	if old == nil || old.SuccessorRef != next.EntityRef() || (!legacyCommitted && (old.State.Terminal() || !old.HandoverPending)) {
		return sessiontree.ErrInvalidState
	}
	if legacyCommitted {
		fence := cmp.Or(sessiontree.HandoverFence(*old), "legacy-handover:"+next.SessionID)
		return c.host.CloseProcess(ctx, sessiontree.RuntimeMachine(*old), cmp.Or(old.ResumeHandle, old.SessionID), fence, false)
	}
	if old.HibernatedAt.IsZero() {
		stamped := *old
		stamped.HibernatedAt = nowOf(g)
		stamped.UpdatedAt = stamped.HibernatedAt
		if k, ok := nodegraph.AsKernel(g); ok {
			if _, cerr := k.Commit(ctx, nodegraphwire.CommitRequest{
				CheckNodes: []nodegraphwire.NodeCheck{{
					ID:               oldNodeID,
					MustExist:        true,
					ExpectedRevision: revPtr(gn.Revision),
				}},
				PutNodes: []nodegraphwire.Node{nodegraph.GraphNodeFromSessionTreeNode(stamped, false)},
			}); cerr != nil {
				return cerr
			}
			old = &stamped
		} else {
			saved, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(stamped, false))
			if err != nil {
				return err
			}
			if decoded, ok := nodegraph.SessionTreeNodeFromGraphNode(saved); ok {
				old = &decoded
			} else {
				old = &stamped
			}
		}
	}
	return c.host.CloseProcess(ctx, sessiontree.RuntimeMachine(*old), cmp.Or(old.ResumeHandle, old.SessionID), sessiontree.HandoverFence(*old), false)
}

func (c *Component) continuationPool(ctx context.Context, n proto.SessionTreeNode) (*proto.ExecutionPoolResolveResult, error) {
	if n.DefaultPool == "" {
		return nil, nil
	}
	if _, found := c.host.LookupEffectivePool(ctx, n.DefaultPool); !found {
		return nil, nil
	}
	res, err := c.host.ResolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
		Pool: n.DefaultPool, StickyMachine: n.MachineID, AllowedMachines: []string{n.MachineID},
	}, c.host.Lang(ctx))
	if err != nil {
		return nil, err
	}
	if res.Kind == proto.ExecutionPoolNode && res.Verdict.Level != proto.CombinationBlocked && res.Machine == n.MachineID && !res.Saturated {
		return &res, nil
	}
	return nil, nil
}

// ContinuationStartParams builds the RPC parameters for starting continuation node n.
func (c *Component) ContinuationStartParams(ctx context.Context, m assistantwire.Device, n proto.SessionTreeNode, op assistantwire.SessionTreeLaunchOperation) (json.RawMessage, error) {
	pool, err := c.continuationPool(ctx, n)
	if err != nil {
		return nil, err
	}
	return c.host.StartParams(ctx, m, n, proto.SessionTreeSpawnRequest{}, pool, op)
}

// DispatchContinuation dispatches continuation node n through DispatchReservedLaunch.
func (c *Component) DispatchContinuation(ctx context.Context, m assistantwire.Device, n proto.SessionTreeNode, op assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error) {
	pool, err := c.continuationPool(ctx, n)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	return c.host.DispatchReservedLaunch(ctx, m, n, n, proto.SessionTreeSpawnRequest{}, pool, op)
}

func (c *Component) nodeBusy(sess proto.Session) bool {
	return c.host.RuntimeSessionBusy(sess) || sess.PendingInteractions != 0
}

func (c *Component) liveFleetSessions() []proto.Session {
	var out []proto.Session
	seen := map[sessiontree.NodeKey]bool{}
	add := func(machine string, list []proto.Session) {
		for _, item := range list {
			if item.IsDeleted() || item.Assistant || item.SessionID == "" {
				continue
			}
			if item.MachineID == "" {
				item.MachineID = machine
			}
			k := sessiontree.NodeKey{MachineID: item.MachineID, SessionID: item.SessionID}
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, item)
		}
	}
	for _, mid := range c.host.FleetMachineIDs() {
		add(mid, c.host.DecoratedSessions(mid))
	}
	if len(out) == 0 {
		for machine, list := range c.host.FleetShownSessions() {
			add(machine, list)
		}
	}
	return out
}

func (c *Component) registerRoutes(k seam.Kernel) {
	k.Route(seam.NewRoute("POST /api/v1/sessions/tree/handover", func(w http.ResponseWriter, r *http.Request) {
		var req proto.SessionTreeHandoverRequest
		var tooLarge *http.MaxBytesError
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<17)).Decode(&req); err != nil {
			if errors.As(err, &tooLarge) {
				apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit))
				return
			}
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		node, err := c.CompleteHandover(r.Context(), req, time.Time{})
		if err != nil {
			apierr.Write(w, httpStatus(err), err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"node": node})
	}))
}

func httpStatus(err error) int {
	switch {
	case errors.Is(err, sessiontree.ErrNodeNotFound), errors.Is(err, sessiontree.ErrParentNotFound):
		return http.StatusNotFound
	case errors.Is(err, sessiontree.ErrDuplicateNode), errors.Is(err, sessiontree.ErrParentTerminal),
		errors.Is(err, sessiontree.ErrConcurrencyExceeded), errors.Is(err, sessiontree.ErrMachineLiveCapExceeded),
		errors.Is(err, sessiontree.ErrCycleDetected), errors.Is(err, sessiontree.ErrInvalidState):
		return http.StatusConflict
	case errors.Is(err, sessiontree.ErrPolicyEscalation), errors.Is(err, sessiontree.ErrMaxDepthExceeded),
		errors.Is(err, sessiontree.ErrWorkspaceViolation), errors.Is(err, sessiontree.ErrAutoCommitForbidden):
		return http.StatusForbidden
	case errors.Is(err, sessiontree.ErrInvalidRef), errors.Is(err, sessiontree.ErrInvalidKind),
		errors.Is(err, sessiontree.ErrInvalidDirectory):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

func newStartSessionID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("assistant: cannot make a start session id: %v", err))
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func listGraphTreeNodes(ctx context.Context, g nodegraph.Reader) ([]proto.SessionTreeNode, error) {
	gnodes, err := g.ListNodes(ctx, nodegraphwire.NodeFilter{})
	if err != nil {
		return nil, err
	}
	out := make([]proto.SessionTreeNode, 0, len(gnodes))
	for _, gn := range gnodes {
		if n, ok := nodegraph.SessionTreeNodeFromGraphNode(gn); ok {
			out = append(out, n)
		}
	}
	return out, nil
}

func getGraphTreeNode(ctx context.Context, g nodegraph.Reader, machine, session string) (*proto.SessionTreeNode, error) {
	gn, err := g.GetNode(ctx, nodegraphwire.SessionNodeID(machine, session))
	if err != nil || gn == nil {
		return nil, err
	}
	n, ok := nodegraph.SessionTreeNodeFromGraphNode(*gn)
	if !ok {
		return nil, nil
	}
	return &n, nil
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

type handoverSubscriber struct {
	comp *Component
}

func (handoverSubscriber) Name() string { return "treehandover" }

func (s handoverSubscriber) OnGraphEvent(ctx context.Context, ev nodegraphwire.Event) {
	if ev.Kind == nodegraphwire.TurnSettled && ev.NodeID.Kind == nodegraphwire.KindSession {
		g := s.comp.host.Graph()
		if g == nil {
			return
		}
		n, err := getGraphTreeNode(ctx, g, string(ev.NodeID.Scope), string(ev.NodeID.Entity))
		if err != nil || n == nil || !n.HandoverPending || n.Hibernated || n.Hibernating || n.State.Terminal() {
			return
		}
		handle := cmp.Or(n.ResumeHandle, n.SessionID)
		for _, ls := range s.comp.liveFleetSessions() {
			if ls.MachineID == n.MachineID && ls.SessionID == handle {
				if snapshot, ready := sessiontree.HandoverReply(*n, ls.LastText); ready && !s.comp.nodeBusy(ls) {
					_, _ = s.comp.CompleteHandover(ctx, proto.SessionTreeHandoverRequest{
						Machine: n.MachineID, Session: n.SessionID,
						Snapshot: proto.SessionTreeHandoverSnapshot{NodeRef: n.EntityRef(), State: snapshot},
					}, n.UpdatedAt)
				}
				return
			}
		}
	}
}
