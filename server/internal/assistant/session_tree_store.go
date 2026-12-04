package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (b *sessionTreeBook) machineLiveCountLocked(machine string) int {
	count := 0
	for _, n := range b.nodes {
		if sessiontree.RuntimeMachine(n) == machine && n.Depth > 0 && n.ResumeHandle != "" && (!n.Hibernated || n.Hibernating) {
			count++
		}
	}
	return count
}

func (b *sessionTreeBook) SessionTreeGetByHandle(_ context.Context, machine, handle string) (*proto.SessionTreeNode, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.nodeByHandleLocked(machine, handle), nil
}

func (b *sessionTreeBook) nodeByHandleLocked(machine, handle string) *proto.SessionTreeNode {
	var latest *proto.SessionTreeNode
	for _, n := range b.nodes {
		if (n.MachineID == machine || sessiontree.RuntimeMachine(n) == machine) && n.ResumeHandle == handle && handle != "" &&
			(latest == nil || n.UpdatedAt.After(latest.UpdatedAt) || n.UpdatedAt.Equal(latest.UpdatedAt) && n.SessionID < latest.SessionID) {
			latest = &n
		}
	}
	return latest
}

func (b *sessionTreeBook) SessionTreeObserveRegisteredSessions(_ context.Context, machine string, live []string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, session := range live {
		key := sessiontree.NodeKey{MachineID: machine, SessionID: session}
		n, ok := b.nodes[key]
		if ok && !n.Observed && n.Hibernated && !n.Hibernating && n.ResumeHandle == "" && !n.State.Terminal() && !sessiontree.IsProjectSessionID(n.SessionID) {
			n.Hibernated, n.ResumeHandle, n.UpdatedAt = false, session, time.Now().UTC()
			b.nodes[key] = n
		}
	}
	return nil
}

func (b *sessionTreeBook) SessionTreeClaimResume(_ context.Context, node proto.SessionTreeNode, cap int, launch ...assistantwire.SessionTreeLaunchReservation) (proto.SessionTreeNode, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := sessiontree.KeyOf(node)
	cur := b.nodes[key]
	if err := sessiontree.CheckResume(cur, node.UpdatedAt); err != nil {
		return proto.SessionTreeNode{}, err
	}
	if cur.Depth > 0 && b.machineLiveCountLocked(sessiontree.RuntimeMachine(node)) >= cap {
		return proto.SessionTreeNode{}, sessiontree.ErrMachineLiveCapExceeded
	}
	if err := sessiontree.CheckResumeBudget(b.listByRootLocked(cur.RootMachineID, cur.RootSessionID), cur); err != nil {
		return proto.SessionTreeNode{}, err
	}
	cur.Hibernated, cur.Hibernating, cur.UpdatedAt = false, true, time.Now().UTC()
	if cur.Kind == proto.SessionTreeKindProject && cur.ResumeHandle == "" {
		cur.RuntimeMachine = wireids.MachineID(sessiontree.RuntimeMachine(node))
	}
	if len(launch) != 0 {
		res := launch[0]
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
				return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
			}
			if _, exists := b.launches[res.OperationID]; exists {
				return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
			}
			cur.Hibernating, cur.ResumeHandle = false, res.Target.String()
			b.launches[res.OperationID] = assistantwire.SessionTreeLaunchOperation{
				OperationID: res.OperationID, MachineID: wireids.MachineID(cur.MachineID), SessionID: wireids.SessionID(cur.SessionID),
				Target: res.Target, Phase: assistantwire.SessionTreeLaunchReserved, CreatedAt: cur.UpdatedAt,
			}
			b.launchBriefs[res.OperationID] = res.Brief
		}
	}
	b.nodes[key] = cur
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

func (b *sessionTreeBook) SessionTreeDispatchLaunch(_ context.Context, op assistantwire.SessionTreeLaunchOperation, expected time.Time, ws proto.SessionWorkspaceBinding, params ...json.RawMessage) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	stored := b.launches[op.OperationID]
	n := b.nodes[sessiontree.NodeKey{MachineID: op.MachineID.String(), SessionID: op.SessionID.String()}]
	if stored.Phase != assistantwire.SessionTreeLaunchReserved || n.State.Terminal() || sessiontree.CheckRuntimeVersion(n, expected) != nil {
		return sessiontree.ErrInvalidState
	}
	if len(params) != 0 {
		stored.StartParams = params[0]
	} else if len(op.StartParams) != 0 {
		stored.StartParams = op.StartParams
	}
	stored.Phase = assistantwire.SessionTreeLaunchDispatched
	b.launches[op.OperationID] = stored
	n.Workspace.Path, n.Workspace.Branch = ws.Path, ws.Branch
	n.UpdatedAt = time.Now().UTC()
	b.nodes[sessiontree.NodeKey{MachineID: op.MachineID.String(), SessionID: op.SessionID.String()}] = n
	return nil
}

