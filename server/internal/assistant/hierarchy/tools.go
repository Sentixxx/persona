package hierarchy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/textfmt"
)

func (c *Component) registerTools(k seam.Kernel) {
	k.Tool(seam.NewTool("tree_spawn", c.seamToolTreeSpawn))
	k.Tool(seam.NewTool("tree_report", c.seamToolTreeReport))
	k.Tool(seam.NewTool("tree_manage", c.seamToolTreeManage))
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

func (c *Component) toolTreeSpawn(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	machine = c.host.Canonical(strings.TrimSpace(machine))
	session = strings.TrimSpace(session)
	if machine == "" || session == "" {
		return "", errors.New("tree_spawn requires an active agent session caller")
	}
	machine = c.host.Canonical(machine)
	st := c.Store()
	caller, err := c.FindNode(ctx, machine, session)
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
		TodoID            string                    `json:"todo_id,omitempty"`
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

	live, ok := c.LiveSession(ctx, machine, handle)
	if !ok || live.Status == proto.StatusOffline || sessiontree.StoppedAgent(live) {
		return "", sessiontree.ErrParentNotFound
	}
	parentMachine, parentSession := machine, session
	if a.ParentMachineID != "" || a.ParentSessionID != "" {
		parentMachine = c.host.Canonical(cmp.Or(strings.TrimSpace(a.ParentMachineID), machine))
		parentSession = strings.TrimSpace(a.ParentSessionID)
		if parentSession == "" {
			return "", c.host.ReferenceError(ctx, sessiontree.ReferenceSpawnDescendant)
		}
	}
	inTree, err := c.host.CheckSpawnParent(ctx, machine, session, parentMachine, parentSession)
	if err != nil {
		return "", err
	}
	parent, err := c.FindNode(ctx, parentMachine, parentSession)
	if err != nil {
		return "", err
	}
	if parent == nil {
		if inTree {
			return "", c.host.ReferenceError(ctx, sessiontree.ReferenceSpawnDescendant)
		}
		rootPath := cmp.Or(strings.TrimSpace(live.WorkspaceCwd), strings.TrimSpace(live.Cwd))
		pol := sessiontree.DefaultRootPolicy()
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
		if err := c.checkWorkspaceWrite(ctx, *parent); err != nil {
			return "", err
		}
		ws = proto.SessionWorkspaceBinding{
			Mode:       proto.WorkspaceModeIsolatedWorktree,
			BaseCWD:    cmp.Or(strings.TrimSpace(a.BaseCWD), parent.Workspace.BaseCWD, parent.Workspace.Path),
			Branch:     strings.TrimSpace(a.Branch),
			AutoCommit: false,
		}
		createWorktree = true
	}

	intent, _ := json.Marshal(a)
	opID := assistantwire.SessionTreeOperationID(sessiontree.OperationID(machine, session, string(intent)))
	child, err := c.spawnChild(ctx, proto.SessionTreeSpawnRequest{
		TodoID:          strings.TrimSpace(a.TodoID),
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
	}, opID)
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

func (c *Component) toolTreeReport(ctx context.Context, machine, session string, args json.RawMessage, now time.Time) (string, error) {
	machine = c.host.Canonical(strings.TrimSpace(machine))
	session = strings.TrimSpace(session)
	if machine == "" || session == "" {
		return "", c.host.ReferenceError(ctx, sessiontree.ReferenceReportParent)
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

	node, err := c.FindNode(ctx, machine, session)
	if err != nil {
		return "", err
	}
	if node == nil {
		return "", c.host.ReferenceError(ctx, sessiontree.ReferenceReportParent)
	}
	reporter := sessiontree.NodeKey{MachineID: c.host.ReferenceMachine(machine), SessionID: session}
	parent := sessiontree.NodeKey{MachineID: c.host.ReferenceMachine(node.ParentMachineID), SessionID: strings.TrimSpace(node.ParentSessionID)}
	if err := c.host.CheckTreeReportParent(ctx, reporter, parent); err != nil {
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
			if diff, derr := c.host.ComputeWorktreeDiff(ctx, *node); derr == nil {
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

	ev := MakeEvent(proto.SessionTreeEvent{
		Kind: proto.SessionTreeEventReport, RootRef: node.RootEntityRef(), ParentRef: node.ParentEntityRef(), NodeRef: node.EntityRef(),
		ReportKind: a.Kind, Text: text, Evidence: evidence, Diff: diffSummary, CreatedAt: now.UTC(),
	})
	if a.Kind == upReportDone {
		c.waitForInFlightRetry(ctx, node.MachineID, node.SessionID)
	}
	c.lifecycle.Lock()
	if a.Kind == upReportDone {
		current, err := c.Store().SessionTreeGet(ctx, node.MachineID, node.SessionID)
		if err == nil && current != nil && current.ParentEntityRef() != node.ParentEntityRef() {
			c.lifecycle.Unlock()
			return "", c.host.ReferenceError(ctx, sessiontree.ReferenceReportParent)
		}
		if err != nil || current == nil || current.State.Terminal() || current.Hibernating ||
			current.ParentEntityRef() != node.ParentEntityRef() || current.Workspace.Path != node.Workspace.Path ||
			current.ResumeHandle != node.ResumeHandle {
			c.lifecycle.Unlock()
			return "", cmp.Or(err, sessiontree.ErrInvalidState)
		}
		node = current
	}
	updated, err := c.Store().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: node.MachineID, Session: node.SessionID, ExpectedParent: node.ParentEntityRef(),
		State: &nextState, Dirty: dirtyPtr, ArtifactSummary: &artifactSummary,
	}, node.UpdatedAt, ev)
	c.lifecycle.Unlock()
	if errors.Is(err, sessiontree.ErrParentChanged) {
		return "", c.host.ReferenceError(ctx, sessiontree.ReferenceReportParent)
	}
	if err != nil {
		return "", err
	}
	if updated.TodoID != "" {
		c.host.SyncTodoFromNodeState(ctx, updated)
	}
	c.PublishReport(ctx, updated, ev)
	c.BroadcastChanged(ctx)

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

func (c *Component) seamToolTreeManage(ctx context.Context, args json.RawMessage) (string, error) {
	machine, session := c.host.ToolCaller(ctx)
	return c.toolTreeManage(ctx, machine, session, args)
}

// toolTreeManage allows a project leader or parent session to transition a descendant task's
// state (for example completing or archiving finished work off the active Kanban board).
func (c *Component) toolTreeManage(ctx context.Context, callerMachine, callerSession string, args json.RawMessage) (string, error) {
	var a struct {
		MachineID string                 `json:"machine_id"`
		SessionID string                 `json:"session_id"`
		State     proto.SessionTreeState `json:"state"`
		Summary   string                 `json:"summary"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("invalid tree_manage arguments: %w", err)
	}
	targetMachine := c.host.Canonical(strings.TrimSpace(a.MachineID))
	targetSession := strings.TrimSpace(a.SessionID)
	if targetMachine == "" || targetSession == "" {
		return "", errors.New("tree_manage requires machine_id and session_id")
	}
	if !a.State.Valid() {
		return "", fmt.Errorf("invalid tree_manage state %q", a.State)
	}
	target, err := c.RequestNode(ctx, targetMachine, targetSession)
	if err != nil {
		return "", err
	}
	if target.Kind == proto.SessionTreeKindProject || sessiontree.IsProjectSessionID(target.SessionID) {
		return "", errors.New("tree_manage cannot modify project root nodes")
	}
	callerMachine = c.host.Canonical(strings.TrimSpace(callerMachine))
	callerSession = strings.TrimSpace(callerSession)
	if c.host.IsAgentToolSurface(ctx) {
		if callerMachine == "" || callerSession == "" {
			return "", errors.New("tree_manage requires an active caller")
		}
		caller, cerr := c.FindNode(ctx, callerMachine, callerSession)
		if cerr != nil || caller == nil {
			return "", cmp.Or(cerr, sessiontree.ErrNodeNotFound)
		}
		if caller.RootMachineID != target.RootMachineID || caller.RootSessionID != target.RootSessionID {
			return "", errors.New("tree_manage target is outside caller's session tree")
		}
		if caller.Depth >= target.Depth {
			return "", errors.New("tree_manage can only manage descendant tasks")
		}
	}
	req := proto.SessionTreeStateRequest{
		MachineID: target.MachineID,
		SessionID: target.SessionID,
		State:     a.State,
	}
	if summary := strings.TrimSpace(a.Summary); summary != "" {
		req.ArtifactSummary = &summary
	}
	updated, err := c.UpdateState(ctx, req)
	if err != nil {
		return "", err
	}
	raw, _ := json.Marshal(map[string]any{
		"ok":         true,
		"node_ref":   updated.EntityRef(),
		"state":      updated.State,
		"summary":    updated.ArtifactSummary,
		"updated_at": updated.UpdatedAt,
	})
	return string(raw), nil
}

// inFlightRetryWait bounds how long a completion waits for a retry that has claimed the node.
const inFlightRetryWait = 20 * time.Second

// waitForInFlightRetry holds a completion back while a retry has claimed the node and is still sending its message
// (the node is retrying with no retry time left: the claim cleared it). The retry settles the node itself; a
// completion computed from the claimed row would otherwise be overwritten by it, or overwrite it.
func (c *Component) waitForInFlightRetry(ctx context.Context, machine, session string) {
	deadline := time.Now().Add(inFlightRetryWait)
	for time.Now().Before(deadline) {
		cur, err := c.Store().SessionTreeGet(ctx, machine, session)
		if err != nil || cur == nil || cur.State != proto.SessionTreeStateRetrying || !cur.RetryAfter.IsZero() {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
}
