package node

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

type backendLaunchKey struct{}
type backendLaunch struct {
	executor     *workspaceExecutor
	use          string
	taskDispatch bool
	pinned       bool
}

func backendLaunchFrom(ctx context.Context) *backendLaunch {
	b, _ := ctx.Value(backendLaunchKey{}).(*backendLaunch)
	return b
}

func (b *backendLaunch) cwdMismatch() error {
	j := &b.executor.journal
	return taskworkspace.Failure("result_mismatch", "start", j.OperationID, "", j.Plan.RootPath)
}

// Persist the intent before the first command can reach the terminal or runtime.
// A lost response or a crashed Node cannot authorize a second command.
func (b *backendLaunch) beforeDispatch(expectedID string) error {
	if b.executor.journal.Launch != nil {
		return nil // A resume keeps the original session and use.
	}
	b.executor.journal.Launch = &taskworkspace.Launch{UseID: b.use, ExpectedSessionID: expectedID, TaskDispatch: b.taskDispatch}
	if err := b.executor.save(); err != nil {
		b.executor.journal.Launch = nil
		return err
	}
	return nil
}

// clearConfirmedClosedLaunch releases a fresh launch receipt once its newly
// created tab has been positively closed and no live session remains. A pinned
// resume or send never clears the committed launch receipt.
func (b *backendLaunch) clearConfirmedClosedLaunch(id string) error {
	if b == nil || b.pinned || b.executor.journal.Launch == nil {
		return nil
	}
	if id == "" {
		id = b.executor.journal.Launch.ExpectedSessionID
	}
	return b.executor.rejectLaunch(id, true)
}

func (e *workspaceExecutor) startSession(ctx context.Context, req taskworkspace.Request, params json.RawMessage) (any, error) {
	j := &e.journal
	problem := func(code string, causes ...error) (any, error) {
		p := taskworkspace.Failure(code, "start", j.OperationID, "", j.Plan.RootPath)
		for _, cause := range causes {
			if cause != nil {
				if re, ok := errors.AsType[*rpc.Error](cause); ok && re.Code != "" && !strings.HasPrefix(re.Message, re.Code+":") {
					p.Reason = re.Code + ": " + re.Message
				} else {
					p = p.WithReason(cause)
				}
				break
			}
		}
		return taskworkspace.Record{Error: p}, nil
	}
	if !strings.HasPrefix(req.UseID, "launch_") || j.State != "ready" || j.Cleanup != nil || !slices.Contains(j.Uses, req.UseID) {
		return problem("not_ready")
	}
	var in struct {
		Cwd       string `json:"cwd"`
		Resume    string `json:"resume_session_id"`
		Workspace string `json:"workspace_id"`
		InPane    string `json:"in_pane"`
		Task      string `json:"task_id"`
		Launcher  string `json:"launcher"`
		Async     bool   `json:"async"`
	}
	if err := json.Unmarshal(params, &in); err != nil {
		return nil, err
	}
	if in.Cwd != j.Plan.RootPath || in.Resume != "" || in.InPane != "" || in.Async ||
		!req.TaskDispatch && (in.Workspace != "" || in.Task != "") {
		return problem("invalid_input")
	}
	if j.Launch != nil {
		if j.Launch.UseID == req.UseID {
			if observed := e.observedLaunch(ctx); observed != nil {
				return map[string]any{"session": observed}, nil
			}
		}
		return problem("operation_unknown")
	}
	if !e.owned(j.Plan.RootPath) {
		return problem("identity_mismatch")
	}
	for i := range j.Repositories {
		repo := &j.Repositories[i]
		if code := e.inspect(ctx, repo); code != "" {
			return taskworkspace.Record{Error: taskworkspace.Failure(code, "start", j.OperationID, repo.RepoID, repo.Path)}, nil
		}
	}
	if !req.TaskDispatch && (isDesktopLauncher(in.Launcher) || isCodexAppLauncher(in.Launcher)) {
		return problem("unsupported")
	}
	b := &backendLaunch{executor: e, use: req.UseID, taskDispatch: req.TaskDispatch}
	ctx = context.WithValue(ctx, backendLaunchKey{}, b)
	out, err := e.n.handleMethod(ctx, "session.start", params)
	if err != nil {
		if p, ok := errors.AsType[*taskworkspace.Problem](err); ok {
			return taskworkspace.Record{Error: p}, nil
		}
		if rpcCode(err) == proto.CodeAgyStartTimeout {
			if j.Launch != nil {
				return problem("operation_unknown", err) // The tab could not be confirmed closed; keep its receipt.
			}
			return nil, err
		}
		if rpcCode(err) == "backend_workspace_unsupported" {
			return problem("unsupported")
		}
		if b.taskDispatch && j.Launch != nil && j.Launch.SessionID != "" {
			return nil, err // Desktop creation can succeed before its prompt is accepted.
		}
		if j.Launch != nil && (startFailedForSure(err) || rpcCode(err) == "backend_workspace_start_refused") {
			j.Launch = nil
			if saveErr := e.save(); saveErr != nil {
				return nil, saveErr
			}
			return problem("engine_start_failed")
		}
		if j.Launch != nil {
			if observed := e.observedLaunch(ctx); observed != nil {
				return map[string]any{"session": observed}, nil
			}
			return problem("operation_unknown", err)
		}
		return nil, err
	}
	reply, _ := out.(map[string]any)
	s, _ := reply["session"].(*proto.Session)
	if s == nil || s.SessionID == "" {
		return problem("operation_unknown")
	}
	if j.Launch == nil {
		return problem("operation_unknown")
	}
	if err := e.recordLaunchSession(s.SessionID); err != nil {
		return nil, err
	}
	if filepath.Clean(s.Cwd) != j.Plan.RootPath {
		return problem("result_mismatch")
	}
	if s.StartError != "" {
		return problem("engine_start_failed")
	}
	if s.Starting && !b.taskDispatch {
		return problem("operation_unknown")
	}
	return out, nil
}

