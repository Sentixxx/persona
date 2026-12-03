package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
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
	params, err := s.sessionTreeStartParams(ctx, m, planned, req, pool, op)
	if err != nil {
		return s.finishSessionTreeLaunch(ctx, op, "", err)
	}
	if err := st.SessionTreeDispatchLaunch(ctx, op, reserved.UpdatedAt, planned.Workspace, params); err != nil {
		return s.finishSessionTreeLaunch(ctx, op, "", err)
	}
	op.Phase, op.StartParams = assistantwire.SessionTreeLaunchDispatched, params
	return s.sendDispatchedSessionTreeLaunch(ctx, m, planned, op)
}

func (s *Service) sendDispatchedSessionTreeLaunch(ctx context.Context, m Device, planned proto.SessionTreeNode, op assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error) {
	launched, err := s.launchSessionTreeAgent(ctx, m, planned, op)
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
	if sess, ok := s.sessionTreeLiveSession(keep, sessiontree.RuntimeMachine(n), handle); ok {
		s.DrainSessionTreeBriefs(keep, sessiontree.RuntimeMachine(n), []proto.Session{sess})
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
			if m, ok := s.sessionTreeDevice(ctx, sessiontree.RuntimeMachine(*n)); ok && m.Reachable {
				_, _ = s.dispatchSessionTreeContinuation(ctx, m, *n, op)
			}
			return
		}
		if n.State.Terminal() || time.Since(op.CreatedAt) > agentStartTimeout {
			_, _ = st.SessionTreeFinishLaunch(ctx, op, "", "Child launch stopped before dispatch.")
		}
		return
	}
	machine := op.MachineID.String()
	if sessiontree.IsProjectSessionID(op.SessionID.String()) {
		n, err := st.SessionTreeGet(ctx, machine, op.SessionID.String())
		if err != nil || n == nil {
			return
		}
		machine = sessiontree.RuntimeMachine(*n)
	}
	statusCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	var status proto.StartStatus
	err := s.call(statusCtx, machine, proto.MethodStartStatus, proto.StartStatusParams{OpID: proto.StartOpID(op.OperationID)}, &status)
	cancel()
	if err != nil {
		return
	}
	if status.State == proto.StartStatusUnknown {
		s.retryUnknownSessionTreeLaunch(ctx, op)
		return
	}
	if status.State == proto.StartStatusStarted && status.SessionID != "" {
		if n, err := st.SessionTreeFinishLaunch(ctx, op, string(status.SessionID), ""); err == nil && !n.State.Terminal() {
			s.syncSessionTreeFoldLink(n)
			if sess, ok := s.sessionTreeLiveSession(ctx, sessiontree.RuntimeMachine(n), n.ResumeHandle); ok {
				s.DrainSessionTreeBriefs(ctx, sessiontree.RuntimeMachine(n), []proto.Session{sess})
			}
			s.broadcastSessionTreeChanged(ctx)
		}
	}
}

func (s *Service) retryUnknownSessionTreeLaunch(ctx context.Context, op assistantwire.SessionTreeLaunchOperation) {
	n, err := s.sessionTreeStore().SessionTreeGet(ctx, op.MachineID.String(), op.SessionID.String())
	if err != nil || n == nil || n.State.Terminal() {
		return
	}
	project := sessiontree.IsProjectSessionID(n.SessionID)
	if project {
		if err := s.requireActiveProjectNode(ctx, *n); err != nil {
			if errors.Is(err, sessiontree.ErrInvalidState) {
				_, _ = s.finishSessionTreeLaunch(ctx, op, "", err)
			}
			return
		}
	}
	m, ok := s.sessionTreeDevice(ctx, sessiontree.RuntimeMachine(*n))
	if !ok || !m.Reachable {
		return
	}
	if len(op.StartParams) == 0 {
		// Older project launches used a fixed request shape. A worker's
		// original launcher and model cannot be reconstructed from its node.
		if !project {
			return
		}
		pool, err := s.projectManagerPool(ctx, m, *n)
		if err != nil {
			_, _ = s.finishSessionTreeLaunch(ctx, op, "", err)
			return
		}
		op.StartParams, err = s.sessionTreeStartParams(ctx, m, *n, proto.SessionTreeSpawnRequest{}, pool, op)
		if err != nil {
			_, _ = s.finishSessionTreeLaunch(ctx, op, "", err)
			return
		}
	}
	if n.Depth > 0 && n.Policy.AllowWrite {
		if _, err := s.verifiedSessionTreeWorktree(ctx, *n); err != nil {
			return
		}
	}
	if started, err := s.sendDispatchedSessionTreeLaunch(ctx, m, *n, op); err == nil {
		s.syncSessionTreeFoldLink(started)
		s.broadcastSessionTreeChanged(ctx)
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
