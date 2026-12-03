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
		if cur.Kind != proto.SessionTreeKindProject || cur.ResumeHandle != "" {
			return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
		}
		if b.launches == nil {
			b.launches = make(map[assistantwire.SessionTreeOperationID]assistantwire.SessionTreeLaunchOperation)
			b.launchBriefs = make(map[assistantwire.SessionTreeOperationID]string)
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

func (b *sessionTreeBook) SessionTreeReadEvents(_ context.Context, parent, node proto.EntityRef) ([]proto.SessionTreeEvent, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := []proto.SessionTreeEvent{}
	for _, event := range b.events {
		if (parent == "" || event.ParentRef == parent) && (node == "" || event.NodeRef == node) {
			out = append(out, event)
		}
	}
	return out, nil
}
