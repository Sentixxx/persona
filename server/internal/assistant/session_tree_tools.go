package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// toolTreeSpawn is the agent-callable MCP tool `tree_spawn`.
// It enforces all ValidateSpawn gates (depth, concurrency budget, monotonic policy, isolated worktree
// for writers, no auto-commit) plus per-machine live child caps, launches the child agent through
// the manager launch path, queues the brief, and returns the spawned node details.
func (s *Service) toolTreeSpawn(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	machine = s.canonical(strings.TrimSpace(machine))
	session = strings.TrimSpace(session)
	if machine == "" || session == "" {
		return "", errors.New("tree_spawn requires an active agent session caller")
	}
	machine = s.canonical(machine)
	st := s.sessionTreeStore()
	caller, err := s.findSessionTreeNode(ctx, machine, session)
	if err != nil {
		return "", err
	}
	handle := session
	if caller != nil {
		handle = cmp.Or(caller.ResumeHandle, caller.SessionID)
	}
	if err := s.toolVisibilityRefusal(ctx, machine, handle, "agent_start"); err != nil {
		return "", err
	}
	if err := s.guardRefusal(ctx, machine, handle, "agent_start"); err != nil {
		return "", err
	}
	if err := s.dispatchToolGuard(ctx, machine, handle, "agent_start"); err != nil {
		return "", err
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", err
	}
	if err := s.workerRefusal(ctx, machine, handle); err != nil {
		return "", err
	}
	if handle != session {
		if err := s.workerRefusal(ctx, machine, session); err != nil {
			return "", err
		}
	}
	var a struct {
		ParentMachineID   string                    `json:"parent_machine_id"`
		ParentSessionID   string                    `json:"parent_session_id"`
		Title             string                    `json:"title"`
		Prompt            string                    `json:"prompt"`
		Kind              proto.SessionTreeNodeKind `json:"kind"`
		MachineID         string                    `json:"machine_id"`
		Pool              string                    `json:"pool"`
		Launcher          string                    `json:"launcher"`
		AllowWrite        bool                      `json:"allow_write"`
		AllowOutbound     bool                      `json:"allow_outbound"`
		BaseCWD           string                    `json:"base_cwd"`
		Branch            string                    `json:"branch"`
		TodoID            string                    `json:"todo_id"`
		MaxDepth          int                       `json:"max_depth"`
		MaxActiveChildren int                       `json:"max_active_children"`
		MaxTreeActive     int                       `json:"max_tree_active"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	title := strings.TrimSpace(a.Title)
	prompt := strings.TrimSpace(a.Prompt)
	if title == "" {
		return "", errors.New("title is required")
	}
	if prompt == "" {
		return "", errors.New("prompt is required")
	}
	todoID := strings.TrimSpace(a.TodoID)
	if todoID != "" {
		if _, ok := s.todoNow(todoID); !ok {
			return "", fmt.Errorf("no to-do %q: todo_list has their ids", todoID)
		}
	}

	live, ok := s.sessionTreeLiveSession(ctx, machine, handle)
	if !ok || live.Status == proto.StatusOffline || stoppedAgent(live) {
		return "", sessiontree.ErrParentNotFound
	}
	parentMachine, parentSession := machine, session
	if a.ParentMachineID != "" || a.ParentSessionID != "" {
		parentMachine = s.canonical(cmp.Or(strings.TrimSpace(a.ParentMachineID), machine))
		parentSession = strings.TrimSpace(a.ParentSessionID)
		if parentSession == "" {
			return "", s.referenceError(ctx, sessiontree.ReferenceSpawnDescendant)
		}
	}
	rules, err := s.sessionReferenceRules(ctx, machine, session)
	if err != nil {
		return "", err
	}
	if !rules.inTree && (parentMachine != machine || parentSession != session) {
		return "", s.referenceError(ctx, sessiontree.ReferenceSpawnDescendant)
	}
	if err := s.referenceError(ctx, rules.check(s.referenceKey(parentMachine, parentSession), sessiontree.ReferenceSpawn)); err != nil {
		return "", err
	}
	parent, err := s.findSessionTreeNode(ctx, parentMachine, parentSession)
	if err != nil {
		return "", err
	}
	if parent == nil {
		if rules.inTree {
			return "", s.referenceError(ctx, sessiontree.ReferenceSpawnDescendant)
		}
		// An absent caller can register its own live session without replacing owner policy.
		rootPath := cmp.Or(strings.TrimSpace(live.WorkspaceCwd), strings.TrimSpace(live.Cwd))
		pol := sessiontree.DefaultRootPolicy()
		// The trust boundary is the operating-system user (docs/assistant/session-tree.md "Trust model"): a guardrail, not a
		// proof. A session in plan mode cannot write, so the tree it starts cannot either; any other mode can.
		pol.AllowWrite = live.PermissionMode != "plan"
		pol.AllowOutbound = false
		rootNode, rerr := st.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
			MachineID: machine,
			SessionID: session,
			Kind:      proto.SessionTreeKindSession,
			Title:     cmp.Or(strings.TrimSpace(live.Title), session),
			Workspace: proto.SessionWorkspaceBinding{
				Mode:       proto.WorkspaceModeSharedRO,
				Path:       rootPath,
				BaseCWD:    rootPath,
				Branch:     strings.TrimSpace(live.Branch),
				AutoCommit: false,
			},
			Policy: &pol,
		}, true)
		if rerr != nil {
			return "", rerr
		}
		parent = &rootNode
	}

	var proj *assistantwire.ProjectRecord
	if p, perr := s.activeProjectForNode(ctx, *parent); perr == nil {
		proj = &p
	} else if p, ok := s.callerProject(ctx, machine, handle); ok {
		proj = &p
	}
	defaultMachine, defaultPool, defaultCWD := s.projectDefaultDispatchTarget(ctx, proj, *parent, machine, live)
	targetMachine := cmp.Or(strings.TrimSpace(a.MachineID), defaultMachine)
	targetPool := cmp.Or(strings.TrimSpace(a.Pool), defaultPool)
	targetCWD := cmp.Or(strings.TrimSpace(a.BaseCWD), defaultCWD)

	ws := proto.SessionWorkspaceBinding{
		Mode:       proto.WorkspaceModeSharedRO,
		Path:       targetCWD,
		AutoCommit: false,
	}
	createWorktree := false
	if a.AllowWrite {
		ws = proto.SessionWorkspaceBinding{
			Mode:       proto.WorkspaceModeIsolatedWorktree,
			BaseCWD:    targetCWD,
			Branch:     strings.TrimSpace(a.Branch),
			AutoCommit: false,
		}
		createWorktree = true
	}

	intent, _ := json.Marshal(a)
	if todoID != "" && proj != nil {
		if err := s.assignTodoToProject(ctx, todoID, proj.ID, "explicit_binding", cmp.Or(handle, "assistant")); err != nil {
			return "", fmt.Errorf("project assignment failed before starting the child: %w", err)
		}
	}

	child, err := s.spawnSessionTreeChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: parent.MachineID,
		ParentSessionID: parent.SessionID,
		MachineID:       targetMachine,
		Kind:            a.Kind,
		Title:           title,
		DefaultPool:     targetPool,
		Prompt:          prompt,
		Launcher:        strings.TrimSpace(a.Launcher),
		TodoID:          todoID,
		Workspace:       ws,
		CreateWorktree:  createWorktree,
		LaunchRequired:  true,
		Policy: &proto.SessionTreePolicy{
			MaxDepth:          a.MaxDepth,
			MaxActiveChildren: a.MaxActiveChildren,
			MaxTreeActive:     a.MaxTreeActive,
			AllowWrite:        a.AllowWrite,
			AllowOutbound:     a.AllowOutbound,
		},
	}, sessionTreeOperationID(machine, session, string(intent)))
	if err != nil {
		return "", err
	}

	resp := map[string]any{
		"node_ref":       child.EntityRef(),
		"machine_id":     child.MachineID,
		"session_id":     child.SessionID,
		"depth":          child.Depth,
		"state":          child.State,
		"default_pool":   child.DefaultPool,
		"workspace_mode": child.Workspace.Mode,
		"workspace_path": child.Workspace.Path,
		"branch":         child.Workspace.Branch,
		"auto_commit":    child.Workspace.AutoCommit,
		"brief_queued":   true,
	}
	if child.TodoID != "" {
		resp["todo_id"] = child.TodoID
	}
	if proj != nil {
		resp["project_id"] = proj.ID
	}
	raw, _ := json.Marshal(resp)
	return string(raw), nil
}

// toolTreeReport is the agent-callable MCP tool `tree_report`.
// A child reports progress, question, blocked, or done to its parent as a structured
// SessionTreeEvent (never as a fake user message). For isolated_worktree children reporting done,
// uncommitted git diff stats and the dirty flag are computed and attached without auto-committing.
func (s *Service) toolTreeReport(ctx context.Context, machine, session string, args json.RawMessage, now time.Time) (string, error) {
	machine = s.canonical(strings.TrimSpace(machine))
	session = strings.TrimSpace(session)
	if machine == "" || session == "" {
		return "", s.referenceError(ctx, sessiontree.ReferenceReportParent)
	}
	machine = s.canonical(machine)
	var a struct {
		Kind     string   `json:"kind"`
		Text     string   `json:"text"`
		Evidence []string `json:"evidence"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	switch a.Kind {
	case upReportProgress, upReportQuestion, upReportBlocked, upReportDone:
	default:
		return "", errors.New("kind must be progress, question, blocked or done")
	}
	text := clip(strings.TrimSpace(a.Text), 2000)
	if text == "" {
		return "", errors.New("text is required")
	}
	if !s.upReports.allow(machine, session, now) {
		return "", fmt.Errorf("too many reports: at most %d in %d minutes", reportLimit, int(reportWindow.Minutes()))
	}

	node, err := s.findSessionTreeNode(ctx, machine, session)
	if err != nil {
		return "", err
	}
	if node == nil {
		return "", s.referenceError(ctx, sessiontree.ReferenceReportParent)
	}
	reporter := s.referenceKey(machine, session)
	parent := s.referenceKey(node.ParentMachineID, node.ParentSessionID)
	if err := s.checkTreeReportParent(ctx, reporter, parent); err != nil {
		return "", err
	}

	if node.State.Terminal() {
		return "", sessiontree.ErrInvalidState
	}

	evidence := make([]string, 0, len(a.Evidence))
	for _, e := range a.Evidence {
		if e = clip(strings.TrimSpace(e), 300); e != "" && len(evidence) < 8 {
			evidence = append(evidence, e)
		}
	}

	var diffSummary *proto.SessionTreeDiffSummary
	nextState := node.State
	artifactSummary := text
	var dirtyPtr *bool

	switch a.Kind {
	case upReportDone:
		if sessiontree.IsProjectSessionID(node.SessionID) {
			break
		}
		if node.Workspace.Mode == proto.WorkspaceModeIsolatedWorktree && strings.TrimSpace(node.Workspace.Path) != "" {
			if diff, derr := s.computeSessionTreeDiff(ctx, *node); derr == nil {
				diffSummary = &diff
				d := diff.Dirty
				dirtyPtr = &d
				artifactSummary = sessiontree.FormatArtifactSummaryWithDiff(text, diff)
			}
		}
		if (dirtyPtr != nil && *dirtyPtr) || node.Workspace.Mode == proto.WorkspaceModeIsolatedWorktree {
			nextState = proto.SessionTreeStateInReview
		} else {
			nextState = proto.SessionTreeStateCompleted
		}
	case upReportBlocked, upReportQuestion:
		nextState = proto.SessionTreeStateNeedsYou
	case upReportProgress:
		if nextState == proto.SessionTreeStateWaiting {
			nextState = proto.SessionTreeStateActive
		}
	}

	ev := makeSessionTreeEvent(proto.SessionTreeEvent{
		Kind: proto.SessionTreeEventReport, RootRef: node.RootEntityRef(), ParentRef: node.ParentEntityRef(), NodeRef: node.EntityRef(),
		ReportKind: a.Kind, Text: text, Evidence: evidence, Diff: diffSummary, CreatedAt: now.UTC(),
	})
	s.sessionTreeRT.lifecycle.Lock()
	// A retry may have settled while the report collected evidence. Completion
	// applies to the current row as long as it is still the same active child.
	if a.Kind == upReportDone {
		current, err := s.sessionTreeStore().SessionTreeGet(ctx, node.MachineID, node.SessionID)
		if err == nil && current != nil && current.ParentEntityRef() != node.ParentEntityRef() {
			s.sessionTreeRT.lifecycle.Unlock()
			return "", s.referenceError(ctx, sessiontree.ReferenceReportParent)
		}
		if err != nil || current == nil || current.State.Terminal() || current.Hibernating ||
			current.ParentEntityRef() != node.ParentEntityRef() || current.Workspace.Path != node.Workspace.Path ||
			current.ResumeHandle != node.ResumeHandle {
			s.sessionTreeRT.lifecycle.Unlock()
			return "", cmp.Or(err, sessiontree.ErrInvalidState)
		}
		node = current
	}
	updated, err := s.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: node.MachineID, Session: node.SessionID, ExpectedParent: node.ParentEntityRef(),
		State: &nextState, Dirty: dirtyPtr, ArtifactSummary: &artifactSummary,
	}, node.UpdatedAt, ev)
	s.sessionTreeRT.lifecycle.Unlock()
	if errors.Is(err, sessiontree.ErrParentChanged) {
		return "", s.referenceError(ctx, sessiontree.ReferenceReportParent)
	}
	if err != nil {
		return "", err
	}
	if updated.TodoID != "" {
		s.syncTodoFromSessionTreeState(ctx, updated)
	}
	s.publishSessionTreeReport(ctx, updated, ev)
	s.broadcastSessionTreeChanged(ctx)

	resp := map[string]any{
		"delivered":  true,
		"event_kind": ev.Kind,
		"parent_ref": ev.ParentRef,
		"node_ref":   ev.NodeRef,
		"state":      updated.State,
		"dirty":      updated.Workspace.Dirty,
		"summary":    updated.ArtifactSummary,
	}
	if diffSummary != nil {
		resp["diff"] = diffSummary
	}
	raw, _ := json.Marshal(resp)
	return string(raw), nil
}
