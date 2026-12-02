package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (s *Service) sessionTreeDevice(ctx context.Context, machine string) (Device, bool) {
	if s.hub == nil && s.devs == nil {
		return Device{}, false
	}
	return s.device(ctx, machine)
}

func (s *Service) verifiedSessionTreeWorktree(ctx context.Context, n proto.SessionTreeNode) (string, error) {
	path := strings.TrimSpace(n.Workspace.Path)
	if path == "" || n.Workspace.Mode != proto.WorkspaceModeIsolatedWorktree {
		return "", sessiontree.ErrWorkspaceViolation
	}
	var status proto.WorktreeStatus
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := s.call(ctx, n.MachineID, "worktree.status", map[string]any{"cwd": path, "kind": n.Workspace.EngineKind}, &status); err != nil {
		return "", fmt.Errorf("%w: %v", sessiontree.ErrWorkspaceViolation, err)
	}
	if !status.Worktree || !status.Ours || status.Path == "" || status.Root == "" || proto.NodeClean(status.Path) == proto.NodeClean(status.Root) {
		return "", sessiontree.ErrWorkspaceViolation
	}
	return status.Path, nil
}

func sessionTreeOperationID(parts ...string) assistantwire.SessionTreeOperationID {
	data, _ := json.Marshal(parts)
	return assistantwire.SessionTreeOperationID(fmt.Sprintf("tree-%x", sha256.Sum256(data)))
}

func (s *Service) sessionTreeLaunchResult(ctx context.Context, operationID assistantwire.SessionTreeOperationID) (proto.SessionTreeNode, bool, error) {
	st := s.sessionTreeStore()
	ops, err := st.SessionTreeLaunches(ctx, operationID)
	if err != nil || len(ops) == 0 {
		return proto.SessionTreeNode{}, false, err
	}
	op := ops[0]
	if op.Phase == assistantwire.SessionTreeLaunchDispatched {
		s.reconcileSessionTreeLaunch(ctx, op)
		ops, err = st.SessionTreeLaunches(ctx, operationID)
		if err != nil || len(ops) == 0 {
			return proto.SessionTreeNode{}, true, err
		}
		op = ops[0]
	}
	n, err := st.SessionTreeGet(ctx, op.MachineID.String(), op.SessionID.String())
	if err != nil || n == nil {
		return proto.SessionTreeNode{}, true, cmp.Or(err, sessiontree.ErrNodeNotFound)
	}
	if n.State.Terminal() && n.State != proto.SessionTreeStateCompleted || op.Phase == assistantwire.SessionTreeLaunchFailed {
		return *n, true, fmt.Errorf("%w: child launch ended in state %s", sessiontree.ErrInvalidState, n.State)
	}
	if op.Phase != assistantwire.SessionTreeLaunchStarted {
		return *n, true, fmt.Errorf("%w: child launch is awaiting confirmation", sessiontree.ErrInvalidState)
	}
	return *n, true, nil
}

func (s *Service) reserveAndLaunchSessionTreeChild(ctx context.Context, req proto.SessionTreeSpawnRequest, pool *proto.ExecutionPoolResolveResult, m Device, operationID assistantwire.SessionTreeOperationID, target string) (proto.SessionTreeNode, error) {
	st := s.sessionTreeStore()
	reservation := assistantwire.SessionTreeLaunchReservation{
		OperationID: operationID, Target: wireids.SessionID(target), Brief: buildSessionTreeBrief(req.Prompt, req.Instructions),
		MachineCap: s.sessionTreeRuntimeConfig(ctx).MaxLiveChildrenPerMachine,
	}
	reserved, err := st.SessionTreeSpawnChild(ctx, req, reservation)
	if err != nil {
		if existing, found, oldErr := s.sessionTreeLaunchResult(ctx, operationID); found {
			return existing, oldErr
		}
		return proto.SessionTreeNode{}, err
	}
	op := assistantwire.SessionTreeLaunchOperation{OperationID: operationID, MachineID: wireids.MachineID(reserved.MachineID), SessionID: wireids.SessionID(reserved.SessionID), Target: wireids.SessionID(target), Phase: assistantwire.SessionTreeLaunchReserved}

	planned := reserved
	if planned.Policy.AllowWrite {
		base := planned.Workspace.BaseCWD
		branch := cmp.Or(planned.Workspace.Branch, "worker/"+target)
		wt, err := s.newWorktreeOn(ctx, planned.MachineID, base, branch, planned.Workspace.EngineKind, true)
		if err != nil {
			return s.finishSessionTreeLaunch(ctx, op, "", fmt.Errorf("allocate isolated worktree: %w", err))
		}
		path := strings.TrimSpace(wt.Path)
		if path == "" || path == proto.ExpandHome(base, m.Home) {
			return s.finishSessionTreeLaunch(ctx, op, "", sessiontree.ErrWorkspaceViolation)
		}
		planned.Workspace.Path = path
		planned.Workspace.Branch = cmp.Or(wt.Branch, branch)
	}
	return s.dispatchReservedSessionTreeLaunch(ctx, m, reserved, planned, req, pool, op)
}

