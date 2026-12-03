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
	"github.com/nwverse/persona/server/internal/i18n"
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

func (s *Service) sessionTreeLifecycleCapable(ctx context.Context, machine string) bool {
	m, ok := s.sessionTreeDevice(ctx, machine)
	return ok && m.Reachable && m.SessionTreeLifecycle
}

func (s *Service) sessionTreeResumeLauncher(ctx context.Context, machine, handle string) (string, error) {
	if row, ok := s.sessionTreeLiveSession(ctx, machine, handle); ok && row.Launcher != "" {
		return row.Launcher, nil
	}
	var info struct {
		Launcher string `json:"launcher"`
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.call(cctx, machine, "session.info", map[string]string{"session_id": handle}, &info); err != nil {
		return "", err
	}
	return info.Launcher, nil
}

func (s *Service) verifiedSessionTreeWorktree(ctx context.Context, n proto.SessionTreeNode) (string, error) {
	path := strings.TrimSpace(n.Workspace.Path)
	if path == "" || n.Workspace.Mode != proto.WorkspaceModeIsolatedWorktree {
		return "", sessiontree.ErrWorkspaceViolation
	}
	var status proto.WorktreeStatus
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := s.call(ctx, sessiontree.RuntimeMachine(n), "worktree.status", map[string]any{"cwd": path, "kind": n.Workspace.EngineKind}, &status); err != nil {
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

func sessionTreeSpawnID(op assistantwire.SessionTreeOperationID) string {
	id := sha256.Sum256([]byte(op))
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:16])
}

func (s *Service) sessionTreeLaunchResult(ctx context.Context, operationID assistantwire.SessionTreeOperationID, fenced ...bool) (proto.SessionTreeNode, bool, error) {
	st := s.sessionTreeStore()
	ops, err := st.SessionTreeLaunches(ctx, operationID)
	if err != nil || len(ops) == 0 {
		return proto.SessionTreeNode{}, false, err
	}
	op := ops[0]
	held := len(fenced) > 0 && fenced[0]
	if op.Phase == assistantwire.SessionTreeLaunchDispatched && (held || s.sessionTreeRT.lifecycle.TryLock()) {
		s.reconcileSessionTreeLaunch(ctx, op)
		if !held {
			s.sessionTreeRT.lifecycle.Unlock()
		}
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
	s.sessionTreeRT.lifecycle.Lock()
	defer s.sessionTreeRT.lifecycle.Unlock()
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
	return s.sendSessionTreeStart(ctx, m.ID, op)
}

func sessionTreeNodeOperation(op assistantwire.SessionTreeOperationID, writer bool) string {
	if writer {
		return "tree-writer-" + strings.TrimPrefix(string(op), "tree-")
	}
	return string(op)
}

// sendSessionTreeStart sends exactly the arguments committed with the operation.
func (s *Service) sendSessionTreeStart(ctx context.Context, machine string, op assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error) {
	var request struct {
		Writer bool `json:"tree_writer"`
	}
	if err := json.Unmarshal(op.StartParams, &request); err != nil {
		return proto.SessionTreeNode{}, err
	}
	method := DeviceSessionStart
	if request.Writer {
		method = assistantwire.DeviceSessionTreeWriterStart
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartTimeout)
	defer cancel()
	var res struct {
		Session proto.Session `json:"session"`
	}
	err := s.call(sctx, machine, method, op.StartParams, &res)
	if startResultUnknown(err) || sendUnknown(err) {
		return proto.SessionTreeNode{}, err
	}
	if err != nil {
		if request.Writer && (refusedWith(err, "method_not_found") || strings.Contains(err.Error(), "unknown method "+method)) {
			err = errors.New(i18n.T(s.lang(ctx), "rpc-errors.tree_writer_unsupported"))
		}
		return s.finishSessionTreeLaunch(ctx, op, "", err)
	}
	if res.Session.SessionID == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: child start is awaiting confirmation", sessiontree.ErrInvalidState)
	}
	s.sessionTreeRT.mu.Lock()
	s.sessionTreeRT.ensureLocked()
	s.sessionTreeRT.sessionStarted[sessiontree.NodeKey{MachineID: machine, SessionID: res.Session.SessionID}] = time.Now().UTC()
	s.sessionTreeRT.mu.Unlock()
	return s.finishSessionTreeLaunch(ctx, op, res.Session.SessionID, nil)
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
	if !op.Resume && n.PredecessorRef != "" {
		s.syncSessionTreeFoldLink(n)
		if nodes, err := st.SessionTreeListByRoot(keep, n.RootMachineID, n.RootSessionID); err == nil {
			for _, child := range nodes {
				if child.ParentMachineID == n.MachineID && child.ParentSessionID == n.SessionID {
					s.syncSessionTreeFoldLink(child)
				}
			}
		}
		s.recordSessionTreeEvent(keep, proto.SessionTreeEvent{
			Kind: proto.SessionTreeEventHandover, RootRef: n.RootEntityRef(), ParentRef: n.ParentEntityRef(), NodeRef: n.EntityRef(),
			Text: fmt.Sprintf("Handed over %s to %s.", n.PredecessorRef, n.EntityRef()),
		})
		s.broadcastSessionTreeChanged(keep)
	}
	if op.Resume {
		s.syncSessionTreeFoldLink(n)
		s.deliverSessionTreeEvent(keep, n, proto.SessionTreeEvent{
			Kind: proto.SessionTreeEventResumed, RootRef: n.RootEntityRef(), ParentRef: n.ParentEntityRef(), NodeRef: n.EntityRef(),
		})
	} else if sess, ok := s.sessionTreeLiveSession(keep, sessiontree.RuntimeMachine(n), handle); ok {
		s.drainSessionTreeBriefs(keep, sessiontree.RuntimeMachine(n), []proto.Session{sess})
	}
	return n, nil
}

func (s *Service) reconcileSessionTreeLaunch(ctx context.Context, op assistantwire.SessionTreeLaunchOperation) {
	if sessiontree.IsProjectSessionID(op.SessionID.String()) {
		return // Old child-launch operations are retired with the project binding.
	}
	st := s.sessionTreeStore()
	if op.Phase == assistantwire.SessionTreeLaunchReserved {
		n, err := st.SessionTreeGet(ctx, op.MachineID.String(), op.SessionID.String())
		if err != nil || n == nil {
			return
		}
		if n.PredecessorRef != "" && !n.State.Terminal() {
			if m, ok := s.sessionTreeDevice(ctx, sessiontree.RuntimeMachine(*n)); ok && m.Reachable {
				legacy := s.isLegacyCommittedContinuation(ctx, *n)
				if !m.SessionTreeLifecycle && !legacy {
					_, _ = s.finishSessionTreeLaunch(ctx, op, "", sessiontree.ErrInvalidState)
					return
				}
				if m.SessionTreeLifecycle {
					if err := s.ensureSessionTreeContinuationFence(ctx, *n); err != nil {
						if refusedWith(err, "not_retirable") || errors.Is(err, sessiontree.ErrInvalidState) {
							_, _ = s.finishSessionTreeLaunch(ctx, op, "", err)
						}
						return
					}
				}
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
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	var status proto.StartStatus
	var req struct {
		OperationID string `json:"op_id"`
	}
	_ = json.Unmarshal(op.StartParams, &req)
	callErr := s.call(probe, machine, proto.MethodStartStatus, map[string]any{
		"op_id": cmp.Or(req.OperationID, string(op.OperationID)), "tree_target": op.Target,
	}, &status)
	cancel()
	if callErr != nil {
		return
	}
	var n proto.SessionTreeNode
	var err error
	switch status.State {
	case proto.StartStatusStarted:
		if status.SessionID == "" {
			return
		}
		n, err = s.finishSessionTreeLaunch(ctx, op, string(status.SessionID), nil)
	case assistantwire.SessionTreeStartRefused:
		n, err = s.finishSessionTreeLaunch(ctx, op, "", errors.New("The node refused the session start."))
	case assistantwire.SessionTreeStartAbsent:
		node, getErr := st.SessionTreeGet(ctx, op.MachineID.String(), op.SessionID.String())
		if getErr != nil || node == nil {
			return
		}
		if node.PredecessorRef != "" {
			if err := s.ensureSessionTreeContinuationFence(ctx, *node); err != nil {
				if refusedWith(err, "not_retirable") || errors.Is(err, sessiontree.ErrInvalidState) {
					_, _ = s.finishSessionTreeLaunch(ctx, op, "", err)
				}
				return
			}
			if len(op.StartParams) == 0 && !node.State.Terminal() {
				if m, ok := s.sessionTreeDevice(ctx, machine); ok && m.Reachable {
					params, perr := s.continuationStartParams(ctx, m, *node, op)
					if perr != nil {
						_, _ = s.finishSessionTreeLaunch(ctx, op, "", perr)
						return
					}
					op.StartParams = params
				}
			}
		}
		if node.Depth > 0 && node.Policy.AllowWrite {
			if _, werr := s.verifiedSessionTreeWorktree(ctx, *node); werr != nil {
				return
			}
		}
		if len(op.StartParams) == 0 || node.State.Terminal() {
			n, err = s.finishSessionTreeLaunch(ctx, op, "", errors.New("The session start did not reach the node."))
		} else {
			n, err = s.sendSessionTreeStart(ctx, machine, op)
		}
	case proto.StartStatusUnknown:
		m, ok := s.sessionTreeDevice(ctx, machine)
		if !ok || !m.Reachable || m.SessionTreeLifecycle {
			return
		}
		live, found := s.sessionTreeLiveSession(ctx, machine, op.Target.String())
		if found && live.Status != proto.StatusOffline && !stoppedAgent(live) && live.Status != proto.StatusUnknown && live.Status != "" {
			n, err = s.finishSessionTreeLaunch(ctx, op, live.SessionID, nil)
		} else if time.Since(op.CreatedAt) < 2*agentStartTimeout {
			return
		} else if op.Resume {
			if !found || live.Status != proto.StatusOffline && !stoppedAgent(live) {
				return
			}
			n, err = s.finishSessionTreeLaunch(ctx, op, "", errors.New("The session is still stopped."))
		} else {
			// Older nodes deduplicate new starts by op_id. Reuse the persisted request.
			node, fetchErr := st.SessionTreeGet(ctx, op.MachineID.String(), op.SessionID.String())
			if fetchErr != nil || node == nil {
				return
			}
			if node.PredecessorRef != "" {
				// An older node may still be starting this continuation. Wait for a
				// receipt or an upgrade that can confirm the predecessor's fence.
				return
			}
			if node.State.Terminal() || len(op.StartParams) == 0 {
				n, err = s.finishSessionTreeLaunch(ctx, op, "", errors.New("The session start is no longer pending."))
			} else {
				n, err = s.sendSessionTreeStart(ctx, machine, op)
			}
		}
	default:
		return
	}
	if err == nil {
		s.syncSessionTreeFoldLink(n)
	}
	s.broadcastSessionTreeChanged(ctx)
}

func (s *Service) reconcileSessionTreeLaunches(ctx context.Context) {
	ops, err := s.sessionTreeStore().SessionTreeLaunches(ctx, "")
	if err != nil {
		return
	}
	for _, op := range ops {
		s.sessionTreeRT.lifecycle.Lock()
		current, err := s.sessionTreeStore().SessionTreeLaunches(ctx, op.OperationID)
		if err == nil && len(current) != 0 && current[0].Phase == op.Phase {
			s.reconcileSessionTreeLaunch(ctx, current[0])
		}
		s.sessionTreeRT.lifecycle.Unlock()
	}
}

// sessionTreeLaunchSettled is checked with the lifecycle lock held through the handover claim.
func (s *Service) sessionTreeLaunchSettled(ctx context.Context, n proto.SessionTreeNode) bool {
	if n.Depth > 0 && n.ResumeHandle == "" {
		return false
	}
	ops, err := s.sessionTreeStore().SessionTreeLaunches(ctx, "")
	if err != nil {
		return false
	}
	for _, op := range ops {
		if op.MachineID.String() == n.MachineID && op.SessionID.String() == n.SessionID {
			return false
		}
	}
	return true
}

// Ordinary Resume also consumes the tree's worktree binding for pre-upgrade writers.
func (s *Service) prepareRegularTreeResume(ctx context.Context, machine, id string, params map[string]any) error {
	n, err := s.findSessionTreeNode(ctx, s.canonical(machine), id)
	if err != nil || n == nil {
		return err
	}
	if n.Hibernating || n.SuccessorRef != "" || n.HandoverPending && n.Hibernated {
		return i18n.Err("rpc-errors.tree_handover_pending")
	}
	if token := sessionTreeHandoverFence(*n); token != "" {
		params["tree_handover_release"] = token
	}
	params["resume_session_id"] = cmp.Or(n.ResumeHandle, id)
	if n.Depth > 0 && n.Policy.AllowWrite {
		if !s.sessionTreeLifecycleCapable(ctx, n.MachineID) {
			return i18n.Err("rpc-errors.tree_writer_unsupported")
		}
		cwd, err := s.verifiedSessionTreeWorktree(ctx, *n)
		if err != nil {
			return err
		}
		params["cwd"], params["tree_writer_path"], params["worktree_engine"] = cwd, cwd, n.Workspace.EngineKind
		delete(params, "launcher")
		delete(params, "model")
		delete(params, "effort")
		launcher, err := s.sessionTreeResumeLauncher(ctx, n.MachineID, cmp.Or(n.ResumeHandle, id))
		if err != nil {
			return err
		}
		if err := s.launcherScopeErr(ctx, n.MachineID, launcher); err != nil {
			return err
		}
		applySessionTreePermission(params, true)
	}
	return nil
}
