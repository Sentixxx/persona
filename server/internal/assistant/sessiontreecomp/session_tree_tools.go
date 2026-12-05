package sessiontreecomp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/textfmt"
)

func (c *Component) registerSessionTreeTools(k seam.Kernel) {
	k.Tool(seam.NewTool("tree_spawn", c.seamToolTreeSpawn))
	k.Tool(seam.NewTool("tree_report", c.seamToolTreeReport))
	k.Tool(seam.NewTool("tree_allow_siblings", c.seamToolTreeAllowSiblings))
}

func (c *Component) seamToolTreeSpawn(ctx context.Context, args json.RawMessage) (string, error) {
	if !c.host.IsAgentToolSurface(ctx) {
		return "", errors.New("unknown tool tree_spawn")
	}
	machine, session := c.host.ToolCaller(ctx)
	return c.toolTreeSpawn(ctx, machine, session, args)
}

func (c *Component) seamToolTreeReport(ctx context.Context, args json.RawMessage) (string, error) {
	if !c.host.IsAgentToolSurface(ctx) {
		return "", errors.New("unknown tool tree_report")
	}
	machine, session := c.host.ToolCaller(ctx)
	now := c.host.ToolClock(ctx)
	if now.IsZero() {
		now = time.Now()
	}
	return c.toolTreeReport(ctx, machine, session, args, now)
}

func (c *Component) seamToolTreeAllowSiblings(ctx context.Context, args json.RawMessage) (string, error) {
	if !c.host.IsAgentToolSurface(ctx) {
		return "", errors.New("unknown tool tree_allow_siblings")
	}
	machine, session := c.host.ToolCaller(ctx)
	return c.toolTreeAllowSiblings(ctx, machine, session, args)
}

