package sessiontreecomp

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (b *sessionTreeBook) SessionTreeGetByHandle(ctx context.Context, machine, handle string) (*proto.SessionTreeNode, error) {
	return getGraphTreeNodeByHandle(ctx, b.nodeGraph(), machine, handle)
}

func (b *sessionTreeBook) SessionTreeObserveRegisteredSessions(ctx context.Context, machine string, live []string) error {
	g := b.nodeGraph()
	rootKey, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return err
	}
	for _, session := range live {
		key := sessiontree.NodeKey{MachineID: machine, SessionID: session}
		cur, err := getGraphTreeNode(ctx, g, key.MachineID, key.SessionID)
		if err != nil || cur == nil {
			continue
		}
		n := *cur
		if !n.Observed && n.Hibernated && !n.Hibernating && n.ResumeHandle == "" && !n.State.Terminal() && !sessiontree.IsProjectSessionID(n.SessionID) {
			n.Hibernated, n.ResumeHandle, n.UpdatedAt = false, session, time.Now().UTC()
			if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, key == rootKey)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *sessionTreeBook) failPendingLaunches(machine, session string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, op := range b.launches {
		if op.MachineID.String() == machine && op.SessionID.String() == session &&
			(op.Phase == assistantwire.SessionTreeLaunchReserved || op.Phase == assistantwire.SessionTreeLaunchDispatched) {
			op.Phase = assistantwire.SessionTreeLaunchFailed
			b.launches[id] = op
		}
	}
}

func (b *sessionTreeBook) SessionTreeClaimResume(ctx context.Context, node proto.SessionTreeNode, cap int, launch ...assistantwire.SessionTreeLaunchReservation) (proto.SessionTreeNode, error) {
	b.opMu.Lock()
	defer b.opMu.Unlock()
	g := b.nodeGraph()
	rootKey, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	allNodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	key := sessiontree.KeyOf(node)
	cur := allNodes[key]
	if err := sessiontree.CheckResume(cur, node.UpdatedAt); err != nil {
		return proto.SessionTreeNode{}, err
	}
	nodesList := slices.Collect(maps.Values(allNodes))
	if cur.Depth > 0 && machineLiveCountFromNodes(nodesList, sessiontree.RuntimeMachine(node)) >= cap {
		return proto.SessionTreeNode{}, sessiontree.ErrMachineLiveCapExceeded
	}
	if err := sessiontree.CheckResumeBudget(filterNodesByRoot(nodesList, cur.RootMachineID, cur.RootSessionID), cur); err != nil {
		return proto.SessionTreeNode{}, err
	}
	cur.Hibernated, cur.Hibernating, cur.UpdatedAt = false, true, time.Now().UTC()
	if cur.Kind == proto.SessionTreeKindProject && cur.ResumeHandle == "" {
		cur.RuntimeMachine = wireids.MachineID(sessiontree.RuntimeMachine(node))
	}
	if len(launch) != 0 {
		res := launch[0]
		b.mu.Lock()
		if b.launches == nil {
			b.launches = make(map[assistantwire.SessionTreeOperationID]assistantwire.SessionTreeLaunchOperation)
			b.launchBriefs = make(map[assistantwire.SessionTreeOperationID]string)
		}
		if res.Resume {
			b.launches[res.OperationID] = assistantwire.SessionTreeLaunchOperation{
				OperationID: res.OperationID, MachineID: wireids.MachineID(cur.MachineID), SessionID: wireids.SessionID(cur.SessionID),
				Target: res.Target, Phase: assistantwire.SessionTreeLaunchDispatched, CreatedAt: cur.UpdatedAt,
				StartParams: res.StartParams, Resume: true,
			}
		} else {
			if cur.Kind != proto.SessionTreeKindProject || cur.ResumeHandle != "" {
				b.mu.Unlock()
				return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
			}
			if _, exists := b.launches[res.OperationID]; exists {
				b.mu.Unlock()
				return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
			}
			cur.Hibernating, cur.ResumeHandle = false, res.Target.String()
			b.launches[res.OperationID] = assistantwire.SessionTreeLaunchOperation{
				OperationID: res.OperationID, MachineID: wireids.MachineID(cur.MachineID), SessionID: wireids.SessionID(cur.SessionID),
				Target: res.Target, Phase: assistantwire.SessionTreeLaunchReserved, CreatedAt: cur.UpdatedAt,
			}
			b.launchBriefs[res.OperationID] = res.Brief
		}
		b.mu.Unlock()
	}
	if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(cur, key == rootKey)); err != nil {
		return proto.SessionTreeNode{}, err
	}
	return cur, nil
}