func (b *sessionTreeBook) SessionTreeFinishLaunch(_ context.Context, op assistantwire.SessionTreeLaunchOperation, handle, failure string) (proto.SessionTreeNode, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	stored := b.launches[op.OperationID]
	n := b.nodes[sessiontree.NodeKey{MachineID: op.MachineID.String(), SessionID: op.SessionID.String()}]
	if stored.Phase == assistantwire.SessionTreeLaunchStarted || stored.Phase == assistantwire.SessionTreeLaunchFailed {
		return n, nil
	}
	if stored.Phase != op.Phase || stored.OperationID == "" || handle != "" && stored.Phase != assistantwire.SessionTreeLaunchDispatched {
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
				nextState, err := sessiontree.ResumeState(n, launchStartParamsHasPrompt(stored.StartParams))
				if err != nil {
					return proto.SessionTreeNode{}, err
				}
				n.State = nextState
			}
		}
		n.UpdatedAt = time.Now().UTC()
		stored.StartParams = nil
		b.launches[op.OperationID] = stored
		b.nodes[sessiontree.KeyOf(n)] = n
		return n, nil
	}
	if n.PredecessorRef != "" {
		n = b.finishSessionTreeContinuationLocked(n, handle != "")
	}
	if handle == "" {
		stored.Phase = assistantwire.SessionTreeLaunchFailed
		if !n.State.Terminal() {
			if sessiontree.IsProjectSessionID(n.SessionID) {
				n.Hibernated = true
			} else {
				n.State = proto.SessionTreeStateFailed
			}
		}
	} else if !n.State.Terminal() {
		b.putBriefLocked(sessiontree.RuntimeMachine(n), handle, n.SessionID, b.launchBriefs[op.OperationID])
	}
	delete(b.launchBriefs, op.OperationID)
	stored.StartParams = nil
	b.launches[op.OperationID] = stored
	n.ResumeHandle, n.LastError, n.UpdatedAt = handle, failure, time.Now().UTC()
	b.nodes[sessiontree.NodeKey{MachineID: op.MachineID.String(), SessionID: op.SessionID.String()}] = n
	return n, nil
}

func launchStartParamsHasPrompt(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var payload struct {
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false
	}
	return strings.TrimSpace(payload.Prompt) != ""
}

func (b *sessionTreeBook) finishSessionTreeContinuationLocked(next proto.SessionTreeNode, started bool) proto.SessionTreeNode {
	oldID, _ := strings.CutPrefix(string(next.PredecessorRef), string(proto.SessionEntityRef(next.MachineID, "")))
	key := sessiontree.NodeKey{MachineID: next.MachineID, SessionID: oldID}
	old := b.nodes[key]
	if old.SuccessorRef == next.EntityRef() && !old.HandoverPending && old.State == proto.SessionTreeStateCompleted {
		// Pre-upgrade origin/core already completed old and moved its children in SessionTreeContinueNode.
		return next
	}
	if old.SuccessorRef != next.EntityRef() || !old.HandoverPending {
		return next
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
		b.nodes[key] = old
		return next
	}
	old.State = proto.SessionTreeStateCompleted
	b.nodes[key] = old
	for k, child := range b.nodes {
		if k == key || k == sessiontree.KeyOf(next) {
			continue
		}
		if child.ParentMachineID == old.MachineID && child.ParentSessionID == old.SessionID {
			child.ParentSessionID = next.SessionID
			child.UpdatedAt = old.UpdatedAt
		}
		if old.Depth == 0 && child.RootMachineID == old.MachineID && child.RootSessionID == old.SessionID {
			child.RootSessionID = next.SessionID
			child.UpdatedAt = old.UpdatedAt
		}
		b.nodes[k] = child
	}
	return next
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
