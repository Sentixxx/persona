package sessiontreecomp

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
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (c *Component) sessionTreeDevice(ctx context.Context, machine string) (assistantwire.Device, bool) {
	if !c.host.HasHub() && !c.host.HasDevs() {
		return assistantwire.Device{}, false
	}
	return c.host.Device(ctx, machine)
}

func (c *Component) sessionTreeLifecycleCapable(ctx context.Context, machine string) bool {
	m, ok := c.sessionTreeDevice(ctx, machine)
	return ok && m.Reachable && m.SessionTreeLifecycle
}

func (c *Component) sessionTreeResumeLauncher(ctx context.Context, machine, handle string) (string, error) {
	if row, ok := c.sessionTreeLiveSession(ctx, machine, handle); ok && row.Launcher != "" {
		return row.Launcher, nil
	}
	var info struct {
		Launcher string `json:"launcher"`
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := c.host.Call(cctx, machine, "session.info", map[string]string{"session_id": handle}, &info); err != nil {
		return "", err
	}
	return info.Launcher, nil
}

func (c *Component) verifiedSessionTreeWorktree(ctx context.Context, n proto.SessionTreeNode) (string, error) {
	path := strings.TrimSpace(n.Workspace.Path)
	if path == "" || n.Workspace.Mode != proto.WorkspaceModeIsolatedWorktree {
		return "", sessiontree.ErrWorkspaceViolation
	}
	var status proto.WorktreeStatus
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := c.host.Call(ctx, sessiontree.RuntimeMachine(n), "worktree.status", map[string]any{"cwd": path, "kind": n.Workspace.EngineKind}, &status); err != nil {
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

func (c *Component) sessionTreeLaunchResult(ctx context.Context, operationID assistantwire.SessionTreeOperationID, fenced ...bool) (proto.SessionTreeNode, bool, error) {
	st := c.sessionTreeStore()
	ops, err := st.SessionTreeLaunches(ctx, operationID)
	if err != nil || len(ops) == 0 {
		return proto.SessionTreeNode{}, false, err
	}
	op := ops[0]
	held := len(fenced) > 0 && fenced[0]
	if op.Phase == assistantwire.SessionTreeLaunchDispatched && (held || c.rt.lifecycle.TryLock()) {
		c.reconcileSessionTreeLaunch(ctx, op)
		if !held {
			c.rt.lifecycle.Unlock()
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

func (c *Component) reserveAndLaunchSessionTreeChild(ctx context.Context, req proto.SessionTreeSpawnRequest, pool *proto.ExecutionPoolResolveResult, m assistantwire.Device, operationID assistantwire.SessionTreeOperationID, target string) (proto.SessionTreeNode, error) {
	st := c.sessionTreeStore()
	reservation := assistantwire.SessionTreeLaunchReservation{
		OperationID: operationID, Target: wireids.SessionID(target), Brief: buildSessionTreeBrief(req.Prompt, req.Instructions),
		MachineCap: c.sessionTreeRuntimeConfig(ctx).MaxLiveChildrenPerMachine,
	}
	reserved, err := st.SessionTreeSpawnChild(ctx, req, reservation)
	if err != nil {
		if existing, found, oldErr := c.sessionTreeLaunchResult(ctx, operationID); found {
			return existing, oldErr
		}
		return proto.SessionTreeNode{}, err
	}
	op := assistantwire.SessionTreeLaunchOperation{OperationID: operationID, MachineID: wireids.MachineID(reserved.MachineID), SessionID: wireids.SessionID(reserved.SessionID), Target: wireids.SessionID(target), Phase: assistantwire.SessionTreeLaunchReserved}

	planned := reserved
	if planned.Policy.AllowWrite {
		base := planned.Workspace.BaseCWD
		branch := cmp.Or(planned.Workspace.Branch, "worker/"+target)
		wtPath, wtBranch, err := c.host.NewWorktreeOn(ctx, planned.MachineID, base, branch, planned.Workspace.EngineKind, true)
		if err != nil {
			return c.finishSessionTreeLaunch(ctx, op, "", fmt.Errorf("allocate isolated worktree: %w", err))
		}
		path := strings.TrimSpace(wtPath)
		if path == "" || path == proto.ExpandHome(base, m.Home) {
			return c.finishSessionTreeLaunch(ctx, op, "", sessiontree.ErrWorkspaceViolation)
		}
		planned.Workspace.Path = path
		planned.Workspace.Branch = cmp.Or(wtBranch, branch)
	}
	c.rt.lifecycle.Lock()
	defer c.rt.lifecycle.Unlock()
	return c.dispatchReservedSessionTreeLaunch(ctx, m, reserved, planned, req, pool, op)
}

func (c *Component) dispatchReservedSessionTreeLaunch(ctx context.Context, m assistantwire.Device, reserved, planned proto.SessionTreeNode, req proto.SessionTreeSpawnRequest, pool *proto.ExecutionPoolResolveResult, op assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error) {
	st := c.sessionTreeStore()
	if planned.Depth > 0 && planned.Policy.AllowWrite {
		path, err := c.verifiedSessionTreeWorktree(ctx, planned)
		if err != nil {
			return c.finishSessionTreeLaunch(ctx, op, "", err)
		}
		planned.Workspace.Path = path
	}
	params, err := c.sessionTreeStartParams(ctx, m, planned, req, pool, op)
	if err != nil {
		return c.finishSessionTreeLaunch(ctx, op, "", err)
	}
	if err := st.SessionTreeDispatchLaunch(ctx, op, reserved.UpdatedAt, planned.Workspace, params); err != nil {
		return c.finishSessionTreeLaunch(ctx, op, "", err)
	}
	op.Phase, op.StartParams = assistantwire.SessionTreeLaunchDispatched, params
	return c.sendSessionTreeStart(ctx, m.ID, op)
}

func sessionTreeNodeOperation(op assistantwire.SessionTreeOperationID, writer bool) string {
	if writer {
		return "tree-writer-" + strings.TrimPrefix(string(op), "tree-")
	}
	return string(op)
}

// sendSessionTreeStart sends exactly the arguments committed with the operation.
func (c *Component) sendSessionTreeStart(ctx context.Context, machine string, op assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error) {
	var request struct {
		Writer bool `json:"tree_writer"`
	}
	if err := json.Unmarshal(op.StartParams, &request); err != nil {
		return proto.SessionTreeNode{}, err
	}
	method := assistantwire.DeviceSessionStart
	if request.Writer {
		method = assistantwire.DeviceSessionTreeWriterStart
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.host.StartTimeout())
	defer cancel()
	var res struct {
		Session proto.Session `json:"session"`
	}
	err := c.host.Call(sctx, machine, method, op.StartParams, &res)
	if c.host.StartResultUnknown(err) || c.host.SendUnknown(err) {
		return proto.SessionTreeNode{}, err
	}
	if err != nil {
		if request.Writer && (c.host.RefusedWith(err, "method_not_found") || strings.Contains(err.Error(), "unknown method "+method)) {
			err = errors.New(i18n.T(c.host.Lang(ctx), "rpc-errors.tree_writer_unsupported"))
		}
		return c.finishSessionTreeLaunch(ctx, op, "", err)
	}
	if res.Session.SessionID == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: child start is awaiting confirmation", sessiontree.ErrInvalidState)
	}
	c.rt.mu.Lock()
	c.rt.ensureLocked()
	c.rt.sessionStarted[sessiontree.NodeKey{MachineID: machine, SessionID: res.Session.SessionID}] = time.Now().UTC()
	c.rt.mu.Unlock()
	return c.finishSessionTreeLaunch(ctx, op, res.Session.SessionID, nil)
}

func (c *Component) finishSessionTreeLaunch(ctx context.Context, op assistantwire.SessionTreeLaunchOperation, handle string, failure error) (proto.SessionTreeNode, error) {
	st := c.sessionTreeStore()
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var message string
	if failure != nil {
		message = textfmt.Clip(textfmt.OneLine(failure.Error()), 300)
	}
	n, err := st.SessionTreeFinishLaunch(keep, op, handle, message)
	if err != nil || failure != nil {
		return n, cmp.Or(err, failure)
	}
	if n.State.Terminal() {
		return n, sessiontree.ErrInvalidState
	}
	if !op.Resume && n.PredecessorRef != "" {
		c.host.SyncFoldLink(n)
		if nodes, err := st.SessionTreeListByRoot(keep, n.RootMachineID, n.RootSessionID); err == nil {
			for _, child := range nodes {
				if child.ParentMachineID == n.MachineID && child.ParentSessionID == n.SessionID {
					c.host.SyncFoldLink(child)
				}
			}
		}
		c.recordSessionTreeEvent(keep, proto.SessionTreeEvent{
			Kind: proto.SessionTreeEventHandover, RootRef: n.RootEntityRef(), ParentRef: n.ParentEntityRef(), NodeRef: n.EntityRef(),
			Text: fmt.Sprintf("Handed over %s to %s.", n.PredecessorRef, n.EntityRef()),
		})
		c.broadcastSessionTreeChanged(keep)
	}
	if op.Resume {
		c.host.SyncFoldLink(n)
		c.deliverSessionTreeEvent(keep, n, proto.SessionTreeEvent{
			Kind: proto.SessionTreeEventResumed, RootRef: n.RootEntityRef(), ParentRef: n.ParentEntityRef(), NodeRef: n.EntityRef(),
		})
	} else if sess, ok := c.sessionTreeLiveSession(keep, sessiontree.RuntimeMachine(n), handle); ok {
		c.drainSessionTreeBriefs(keep, sessiontree.RuntimeMachine(n), []proto.Session{sess})
	}
	return n, nil
}

func (c *Component) reconcileSessionTreeLaunch(ctx context.Context, op assistantwire.SessionTreeLaunchOperation) {
	if sessiontree.IsProjectSessionID(op.SessionID.String()) {
		return // Old child-launch operations are retired with the project binding.
	}
	st := c.sessionTreeStore()
	if op.Phase == assistantwire.SessionTreeLaunchReserved {
		n, err := st.SessionTreeGet(ctx, op.MachineID.String(), op.SessionID.String())
		if err != nil || n == nil {
			return
		}
		if n.PredecessorRef != "" && !n.State.Terminal() {
			if m, ok := c.sessionTreeDevice(ctx, sessiontree.RuntimeMachine(*n)); ok && m.Reachable {
				legacy := c.isLegacyCommittedContinuation(ctx, *n)
				if !m.SessionTreeLifecycle && !legacy {
					_, _ = c.finishSessionTreeLaunch(ctx, op, "", sessiontree.ErrInvalidState)
					return
				}
				if m.SessionTreeLifecycle {
					if err := c.ensureSessionTreeContinuationFence(ctx, *n); err != nil {
						if c.host.RefusedWith(err, "not_retirable") || errors.Is(err, sessiontree.ErrInvalidState) {
							_, _ = c.finishSessionTreeLaunch(ctx, op, "", err)
						}
						return
					}
				}
				_, _ = c.dispatchSessionTreeContinuation(ctx, m, *n, op)
			}
			return
		}
		if n.State.Terminal() || time.Since(op.CreatedAt) > c.host.StartTimeout() {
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
	callErr := c.host.Call(probe, machine, proto.MethodStartStatus, map[string]any{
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
		n, err = c.finishSessionTreeLaunch(ctx, op, string(status.SessionID), nil)
	case assistantwire.SessionTreeStartRefused:
		n, err = c.finishSessionTreeLaunch(ctx, op, "", errors.New("The node refused the session start."))
	case assistantwire.SessionTreeStartAbsent:
		node, getErr := st.SessionTreeGet(ctx, op.MachineID.String(), op.SessionID.String())
		if getErr != nil || node == nil {
			return
		}
		if node.PredecessorRef != "" {
			if err := c.ensureSessionTreeContinuationFence(ctx, *node); err != nil {
				if c.host.RefusedWith(err, "not_retirable") || errors.Is(err, sessiontree.ErrInvalidState) {
					_, _ = c.finishSessionTreeLaunch(ctx, op, "", err)
				}
				return
			}
			if len(op.StartParams) == 0 && !node.State.Terminal() {
				if m, ok := c.sessionTreeDevice(ctx, machine); ok && m.Reachable {
					params, perr := c.continuationStartParams(ctx, m, *node, op)
					if perr != nil {
						_, _ = c.finishSessionTreeLaunch(ctx, op, "", perr)
						return
					}
					op.StartParams = params
				}
			}
		}
		if node.Depth > 0 && node.Policy.AllowWrite {
			if _, werr := c.verifiedSessionTreeWorktree(ctx, *node); werr != nil {
				return
			}
		}
		if len(op.StartParams) == 0 || node.State.Terminal() {
			n, err = c.finishSessionTreeLaunch(ctx, op, "", errors.New("The session start did not reach the node."))
		} else {
			n, err = c.sendSessionTreeStart(ctx, machine, op)
		}
	case proto.StartStatusUnknown:
		m, ok := c.sessionTreeDevice(ctx, machine)
		if !ok || !m.Reachable || m.SessionTreeLifecycle {
			return
		}
		live, found := c.sessionTreeLiveSession(ctx, machine, op.Target.String())
		if found && live.Status != proto.StatusOffline && !stoppedAgent(live) && live.Status != proto.StatusUnknown && live.Status != "" {
			n, err = c.finishSessionTreeLaunch(ctx, op, live.SessionID, nil)
		} else if time.Since(op.CreatedAt) < 2*c.host.StartTimeout() {
			return
		} else if op.Resume {
			if !found || live.Status != proto.StatusOffline && !stoppedAgent(live) {
				return
			}
			n, err = c.finishSessionTreeLaunch(ctx, op, "", errors.New("The session is still stopped."))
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
				n, err = c.finishSessionTreeLaunch(ctx, op, "", errors.New("The session start is no longer pending."))
			} else {
				n, err = c.sendSessionTreeStart(ctx, machine, op)
			}
		}
	default:
		return
	}
	if err == nil {
		c.host.SyncFoldLink(n)
	}
	c.broadcastSessionTreeChanged(ctx)
}

func (c *Component) reconcileSessionTreeLaunches(ctx context.Context) {
	ops, err := c.sessionTreeStore().SessionTreeLaunches(ctx, "")
	if err != nil {
		return
	}
	for _, op := range ops {
		c.rt.lifecycle.Lock()
		current, err := c.sessionTreeStore().SessionTreeLaunches(ctx, op.OperationID)
		if err == nil && len(current) != 0 && current[0].Phase == op.Phase {
			c.reconcileSessionTreeLaunch(ctx, current[0])
		}
		c.rt.lifecycle.Unlock()
	}
}

// sessionTreeLaunchSettled is checked with the lifecycle lock held through the handover claim.
func (c *Component) sessionTreeLaunchSettled(ctx context.Context, n proto.SessionTreeNode) bool {
	if n.Depth > 0 && n.ResumeHandle == "" {
		return false
	}
	ops, err := c.sessionTreeStore().SessionTreeLaunches(ctx, "")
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
func (c *Component) prepareRegularTreeResume(ctx context.Context, machine, id string, params map[string]any) error {
	n, err := c.findSessionTreeNode(ctx, c.host.Canonical(machine), id)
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
		if !c.sessionTreeLifecycleCapable(ctx, n.MachineID) {
			return i18n.Err("rpc-errors.tree_writer_unsupported")
		}
		cwd, err := c.verifiedSessionTreeWorktree(ctx, *n)
		if err != nil {
			return err
		}
		params["cwd"], params["tree_writer_path"], params["worktree_engine"] = cwd, cwd, n.Workspace.EngineKind
		delete(params, "launcher")
		delete(params, "model")
		delete(params, "effort")
		launcher, err := c.sessionTreeResumeLauncher(ctx, n.MachineID, cmp.Or(n.ResumeHandle, id))
		if err != nil {
			return err
		}
		if err := c.host.LauncherScopeErr(ctx, n.MachineID, launcher); err != nil {
			return err
		}
		applySessionTreePermission(params, true)
	}
	return nil
}