func (b *sessionTreeBook) SessionTreeLaunches(_ context.Context, operationID assistantwire.SessionTreeOperationID) ([]assistantwire.SessionTreeLaunchOperation, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []assistantwire.SessionTreeLaunchOperation
	for _, op := range b.launches {
		if operationID == op.OperationID || operationID == "" && (op.Phase == assistantwire.SessionTreeLaunchReserved || op.Phase == assistantwire.SessionTreeLaunchDispatched) {
			out = append(out, op)
		}
	}
	return out, nil
}

func (b *sessionTreeBook) SessionTreeDispatchLaunch(ctx context.Context, op assistantwire.SessionTreeLaunchOperation, expected time.Time, ws proto.SessionWorkspaceBinding, params ...json.RawMessage) error {
	b.opMu.Lock()
	defer b.opMu.Unlock()
	g := b.nodeGraph()
	rootKey, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return err
	}
	key := sessiontree.NodeKey{MachineID: op.MachineID.String(), SessionID: op.SessionID.String()}
	cur, err := getGraphTreeNode(ctx, g, key.MachineID, key.SessionID)
	if err != nil {
		return err
	}
	var n proto.SessionTreeNode
	if cur != nil {
		n = *cur
	}
	b.mu.Lock()
	stored := b.launches[op.OperationID]
	if stored.Phase != assistantwire.SessionTreeLaunchReserved || n.State.Terminal() || sessiontree.CheckRuntimeVersion(n, expected) != nil {
		b.mu.Unlock()
		return sessiontree.ErrInvalidState
	}
	if len(params) != 0 {
		stored.StartParams = params[0]
	} else if len(op.StartParams) != 0 {
		stored.StartParams = op.StartParams
	}
	stored.Phase = assistantwire.SessionTreeLaunchDispatched
	b.launches[op.OperationID] = stored
	b.mu.Unlock()

	n.Workspace.Path, n.Workspace.Branch = ws.Path, ws.Branch
	n.UpdatedAt = time.Now().UTC()
	_, err = g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, key == rootKey))
	return err
}