func (e *workspaceExecutor) recordLaunchSession(id string) error {
	if err := e.rememberLaunch(id); err != nil {
		return err
	}
	e.journal.Launch.SessionID = id
	return e.save()
}

// A verified close makes the use retryable. When a session ID exists, keep it
// in the session index so an independent resume cannot bypass the receipt and
// reopen the rejected start. Never write an empty ID into the session index.
func (e *workspaceExecutor) rejectLaunch(id string, closed bool) error {
	if !closed {
		if id == "" {
			return nil
		}
		return e.recordLaunchSession(id)
	}
	if id != "" {
		if err := e.rememberLaunch(id); err != nil {
			return err
		}
	}
	if e.journal.Launch == nil {
		return nil
	}
	previous := e.journal.Launch
	e.journal.Launch = nil
	if err := e.save(); err != nil {
		e.journal.Launch = previous
		return err
	}
	return nil
}

// Reconcile the exact identity named before dispatch or returned by the engine.
func (e *workspaceExecutor) observedLaunch(ctx context.Context) *proto.Session {
	l := e.journal.Launch
	id := l.SessionID
	if id == "" {
		id = l.ExpectedSessionID
	}
	if id == "" {
		return nil
	}
	for _, row := range e.n.sessionList(ctx, true) {
		if row.SessionID != id || row.Starting || row.Archived || row.StartError != "" {
			continue
		}
		if creation := strings.TrimSpace(row.CreationID()); creation != "" && creation != e.journal.Plan.Source.TodoID {
			continue
		}
		if host.ParsePane(row.PaneID).Kind == host.Orca {
			a, live := e.n.agent(id)
			if !live || a.PaneID != row.PaneID {
				continue
			}
			row.Cwd = e.n.backendAgentCwd(ctx, a, true)
		}
		if row.Cwd != e.journal.Plan.RootPath {
			continue
		}
		switch row.Status {
		case proto.StatusWorking, proto.StatusIdle, proto.StatusBlocked, proto.StatusDone:
			if l.SessionID == "" {
				if e.recordLaunchSession(id) != nil {
					return nil
				}
			}
			return &row
		}
	}
	return nil
}