func (s *Service) dispatchReservedSessionTreeLaunch(ctx context.Context, m Device, reserved, planned proto.SessionTreeNode, req proto.SessionTreeSpawnRequest, pool *proto.ExecutionPoolResolveResult, op assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error) {
	st := s.sessionTreeStore()
	if planned.Depth > 0 && planned.Policy.AllowWrite {
		path, err := s.verifiedSessionTreeWorktree(ctx, planned)
		if err != nil {
			return s.finishSessionTreeLaunch(ctx, op, "", err)
		}
		planned.Workspace.Path = path
	}
	if err := st.SessionTreeDispatchLaunch(ctx, op, reserved.UpdatedAt, planned.Workspace); err != nil {
		return s.finishSessionTreeLaunch(ctx, op, "", err)
	}
	op.Phase = assistantwire.SessionTreeLaunchDispatched
	launched, err := s.launchSessionTreeAgent(ctx, m, planned, req, pool, op)
	if startResultUnknown(err) || sendUnknown(err) {
		return proto.SessionTreeNode{}, err
	}
	if err != nil {
		return s.finishSessionTreeLaunch(ctx, op, "", err)
	}
	if launched.SessionID == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: child launch is awaiting confirmation", sessiontree.ErrInvalidState)
	}
	return s.finishSessionTreeLaunch(ctx, op, launched.SessionID, nil)
}

func (s *Service) finishSessionTreeLaunch(ctx context.Context, op assistantwire.SessionTreeLaunchOperation, handle string, failure error) (proto.SessionTreeNode, error) {
	st := s.sessionTreeStore()
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var message string
	if failure != nil {
		message = clip(oneLine(failure.Error()), 300)
	}
	n, err := st.SessionTreeFinishLaunch(keep, op, handle, message)
	if err != nil || failure != nil {
		return n, cmp.Or(err, failure)
	}
	if n.State.Terminal() {
		return n, sessiontree.ErrInvalidState
	}
	if sess, ok := s.sessionTreeLiveSession(keep, n.MachineID, handle); ok {
		s.DrainSessionTreeBriefs(keep, n.MachineID, []proto.Session{sess})
	}
	return n, nil
}

func (s *Service) reconcileSessionTreeLaunch(ctx context.Context, op assistantwire.SessionTreeLaunchOperation) {
	st := s.sessionTreeStore()
	if op.Phase == assistantwire.SessionTreeLaunchReserved {
		n, err := st.SessionTreeGet(ctx, op.MachineID.String(), op.SessionID.String())
		if err != nil || n == nil {
			return
		}
		if n.PredecessorRef != "" && !n.State.Terminal() {
			if m, ok := s.sessionTreeDevice(ctx, n.MachineID); ok && m.Reachable {
				_, _ = s.dispatchSessionTreeContinuation(ctx, m, *n, op)
			}
			return
		}
		if n.State.Terminal() || time.Since(op.CreatedAt) > agentStartTimeout {
			_, _ = st.SessionTreeFinishLaunch(ctx, op, "", "Child launch stopped before dispatch.")
		}
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var status proto.StartStatus
	if err := s.call(ctx, op.MachineID.String(), proto.MethodStartStatus, proto.StartStatusParams{OpID: proto.StartOpID(op.OperationID)}, &status); err != nil {
		return
	}
	if status.State == proto.StartStatusStarted && status.SessionID != "" {
		if n, err := st.SessionTreeFinishLaunch(ctx, op, string(status.SessionID), ""); err == nil && !n.State.Terminal() {
			s.syncSessionTreeFoldLink(n)
			if sess, ok := s.sessionTreeLiveSession(ctx, n.MachineID, n.ResumeHandle); ok {
				s.DrainSessionTreeBriefs(ctx, n.MachineID, []proto.Session{sess})
			}
			s.broadcastSessionTreeChanged(ctx)
		}
	}
}

func (s *Service) reconcileSessionTreeLaunches(ctx context.Context) {
	ops, err := s.sessionTreeStore().SessionTreeLaunches(ctx, "")
	if err != nil {
		return
	}
	for _, op := range ops {
		s.reconcileSessionTreeLaunch(ctx, op)
	}
}