func (b *sessionTreeBook) SessionTreeFinishLaunch(ctx context.Context, op assistantwire.SessionTreeLaunchOperation, handle, failure string) (proto.SessionTreeNode, error) {
	b.opMu.Lock()
	defer b.opMu.Unlock()
	g := b.nodeGraph()
	rootKey, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	allNodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	key := sessiontree.NodeKey{MachineID: op.MachineID.String(), SessionID: op.SessionID.String()}
	n := allNodes[key]

	b.mu.Lock()
	stored := b.launches[op.OperationID]
	if stored.Phase == assistantwire.SessionTreeLaunchStarted || stored.Phase == assistantwire.SessionTreeLaunchFailed {
		b.mu.Unlock()
		return n, nil
	}
	if stored.Phase != op.Phase || stored.OperationID == "" || handle != "" && stored.Phase != assistantwire.SessionTreeLaunchDispatched {
		b.mu.Unlock()
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	stored.Phase = assistantwire.SessionTreeLaunchStarted
	if stored.Resume {
		n.Hibernating = false
		n.Hibernated = handle == ""
		if handle == "" {
			stored.Phase = assistantwire.SessionTreeLaunchFailed
		} else {
			b.moveBriefLocked(n, handle)
			n.ResumeHandle = handle
			n.HibernatedAt = time.Time{}
			if !n.State.Terminal() {
				n.State = proto.SessionTreeStateActive
			}
		}
		n.UpdatedAt = time.Now().UTC()
		stored.StartParams = nil
		b.launches[op.OperationID] = stored
		b.mu.Unlock()
		if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, key == rootKey)); err != nil {
			return proto.SessionTreeNode{}, err
		}
		return n, nil
	}
	if handle == "" {
		stored.Phase = assistantwire.SessionTreeLaunchFailed
	} else if !n.State.Terminal() {
		b.putBriefLocked(sessiontree.RuntimeMachine(n), handle, n.SessionID, b.launchBriefs[op.OperationID])
	}
	delete(b.launchBriefs, op.OperationID)
	stored.StartParams = nil
	b.launches[op.OperationID] = stored
	b.mu.Unlock()

	var contUpdates []proto.SessionTreeNode
	if n.PredecessorRef != "" {
		n, contUpdates = planSessionTreeContinuation(allNodes, n, handle != "")
	}
	if handle == "" {
		if !n.State.Terminal() {
			if sessiontree.IsProjectSessionID(n.SessionID) {
				n.Hibernated = true
			} else {
				n.State = proto.SessionTreeStateFailed
			}
		}
	}
	n.ResumeHandle, n.LastError, n.UpdatedAt = handle, failure, time.Now().UTC()
	for _, upd := range contUpdates {
		uk := sessiontree.KeyOf(upd)
		if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(upd, uk == rootKey)); err != nil {
			return proto.SessionTreeNode{}, err
		}
		if upd.ParentSessionID != "" {
			_, _ = g.PutConnection(ctx, nodegraphwire.Connection{
				Src:    nodegraphwire.SessionNodeID(upd.MachineID, upd.SessionID),
				Dst:    nodegraphwire.SessionNodeID(upd.ParentMachineID, upd.ParentSessionID),
				Kind:   nodegraphwire.ConnParent,
				Source: nodegraphwire.SourceRuntime,
			})
		}
	}
	if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, key == rootKey)); err != nil {
		return proto.SessionTreeNode{}, err
	}
	return n, nil
}

func planSessionTreeContinuation(allNodes map[sessiontree.NodeKey]proto.SessionTreeNode, next proto.SessionTreeNode, started bool) (proto.SessionTreeNode, []proto.SessionTreeNode) {
	oldID, _ := strings.CutPrefix(string(next.PredecessorRef), string(proto.SessionEntityRef(next.MachineID, "")))
	key := sessiontree.NodeKey{MachineID: next.MachineID, SessionID: oldID}
	old := allNodes[key]
	if old.SuccessorRef == next.EntityRef() && !old.HandoverPending && old.State == proto.SessionTreeStateCompleted {
		return next, nil
	}
	if old.SuccessorRef != next.EntityRef() || !old.HandoverPending {
		return next, nil
	}
	samePosition := old.RootEntityRef() == next.RootEntityRef() && old.Depth == next.Depth &&
		old.ParentMachineID == next.ParentMachineID && old.ParentSessionID == next.ParentSessionID
	if old.Depth == 0 && samePosition {
		next.RootSessionID = next.SessionID
	}
	old.UpdatedAt = time.Now().UTC()
	old.HandoverPending = false
	if !started || !samePosition || old.State.Terminal() || next.State.Terminal() {
		old.SuccessorRef = ""
		next.PredecessorRef = ""
		if started && (!samePosition || old.State.Terminal()) && !next.State.Terminal() {
			next.State = proto.SessionTreeStateCanceled
		}
		return next, []proto.SessionTreeNode{old}
	}
	old.State = proto.SessionTreeStateCompleted
	updates := []proto.SessionTreeNode{old}
	for k, child := range allNodes {
		if k == key || k == sessiontree.KeyOf(next) {
			continue
		}
		changed := false
		if child.ParentMachineID == old.MachineID && child.ParentSessionID == old.SessionID {
			child.ParentSessionID = next.SessionID
			child.UpdatedAt = old.UpdatedAt
			changed = true
		}
		if old.Depth == 0 && child.RootMachineID == old.MachineID && child.RootSessionID == old.SessionID {
			child.RootSessionID = next.SessionID
			child.UpdatedAt = old.UpdatedAt
			changed = true
		}
		if changed {
			updates = append(updates, child)
		}
	}
	return next, updates
}