// A disconnected engine or an empty inventory alone cannot release a checkout.
func (e *workspaceExecutor) launchStopped(ctx context.Context) bool {
	id := e.journal.Launch.SessionID
	if id == "" {
		return false
	}
	n := e.n
	if h, _, known := n.runtimes.belongs(id); known {
		if h == nil {
			return false
		}
		if row, ok := h.row(id); ok {
			if row.Cwd != e.journal.Plan.RootPath || row.Starting || row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked {
				return false
			}
			if row.Status == proto.StatusOffline && (row.Archived || row.StartError != "") {
				return true
			}
			if row.Status != proto.StatusIdle && row.Status != proto.StatusDone {
				return false
			}
			return h.isClosed(id) && e.runtimeReleaseUnheld(ctx, id)
		}
		if !h.isClosed(id) && !h.listedSessions() || !e.runtimeReleaseUnheld(ctx, id) {
			return false
		}
		cause, stopped := h.stopCause(id)
		if h.isClosed(id) || stopped && cause != proto.StopUnknown || n.stopCause(id) != proto.StopUnknown {
			return true
		}
		return e.runtimeConfirmsStopped(ctx, h, id) && !n.runtimeSessionLocallyHeld(id)
	}
	if runtimeSessionID(id) {
		if _, starting := n.companionStarting(id); starting {
			return false
		}
		if _, pending := n.runtimes.unlistedRuntimeByPrefix(id); pending {
			return false
		}
		conns := n.runtimes.listedByPrefix(id)
		if len(conns) == 0 || !e.runtimeReleaseUnheld(ctx, id) {
			return false
		}
		if n.stopCause(id) != proto.StopUnknown {
			return true
		}
		for _, h := range conns {
			if _, listed := h.row(id); listed || !e.runtimeConfirmsStopped(ctx, h, id) {
				return false
			}
		}
		return !n.runtimeSessionLocallyHeld(id)
	}
	if err := n.refreshHostInventory(ctx, true); err != nil {
		return false
	}
	if _, live := n.agent(id); live {
		return false
	}
	if n.stopCause(id) != proto.StopUnknown {
		return true
	}
	for _, s := range n.sessionList(ctx, false) {
		if s.SessionID == id && !s.Starting && s.Cwd == e.journal.Plan.RootPath {
			return s.Status == proto.StatusInterrupted || s.Status == proto.StatusOffline && (s.ReadOnlyReason == stoppedReason || s.Archived)
		}
	}
	return false
}

// A runtime's close evidence cannot overrule a local pane, pending start or presence lock.
func (e *workspaceExecutor) runtimeReleaseUnheld(ctx context.Context, id string) bool {
	if err := e.n.refreshHostInventory(ctx, true); err != nil && !errors.Is(err, errNoHost) {
		return false
	}
	_, live := e.n.agent(id)
	return !live && !e.n.runtimeSessionLocallyHeld(id)
}

func (e *workspaceExecutor) runtimeConfirmsStopped(ctx context.Context, h *runtimeConn, id string) bool {
	if h == nil || h.peer == nil {
		return false
	}
	cctx, cancel := context.WithTimeout(ctx, runtimeClaimTimeout)
	defer cancel()
	var page struct {
		Items  []json.RawMessage `json:"items"`
		Closed bool              `json:"closed"`
	}
	err := h.peer.Call(cctx, "session.items", map[string]any{"session_id": id, "limit": 1}, &page)
	return rpcCode(err) == codeNotFound || err == nil && page.Closed
}