// toolTreeSpawn is the agent-callable MCP tool `tree_spawn`.
// It enforces all ValidateSpawn gates (depth, concurrency budget, monotonic policy, isolated worktree
// for writers, no auto-commit) plus per-machine live child caps, launches the child agent through
// the manager launch path, queues the brief, and returns the spawned node details.
func (c *Component) toolTreeSpawn(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	machine = c.host.Canonical(strings.TrimSpace(machine))
	session = strings.TrimSpace(session)
	if machine == "" || session == "" {
		return "", errors.New("tree_spawn requires an active agent session caller")
	}
	machine = c.host.Canonical(machine)
	st := c.sessionTreeStore()
	caller, err := c.findSessionTreeNode(ctx, machine, session)
	if err != nil {
		return "", err
	}
	handle := session
	if caller != nil {
		handle = cmp.Or(caller.ResumeHandle, caller.SessionID)
	}
	if err := c.host.CheckTreeSpawnGuards(ctx, machine, handle, session); err != nil {
		return "", err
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

	live, ok := c.sessionTreeLiveSession(ctx, machine, handle)
	if !ok || live.Status == proto.StatusOffline || stoppedAgent(live) {
		return "", sessiontree.ErrParentNotFound
	}
	parentMachine, parentSession := machine, session
	if a.ParentMachineID != "" || a.ParentSessionID != "" {
		parentMachine = c.host.Canonical(cmp.Or(strings.TrimSpace(a.ParentMachineID), machine))
		parentSession = strings.TrimSpace(a.ParentSessionID)
		if parentSession == "" {
			return "", c.referenceError(ctx, sessiontree.ReferenceSpawnDescendant)
		}
	}
	rules, err := c.sessionReferenceRules(ctx, machine, session)
	if err != nil {
		return "", err
	}
	if !rules.inTree && (parentMachine != machine || parentSession != session) {
		return "", c.referenceError(ctx, sessiontree.ReferenceSpawnDescendant)
	}
	if err := c.referenceError(ctx, rules.Check(c.referenceKey(parentMachine, parentSession), sessiontree.ReferenceSpawn)); err != nil {
		return "", err
	}
	parent, err := c.findSessionTreeNode(ctx, parentMachine, parentSession)
	if err != nil {
		return "", err
	}
	if parent == nil {
		if rules.inTree {
			return "", c.referenceError(ctx, sessiontree.ReferenceSpawnDescendant)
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

	ws := proto.SessionWorkspaceBinding{
		Mode:       proto.WorkspaceModeSharedRO,
		Path:       strings.TrimSpace(a.BaseCWD),
		AutoCommit: false,
	}
	createWorktree := false
	if a.AllowWrite {
		ws = proto.SessionWorkspaceBinding{
			Mode:       proto.WorkspaceModeIsolatedWorktree,
			BaseCWD:    cmp.Or(strings.TrimSpace(a.BaseCWD), parent.Workspace.BaseCWD, parent.Workspace.Path),
			Branch:     strings.TrimSpace(a.Branch),
			AutoCommit: false,
		}
		createWorktree = true
	}

	intent, _ := json.Marshal(a)
	child, err := c.spawnSessionTreeChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: parent.MachineID,
		ParentSessionID: parent.SessionID,
		MachineID:       strings.TrimSpace(a.MachineID),
		Kind:            a.Kind,
		Title:           title,
		DefaultPool:     strings.TrimSpace(a.Pool),
		Prompt:          prompt,
		Launcher:        strings.TrimSpace(a.Launcher),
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
	raw, _ := json.Marshal(resp)
	return string(raw), nil
}

// toolTreeReport is the agent-callable MCP tool `tree_report`.
// A child reports progress, question, blocked, or done to its parent as a structured
// SessionTreeEvent (never as a fake user message). For isolated_worktree children reporting done,
// uncommitted git diff stats and the dirty flag are computed and attached without auto-committing.
func (c *Component) toolTreeReport(ctx context.Context, machine, session string, args json.RawMessage, now time.Time) (string, error) {
	machine = c.host.Canonical(strings.TrimSpace(machine))
	session = strings.TrimSpace(session)
	if machine == "" || session == "" {
		return "", c.referenceError(ctx, sessiontree.ReferenceReportParent)
	}
	machine = c.host.Canonical(machine)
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
	text := textfmt.Clip(strings.TrimSpace(a.Text), 2000)
	if text == "" {
		return "", errors.New("text is required")
	}
	if ok, limit, windowMinutes := c.host.AllowUpReport(machine, session, now); !ok {
		return "", fmt.Errorf("too many reports: at most %d in %d minutes", limit, windowMinutes)
	}

	node, err := c.findSessionTreeNode(ctx, machine, session)
	if err != nil {
		return "", err
	}
	if node == nil {
		return "", c.referenceError(ctx, sessiontree.ReferenceReportParent)
	}
	reporter := c.referenceKey(machine, session)
	parent := c.referenceKey(node.ParentMachineID, node.ParentSessionID)
	if err := c.checkTreeReportParent(ctx, reporter, parent); err != nil {
		return "", err
	}

	if node.State.Terminal() {
		return "", sessiontree.ErrInvalidState
	}

	evidence := make([]string, 0, len(a.Evidence))
	for _, e := range a.Evidence {
		if e = textfmt.Clip(strings.TrimSpace(e), 300); e != "" && len(evidence) < 8 {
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
			if diff, derr := c.computeSessionTreeDiff(ctx, *node); derr == nil {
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
	c.rt.lifecycle.Lock()
	// A retry may have settled while the report collected evidence. Completion
	// applies to the current row as long as it is still the same active child.
	if a.Kind == upReportDone {
		current, err := c.sessionTreeStore().SessionTreeGet(ctx, node.MachineID, node.SessionID)
		if err == nil && current != nil && current.ParentEntityRef() != node.ParentEntityRef() {
			c.rt.lifecycle.Unlock()
			return "", c.referenceError(ctx, sessiontree.ReferenceReportParent)
		}
		if err != nil || current == nil || current.State.Terminal() || current.Hibernating ||
			current.ParentEntityRef() != node.ParentEntityRef() || current.Workspace.Path != node.Workspace.Path ||
			current.ResumeHandle != node.ResumeHandle {
			c.rt.lifecycle.Unlock()
			return "", cmp.Or(err, sessiontree.ErrInvalidState)
		}
		node = current
	}
	updated, err := c.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: node.MachineID, Session: node.SessionID, ExpectedParent: node.ParentEntityRef(),
		State: &nextState, Dirty: dirtyPtr, ArtifactSummary: &artifactSummary,
	}, node.UpdatedAt, ev)
	c.rt.lifecycle.Unlock()
	if errors.Is(err, sessiontree.ErrParentChanged) {
		return "", c.referenceError(ctx, sessiontree.ReferenceReportParent)
	}
	if err != nil {
		return "", err
	}
	if updated.TodoID != "" {
		c.host.SyncTodoFromNodeState(ctx, updated)
	}
	c.publishSessionTreeReport(ctx, updated, ev)
	c.broadcastSessionTreeChanged(ctx)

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