func (b *sessionTreeBook) pendingHandoverEndpointLocked(n proto.SessionTreeNode) bool {
	if n.HandoverPending {
		return true
	}
	if n.PredecessorRef != "" {
		for _, op := range b.launches {
			if op.MachineID.String() == n.MachineID && op.SessionID.String() == n.SessionID &&
				(op.Phase == assistantwire.SessionTreeLaunchReserved || op.Phase == assistantwire.SessionTreeLaunchDispatched) {
				return true
			}
		}
	}
	return false
}

func (b *sessionTreeBook) moveBriefLocked(node proto.SessionTreeNode, handle string) {
	if handle == "" || handle == node.ResumeHandle {
		return
	}
	machine := sessiontree.RuntimeMachine(node)
	key := sessiontree.NodeKey{MachineID: machine, SessionID: node.ResumeHandle}
	if brief, ok := b.briefs[key]; ok && brief.Node.String() == node.SessionID {
		delete(b.briefs, key)
		brief.Target = wireids.SessionID(handle)
		b.briefs[sessiontree.NodeKey{MachineID: machine, SessionID: handle}] = brief
	}
}

func (b *sessionTreeBook) putBriefLocked(machine, target, node, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	if b.briefs == nil {
		b.briefs = make(map[sessiontree.NodeKey]assistantwire.SessionTreeBrief)
	}
	b.briefs[sessiontree.NodeKey{MachineID: machine, SessionID: target}] = assistantwire.SessionTreeBrief{Machine: wireids.MachineID(machine), Target: wireids.SessionID(target), Node: wireids.SessionID(node), Text: text}
}

func (b *sessionTreeBook) SessionTreeBriefs(_ context.Context, machine string) ([]assistantwire.SessionTreeBrief, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []assistantwire.SessionTreeBrief
	for k, brief := range b.briefs {
		if k.MachineID == machine {
			out = append(out, brief)
		}
	}
	return out, nil
}

func (b *sessionTreeBook) SessionTreeDeleteBrief(_ context.Context, machine, target string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.briefs, sessiontree.NodeKey{MachineID: machine, SessionID: target})
	return nil
}

func (b *sessionTreeBook) SessionTreeAddEvent(_ context.Context, event proto.SessionTreeEvent) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.events = append(b.events, event)
	return nil
}

func (b *sessionTreeBook) SessionTreeReadEvents(_ context.Context, parent, node proto.EntityRef, pages ...assistantwire.SessionTreeEventPage) ([]proto.SessionTreeEvent, int64, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var page assistantwire.SessionTreeEventPage
	if len(pages) > 0 {
		page = pages[0]
	}
	page = page.Normalize()
	out := []proto.SessionTreeEvent{}
	var lastID int64
	hasMore := false
	for i, event := range b.events {
		id := int64(i + 1)
		if id <= page.AfterID {
			continue
		}
		if (parent == "" || event.ParentRef == parent) && (node == "" || event.NodeRef == node) {
			if len(out) == page.Limit {
				hasMore = true
				break
			}
			out = append(out, event)
			lastID = id
		}
	}
	return out, lastID, hasMore, nil
}
