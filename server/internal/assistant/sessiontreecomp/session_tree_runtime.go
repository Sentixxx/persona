package sessiontreecomp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

const sessionTreeRuntimeTick = 30 * time.Second

// sessionTreeRuntimeBook holds observations and serializes lifecycle RPCs with owner cancellation.
type sessionTreeRuntimeBook struct {
	mu              sync.Mutex
	lifecycle       sync.Mutex
	screenBaseline  map[sessiontree.NodeKey]string
	itemsBaseline   map[sessiontree.NodeKey]int64
	sessionStarted  map[sessiontree.NodeKey]time.Time
	configOverride  *proto.SessionTreeRuntimeConfig
	runtimePassTick time.Duration
}

func (r *sessionTreeRuntimeBook) ensureLocked() {
	if r.screenBaseline == nil {
		r.screenBaseline = make(map[sessiontree.NodeKey]string)
		r.itemsBaseline = make(map[sessiontree.NodeKey]int64)
		r.sessionStarted = make(map[sessiontree.NodeKey]time.Time)
	}
}

func buildSessionTreeBrief(prompt, instructions string) string {
	p := strings.TrimSpace(prompt)
	ins := strings.TrimSpace(instructions)
	switch {
	case p != "" && ins != "":
		return ins + "\n\n" + p
	case p != "":
		return p
	default:
		return ins
	}
}

// findSessionTreeNode looks up a persisted node by (machine, session), falling back to matching
// ResumeHandle when a node was launched with an explicit logical session ID.
func (c *Component) findSessionTreeNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	return c.resolveSessionTreeNode(ctx, session, c.host.PhysicalAliases(machine)...)
}

func (c *Component) resolveSessionTreeNode(ctx context.Context, session string, machines ...string) (*proto.SessionTreeNode, error) {
	st := c.sessionTreeStore()
	keys := make([]sessiontree.NodeKey, 0, len(machines))
	for _, machine := range machines {
		keys = append(keys, sessiontree.NodeKey{MachineID: strings.TrimSpace(machine), SessionID: strings.TrimSpace(session)})
	}
	n, err := sessiontree.ResolveNode(keys, func(key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
		if byHandle {
			return st.SessionTreeGetByHandle(ctx, key.MachineID, key.SessionID)
		}
		return st.SessionTreeGet(ctx, key.MachineID, key.SessionID)
	})
	if err != nil || n != nil {
		return n, err
	}
	trimmed := strings.TrimSpace(session)
	for _, machine := range machines {
		m := strings.TrimSpace(machine)
		if live, ok := c.sessionTreeLiveSession(ctx, m, trimmed); ok && live.SessionID == trimmed {
			for _, alias := range live.Aliases() {
				if n, err := st.SessionTreeGetByHandle(ctx, m, alias); err != nil || n != nil {
					return n, err
				}
			}
		}
	}
	return nil, nil
}

func (c *Component) sessionTreeStartParams(ctx context.Context, m assistantwire.Device, planned proto.SessionTreeNode, req proto.SessionTreeSpawnRequest, poolRes *proto.ExecutionPoolResolveResult, op assistantwire.SessionTreeLaunchOperation) (json.RawMessage, error) {
	cwd := cmp.Or(strings.TrimSpace(planned.Workspace.Path), strings.TrimSpace(planned.Workspace.BaseCWD))
	params := map[string]any{
		"cwd":             cwd,
		"op_id":           sessionTreeNodeOperation(op.OperationID, planned.Depth > 0 && planned.Policy.AllowWrite),
		"session_id":      op.Target,
		"tree_session_id": planned.SessionID,
		"tab_name":        cmp.Or(strings.TrimSpace(planned.Title), c.host.LocalTabName(req.Prompt)),
	}
	if poolRes != nil {
		if poolRes.Launcher != "" {
			params["launcher"] = poolRes.Launcher
		}
		if poolRes.Spec.Model != "" {
			params["model"] = poolRes.Spec.Model
		}
		if poolRes.Spec.Effort != "" {
			params["effort"] = poolRes.Spec.Effort
		}
		if poolRes.PermissionMode != "" {
			params["permission_mode"] = poolRes.PermissionMode
		}
		if poolRes.Speed != "" {
			params["speed"] = poolRes.Speed
		}
	}
	if l := strings.TrimSpace(req.Launcher); l != "" && params["launcher"] == nil {
		params["launcher"] = l
	}
	if params["launcher"] == nil {
		if err := c.host.ApplyModel(ctx, "agent.new", params); err != nil {
			c.host.Logf("session_tree spawn %s: applyModel fallback: %v", planned.EntityRef(), err)
		}
	}
	applySessionTreePermission(params, planned.Policy.AllowWrite)
	if err := c.host.AgentStartedHost(ctx, m, params); err != nil {
		return nil, err
	}
	if planned.Depth > 0 && planned.Policy.AllowWrite {
		params["tree_writer"] = true
		params["prompt_language"] = c.host.Lang(ctx)
		params["worktree_engine"] = planned.Workspace.EngineKind
	}
	return json.Marshal(params)
}

func applySessionTreePermission(params map[string]any, write bool) {
	if !write {
		params["permission_mode"] = "plan"
	} else {
		// A tree policy authorizes work in the new checkout, with prompts for privileged operations.
		params["permission_mode"] = "default"
	}
}

// ---- Brief Queue & Resilient Delivery ----

func sessionReadyForBrief(sess proto.Session) bool {
	if sess.Starting || sess.PendingInteractions > 0 || sess.State == proto.StateNeedsYou || sess.Status == proto.StatusBlocked {
		return false
	}
	if sess.Status == proto.StatusOffline || stoppedAgent(sess) {
		return false
	}
	return true
}

func (c *Component) sessionTreePendingBrief(machine, session string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	briefs, err := c.sessionTreeStore().SessionTreeBriefs(ctx, machine)
	if err != nil {
		return "", false
	}
	for _, brief := range briefs {
		if brief.Target.String() == session {
			return brief.Text, true
		}
	}
	return "", false
}

func (c *Component) sessionTreeSessionsChanged(ctx context.Context, d assistantwire.DeviceSessions) {
	var live []string
	for _, session := range d.Sessions {
		if readyRegisteredSession(session) {
			live = append(live, session.SessionID)
		}
	}
	if err := c.sessionTreeStore().SessionTreeObserveRegisteredSessions(ctx, d.MachineID, live); err != nil {
		c.host.Logf("observe registered tree sessions: %v", err)
	}
	if !c.rt.lifecycle.TryLock() {
		return
	}
	defer c.rt.lifecycle.Unlock()
	c.reconcileSessionTreePublications(ctx, d)
	c.reconcileSessionTreeHibernationsOnMachine(ctx, d.MachineID)
	c.drainSessionTreeBriefs(ctx, d.MachineID, d.Sessions)
}

func readyRegisteredSession(s proto.Session) bool {
	return s.SessionID != "" && !s.Assistant && !s.IsDeleted() && !s.Archived &&
		s.Status != proto.StatusOffline && !stoppedAgent(s) && !sessiontree.IsProjectSessionID(s.SessionID)
}

func (c *Component) drainSessionTreeBriefsLocked(ctx context.Context, machine string, sessions []proto.Session) int {
	c.rt.lifecycle.Lock()
	defer c.rt.lifecycle.Unlock()
	return c.drainSessionTreeBriefs(ctx, machine, sessions)
}

func (c *Component) drainSessionTreeBriefs(ctx context.Context, machine string, sessions []proto.Session) int {
	st := c.sessionTreeStore()
	briefs, err := st.SessionTreeBriefs(ctx, machine)
	if err != nil {
		return 0
	}
	byID := make(map[string]proto.Session, len(sessions))
	for _, sess := range sessions {
		byID[sess.SessionID] = sess
	}
	delivered := 0
	idleDelivery := len(briefs) > 0 && c.sessionTreeLifecycleCapable(ctx, machine)
	for _, brief := range briefs {
		sess, ok := byID[brief.Target.String()]
		if !ok || !sessionReadyForBrief(sess) {
			continue
		}
		n, err := st.SessionTreeGet(ctx, brief.Machine.String(), brief.Node.String())
		if err == nil && n == nil {
			n, err = c.graphSessionNode(ctx, brief.Machine.String(), brief.Target.String())
		}
		if err != nil || n == nil || n.SessionID != brief.Node.String() || n.Hibernated || n.Hibernating || n.ResumeHandle != brief.Target.String() {
			continue
		}
		if n.State.Terminal() || n.State == proto.SessionTreeStateInReview {
			_ = st.SessionTreeDeleteBrief(ctx, brief.Machine.String(), brief.Target.String())
			continue
		}
		method := assistantwire.DeviceSessionTreeIdleSend
		if !idleDelivery {
			// Older nodes can check idle delivery in ordinary Claude terminals.
			// Their other routes can keep a prompt in a runtime queue.
			if sess.Agent != "claude" || sess.PaneID == "" || sess.Assistant || sess.SourceKind == proto.SourceRuntime ||
				(sess.Status != proto.StatusIdle && sess.Status != proto.StatusDone) {
				continue
			}
			method = "session.a2a.send"
		}
		sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		var receipt struct {
			Session proto.Session `json:"session"`
		}
		err = c.host.Call(sctx, machine, method, map[string]any{
			"session_id": brief.Target.String(), "text": brief.Text, "client_msg_id": "tree-brief:" + brief.Node.String(),
		}, &receipt)
		cancel()
		if err != nil {
			continue
		}
		if st.SessionTreeDeleteBrief(ctx, machine, brief.Target.String()) == nil {
			delivered++
		}
		if handle := receipt.Session.SessionID; handle != "" && handle != n.ResumeHandle {
			if c.moveSessionTreeHandle(ctx, *n, handle) {
				c.broadcastSessionTreeChanged(ctx)
			}
		}
	}
	return delivered
}

func makeSessionTreeEvent(ev proto.SessionTreeEvent) proto.SessionTreeEvent {
	if ev.EventKey == "" {
		ev.EventKey = "ste_" + randomHex(16)
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	return ev
}

func (c *Component) recordSessionTreeEvent(ctx context.Context, ev proto.SessionTreeEvent) proto.SessionTreeEvent {
	ev = makeSessionTreeEvent(ev)
	if err := c.sessionTreeStore().SessionTreeAddEvent(ctx, ev); err != nil {
		c.host.Logf("session_tree record event: %v", err)
	}
	return ev
}

func (c *Component) sessionTreeEvents(parentRef, nodeRef proto.EntityRef) []proto.SessionTreeEvent {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	events, _, _, _ := c.sessionTreeStore().SessionTreeReadEvents(ctx, parentRef, nodeRef)
	return events
}

// sessionTreeContextExcluded checks the path-level Assistant context filter for a non-Todo tree
// node before escalating or waking the main conversation.
func (c *Component) sessionTreeContextExcluded(ctx context.Context, child proto.SessionTreeNode) bool {
	handle := cmp.Or(child.ResumeHandle, child.SessionID)
	sess, ok := c.sessionTreeLiveSession(ctx, child.MachineID, handle)
	if !ok {
		sess = proto.Session{
			MachineID: child.MachineID,
			SessionID: handle,
			Cwd:       cmp.Or(strings.TrimSpace(child.Workspace.BaseCWD), strings.TrimSpace(child.Workspace.Path)),
		}
	} else if strings.TrimSpace(sess.Cwd) == "" {
		sess.Cwd = cmp.Or(strings.TrimSpace(child.Workspace.BaseCWD), strings.TrimSpace(child.Workspace.Path))
	}
	if strings.TrimSpace(sess.Cwd) == "" && child.RootSessionID != "" {
		if root, err := c.sessionTreeStore().SessionTreeGet(ctx, child.RootMachineID, child.RootSessionID); err == nil && root != nil {
			sess.Cwd = cmp.Or(strings.TrimSpace(root.Workspace.BaseCWD), strings.TrimSpace(root.Workspace.Path))
		}
	}
	return c.host.ExcludedByContextDirFilter(ctx, child.MachineID, sess)
}

// deliverSessionTreeEvent records a structured SessionTreeEvent for the parent node, bridges
// Todo-bound escalations into upstream supervise_signals, and applies the context dir filter
// before escalating or waking the main conversation for non-Todo trees — never injecting a fake
// user message.
func (c *Component) deliverSessionTreeEvent(ctx context.Context, child proto.SessionTreeNode, ev proto.SessionTreeEvent) {
	c.publishSessionTreeReport(ctx, child, c.recordSessionTreeEvent(ctx, ev))
}

func (c *Component) publishSessionTreeReport(ctx context.Context, child proto.SessionTreeNode, ev proto.SessionTreeEvent) {
	if child.ParentSessionID == "" {
		return
	}
	parent := c.referenceKey(child.ParentMachineID, child.ParentSessionID)
	if ev.Kind == proto.SessionTreeEventReport &&
		c.checkTreeReportParent(ctx, c.referenceKey(child.MachineID, child.SessionID), parent) != nil {
		return
	}
	detail := strings.TrimSpace(cmp.Or(ev.Text, ev.Suggestion))
	if ev.Suggestion != "" && ev.Text != "" && !strings.Contains(ev.Text, ev.Suggestion) {
		detail = strings.TrimSpace(ev.Text + " — " + ev.Suggestion)
	}
	if ev.Diff != nil && ev.Diff.Summary != "" {
		detail = strings.TrimSpace(detail + "\nDiff: " + ev.Diff.Summary)
	}
	// Only open, actively supervised Todo tasks are exempt from the path-level context filter;
	// unsupervised Todos and non-Todo trees must pass the context filter before escalating or waking main.
	activelySupervised := child.TodoID != "" && c.host.IsTodoActivelySupervised(child.TodoID)
	if !activelySupervised && c.sessionTreeContextExcluded(ctx, child) {
		// Excluded trees remain observable in SessionTreeEvents and Sidebar/Sessions,
		// but do not emit supervision escalations or wake the main Assistant conversation.
		return
	}
	badge := c.projectReportDecoration(ctx, child)
	if g := c.host.Graph(); g != nil {
		g.Emit(ctx, nodegraphwire.Event{
			Kind:    nodegraphwire.ReportSubmitted,
			NodeID:  nodegraphwire.SessionNodeID(child.MachineID, child.SessionID),
			Payload: nodegraph.MarshalReportEventPayload(child, ev, detail),
		})
	}
	if badge.ID != "" {
		if !(ev.Kind == proto.SessionTreeEventReport && proto.EntityRef(badge.NodeKey) != child.ParentEntityRef()) {
			return
		}
	} else if (badge.RoutedReport || (ev.Kind == proto.SessionTreeEventReport && badge.HasReportTarget)) && child.TodoID == "" {
		return
	}
	// Todo-bound trees bridge terminal failures and explicit reports into upstream supervise_signals.
	if child.TodoID != "" {
		reportKind := ""
		switch ev.Kind {
		case proto.SessionTreeEventErrorFinal:
			reportKind = upReportBlocked
		case proto.SessionTreeEventReport:
			switch ev.ReportKind {
			case upReportBlocked, upReportQuestion, upReportDone:
				reportKind = ev.ReportKind
			}
		}
		if reportKind != "" {
			c.host.EmitTreeSuperviseSignal(ctx, child, parent, ev, reportKind, detail)
		}
	}
	if parentSess, ok := c.host.DecoratedSession(child.ParentMachineID, child.ParentSessionID); ok && parentSess.Assistant {
		if err := c.host.AppendReportFeed(ctx, child.ParentSessionID, cmp.Or(child.TodoID, string(child.EntityRef())), cmp.Or(ev.ReportKind, string(ev.Kind)), detail, ev.Evidence); err != nil {
			c.host.Logf("session_tree event feed %s -> %s: %v", child.EntityRef(), child.ParentEntityRef(), err)
		}
	}
	// For non-Todo trees that pass the context filter, queue an active relay wakeup for the parent
	// Assistant conversation, owning Project Master (+ any extra report_to assistants), or main conversation
	// so final failures are never silently dropped.
	if child.TodoID == "" && ev.Kind == proto.SessionTreeEventErrorFinal {
		c.host.WakeFailureTargets(ctx, child, detail)
	}
}

// ---- Capability 2: Diff Summary on Completion ----

// computeSessionTreeDiff queries the node's read-only git.status helper for an isolated worktree
// and summarizes changed files and +N/-M line stats without ever auto-committing.
func (c *Component) computeSessionTreeDiff(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeDiffSummary, error) {
	if node.Workspace.Mode != proto.WorkspaceModeIsolatedWorktree {
		return proto.SessionTreeDiffSummary{}, nil
	}
	cwd := strings.TrimSpace(node.Workspace.Path)
	if cwd == "" {
		return proto.SessionTreeDiffSummary{}, errors.New("isolated worktree path is empty")
	}
	gctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	var status struct {
		IsRepo bool `json:"is_repo"`
		Files  []struct {
			Path     string `json:"path"`
			Index    string `json:"index"`
			Worktree string `json:"worktree"`
			Added    int    `json:"added"`
			Deleted  int    `json:"deleted"`
			Binary   bool   `json:"binary"`
		} `json:"files"`
	}
	if err := c.host.Call(gctx, node.MachineID, "git.status", map[string]any{"cwd": cwd}, &status); err != nil {
		return proto.SessionTreeDiffSummary{}, err
	}
	if !status.IsRepo {
		return proto.SessionTreeDiffSummary{Summary: "clean (0 files changed)"}, nil
	}
	files := make([]proto.SessionTreeDiffFile, 0, len(status.Files))
	for _, f := range status.Files {
		if f.Index == "?" && f.Worktree == "?" && f.Added == 0 && !f.Binary {
			var diff struct {
				Text      string `json:"diff"`
				Truncated bool   `json:"truncated"`
			}
			if err := c.host.Call(gctx, node.MachineID, "git.diff", map[string]any{"cwd": cwd, "path": f.Path}, &diff); err == nil && !diff.Truncated {
				f.Added, f.Binary = sessiontree.UntrackedDiffStats(diff.Text)
			}
		}
		files = append(files, proto.SessionTreeDiffFile{
			Path:     f.Path,
			Index:    f.Index,
			Worktree: f.Worktree,
			Added:    f.Added,
			Deleted:  f.Deleted,
			Binary:   f.Binary,
		})
	}
	return sessiontree.SummarizeDiffFiles(files), nil
}

// ---- Capability 3: Hibernate & Resume ----

// resampleSessionTreeActive inspects screen output, transcript item count, and live session status
// right before closing a hibernation candidate. Returns true if recent activity is observed.
func (c *Component) resampleSessionTreeActive(ctx context.Context, machine, handle string, allowStarting bool) bool {
	if sess, ok := c.host.DecoratedSession(machine, handle); ok {
		if c.sessionTreeBusy(sess, allowStarting) {
			return true
		}
	} else if sess, ok := c.host.Session(ctx, machine, handle); ok {
		if c.sessionTreeBusy(sess, allowStarting) {
			return true
		}
	}
	key := sessiontree.NodeKey{MachineID: machine, SessionID: handle}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	// Re-sample terminal screen output.
	var screenRes struct {
		Text   string `json:"text"`
		Status string `json:"status"`
	}
	if err := c.host.Call(rctx, machine, "session.screen", map[string]any{"session_id": handle, "lines": 20}, &screenRes); err == nil {
		if screenRes.Status == proto.StatusWorking || screenRes.Status == proto.StatusBlocked {
			return true
		}
		trimmed := strings.TrimSpace(screenRes.Text)
		c.rt.mu.Lock()
		c.rt.ensureLocked()
		prev, hadPrev := c.rt.screenBaseline[key]
		c.rt.screenBaseline[key] = trimmed
		c.rt.mu.Unlock()
		if hadPrev && trimmed != prev {
			return true
		}
	}

	// Re-sample transcript items.
	var itemsRes struct {
		ToSeq int64 `json:"to_seq"`
	}
	if err := c.host.Call(rctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": handle, "limit": 5}, &itemsRes); err == nil {
		count := itemsRes.ToSeq
		c.rt.mu.Lock()
		c.rt.ensureLocked()
		prev, hadPrev := c.rt.itemsBaseline[key]
		c.rt.itemsBaseline[key] = count
		c.rt.mu.Unlock()
		if hadPrev && count > prev {
			return true
		}
	}
	return false
}

func (c *Component) sessionTreeBusy(sess proto.Session, allowStarting bool) bool {
	if allowStarting {
		sess.Starting = false
	}
	return c.host.RuntimeSessionBusy(sess) || sess.PendingInteractions != 0
}

func (c *Component) closeSessionTreeProcess(ctx context.Context, machine, handle, fence string) error {
	return c.closeSessionTreeProcessKind(ctx, machine, handle, fence, false)
}

// closeSessionTreeProcessKind stops a tree node's process. A project manager is
// an Assistant leader: the node hibernates it through the idle-stop path.
// Ordinary tree sessions use the fenced tree stop with activity guards.
func (c *Component) closeSessionTreeProcessKind(ctx context.Context, machine, handle, fence string, assistant bool) error {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var result struct {
		Stopped *bool `json:"stopped"`
	}
	var err error
	if assistant {
		err = c.host.Call(cctx, machine, nodeproto.StopIfIdle, map[string]any{
			"session_id": handle, "retire": true, "stop_cause": proto.StopIdle, "assistant": true,
		}, &result)
	} else {
		params := map[string]any{"session_id": handle, "tree_handover_fence": fence}
		if live, ok := c.sessionTreeLiveSession(ctx, machine, handle); ok && !stoppedAgent(live) && live.Status != proto.StatusOffline {
			params["expected_pane_id"] = live.PaneID
			params["expected_rev"] = live.Rev
			params["expected_updated_at"] = live.UpdatedAt
		}
		err = c.host.Call(cctx, machine, assistantwire.DeviceSessionTreeStop, params, &result)
	}
	if err != nil {
		return err
	}
	if result.Stopped == nil {
		return sessiontree.ErrInvalidState
	}
	// A false receipt means the node refreshed its hosts under the recovery lock and found no running agent.
	return nil
}

// runSessionTreeHibernatePass runs one per-machine hibernation pass in strict priority order:
// (a) startup no-output >= 30m, (b) idle > 120m, (c) >6 live children on machine & LRU idle > 15m,
// capped at 2 reclaimed per machine per pass, with activity re-sampling and two-phase persistence.
func (c *Component) runSessionTreeHibernatePass(ctx context.Context, now time.Time) []proto.SessionTreeHibernateDecision {
	if !c.host.HasHub() && !c.host.HasDevs() {
		return nil
	}
	c.rt.lifecycle.Lock()
	defer c.rt.lifecycle.Unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	st := c.sessionTreeStore()
	all, err := st.SessionTreeListAll(ctx, 2000)
	if err != nil || len(all) == 0 {
		return nil
	}
	cfg := c.sessionTreeRuntimeConfig(ctx)
	liveByKey := make(map[sessiontree.NodeKey]proto.Session)
	for _, ls := range c.treeFleetSessions(true) {
		liveByKey[sessiontree.NodeKey{MachineID: ls.MachineID, SessionID: ls.SessionID}] = ls
	}

	launches, err := st.SessionTreeLaunches(ctx, "")
	if err != nil {
		return nil
	}
	pending := make(map[sessiontree.NodeKey]bool, len(launches))
	for _, op := range launches {
		pending[sessiontree.NodeKey{MachineID: op.MachineID.String(), SessionID: op.SessionID.String()}] = true
	}
	capable := make(map[string]bool)
	for _, m := range c.host.Devices(ctx) {
		capable[m.ID] = m.Reachable && m.SessionTreeLifecycle
	}
	byMachine := make(map[string][]proto.SessionTreeHibernateCandidate)
	nodeByKey := make(map[sessiontree.NodeKey]proto.SessionTreeNode, len(all))
	for _, n := range all {
		nodeByKey[sessiontree.KeyOf(n)] = n
		if n.Depth <= 0 || n.Hibernated || n.Hibernating || n.HandoverPending || pending[sessiontree.KeyOf(n)] {
			continue
		}
		handle := cmp.Or(n.ResumeHandle, n.SessionID)
		machine := sessiontree.RuntimeMachine(n)
		if !capable[machine] {
			continue
		}
		ls, ok := liveByKey[sessiontree.NodeKey{MachineID: machine, SessionID: handle}]
		if !ok || ls.Status == proto.StatusOffline || stoppedAgent(ls) {
			if n.ResumeHandle != "" && (ok || n.State.Terminal()) {
				if m, reachable := c.sessionTreeDevice(ctx, sessiontree.RuntimeMachine(n)); reachable && m.Reachable {
					yes := true
					if claimed, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
						Machine: n.MachineID, Session: n.SessionID, Hibernated: &yes, Hibernating: &yes, HibernatedAt: &now,
					}, n.UpdatedAt); err == nil {
						_, _ = c.finishSessionTreeHibernate(ctx, claimed)
					}
				}
			}
			continue
		}
		c.rt.mu.Lock()
		started := c.rt.sessionStarted[sessiontree.NodeKey{MachineID: machine, SessionID: handle}]
		c.rt.mu.Unlock()
		if started.IsZero() {
			started = n.CreatedAt
		}
		lastAct := ls.UpdatedAt
		if ls.ActivityAt != nil && ls.ActivityAt.After(lastAct) {
			lastAct = *ls.ActivityAt
		}
		if lastAct.IsZero() {
			lastAct = ls.StateSince
		}
		hasOutput := strings.TrimSpace(ls.LastText) != "" || ls.Rev > 0 || ls.ContextTokens > 0
		byMachine[machine] = append(byMachine[machine], proto.SessionTreeHibernateCandidate{
			Node:           n,
			Live:           true,
			Busy:           c.sessionTreeBusy(ls, !hasOutput) || ls.SourceKind == proto.SourceRuntime && ls.PaneID == "" && !ls.Assistant,
			HasOutput:      hasOutput,
			StartedAt:      started,
			LastActivityAt: lastAct,
		})
	}

	machines := make([]string, 0, len(byMachine))
	for m := range byMachine {
		machines = append(machines, m)
	}
	slices.Sort(machines)

	var reclaimed []proto.SessionTreeHibernateDecision
	for _, machine := range machines {
		decisions := sessiontree.SelectHibernateCandidates(byMachine[machine], cfg, now)
		for _, dec := range decisions {
			node, ok := nodeByKey[sessiontree.NodeKey{MachineID: dec.Machine, SessionID: dec.Session}]
			if !ok {
				continue
			}
			handle := cmp.Or(node.ResumeHandle, node.SessionID)
			if c.resampleSessionTreeActive(ctx, sessiontree.RuntimeMachine(node), handle, dec.Reason == proto.HibernateReasonStartupNoOutput) {
				continue
			}
			yes := true
			claim, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
				Machine: node.MachineID, Session: node.SessionID, Hibernated: &yes, Hibernating: &yes,
				HibernatedAt: &now, ResumeHandle: &handle,
			}, node.UpdatedAt)
			if err != nil {
				continue
			}
			updated, err := c.finishSessionTreeHibernate(ctx, claim)
			if err != nil {
				continue
			}
			c.deliverSessionTreeEvent(ctx, updated, proto.SessionTreeEvent{
				Kind: proto.SessionTreeEventHibernated, RootRef: updated.RootEntityRef(), ParentRef: updated.ParentEntityRef(), NodeRef: updated.EntityRef(),
				Text: fmt.Sprintf("Hibernated (%s) after %s; worktree and transcript preserved.", dec.Reason, dec.IdleFor.Round(time.Minute)), CreatedAt: now.UTC(),
			})
			reclaimed = append(reclaimed, dec)
			c.broadcastSessionTreeChanged(ctx)
		}
	}
	return reclaimed
}

func (c *Component) finishSessionTreeHibernate(ctx context.Context, n proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	st := c.sessionTreeStore()
	handle := cmp.Or(n.ResumeHandle, n.SessionID)
	if err := c.closeSessionTreeProcessKind(ctx, sessiontree.RuntimeMachine(n), handle, "", n.Kind == proto.SessionTreeKindProject); err != nil {
		// A busy/unsupported node refused before closing. Keep unknown outcomes fenced until a receipt arrives.
		if c.host.RefusedWith(err, "not_retirable") || c.host.IsNoTerminalStopError(err) {
			keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			no := false
			zero := time.Time{}
			_, _ = st.SessionTreePatchRuntime(keep, proto.SessionTreeRuntimePatch{
				Machine: n.MachineID, Session: n.SessionID, Hibernated: &no, Hibernating: &no, HibernatedAt: &zero,
			}, n.UpdatedAt)
		}
		return proto.SessionTreeNode{}, err
	}
	no := false
	return st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: n.MachineID, Session: n.SessionID, Hibernating: &no,
	}, n.UpdatedAt)
}

func (c *Component) reconcileSessionTreeHibernations(ctx context.Context) int {
	c.rt.lifecycle.Lock()
	defer c.rt.lifecycle.Unlock()
	return c.reconcileSessionTreeHibernationsOnMachine(ctx, "")
}

func (c *Component) reconcileSessionTreeHibernationsOnMachine(ctx context.Context, machine string) int {
	st := c.sessionTreeStore()
	all, err := st.SessionTreeListAll(ctx, 2000)
	if err != nil {
		return 0
	}
	ops, err := st.SessionTreeLaunches(ctx, "")
	if err != nil {
		return 0
	}
	resumes := make(map[sessiontree.NodeKey]bool)
	for _, op := range ops {
		if op.Resume {
			resumes[sessiontree.NodeKey{MachineID: op.MachineID.String(), SessionID: op.SessionID.String()}] = true
		}
	}
	reconciled := 0
	for _, n := range all {
		if machine != "" && sessiontree.RuntimeMachine(n) != machine {
			continue
		}
		if n.HandoverPending && n.Hibernated && !n.State.Terminal() && n.SuccessorRef == "" {
			device, ok := c.sessionTreeDevice(ctx, n.MachineID)
			if !ok || !device.Reachable {
				continue
			}
			if device.SessionTreeLifecycle {
				if _, err := c.finishSessionTreeHandover(ctx, n); err == nil {
					reconciled++
				}
			} else if c.reconcileSessionTreeProcess(ctx, n) {
				reconciled++
			}
			continue
		}
		if !n.Hibernating || resumes[sessiontree.KeyOf(n)] {
			continue
		}
		if c.reconcileSessionTreeProcess(ctx, n) {
			reconciled++
		}
	}
	if reconciled > 0 {
		c.broadcastSessionTreeChanged(ctx)
	}
	return reconciled
}

// A regular Resume can happen outside the tree UI. Reconcile it when the
// node publishes the resumed session, including rows already marked asleep.
func (c *Component) reconcileSessionTreePublications(ctx context.Context, d assistantwire.DeviceSessions) {
	changed := false
	for _, live := range d.Sessions {
		if live.Status == proto.StatusOffline || stoppedAgent(live) {
			continue
		}
		n, err := c.findSessionTreeNode(ctx, d.MachineID, live.SessionID)
		for _, alias := range live.Aliases() {
			if n != nil || err != nil {
				break
			}
			n, err = c.sessionTreeStore().SessionTreeGetByHandle(ctx, d.MachineID, alias)
		}
		if err != nil || n == nil {
			continue
		}
		if n.ResumeHandle != live.SessionID && slices.Contains(live.Aliases(), n.ResumeHandle) {
			changed = c.moveSessionTreeHandle(ctx, *n, live.SessionID) || changed
			n, err = c.sessionTreeStore().SessionTreeGet(ctx, n.MachineID, n.SessionID)
		}
		if err == nil && n != nil && n.Hibernated && !n.Hibernating && !n.HandoverPending {
			changed = c.reconcileSessionTreeProcess(ctx, *n) || changed
		}
	}
	if changed {
		c.broadcastSessionTreeChanged(ctx)
	}
}

func (c *Component) moveSessionTreeHandle(ctx context.Context, n proto.SessionTreeNode, handle string) bool {
	updated, err := c.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: n.MachineID, Session: n.SessionID, ResumeHandle: &handle,
	}, n.UpdatedAt)
	if err != nil {
		return false
	}
	c.host.SyncFoldLink(updated)
	return true
}

func (c *Component) reconcileSessionTreeProcess(ctx context.Context, n proto.SessionTreeNode) bool {
	runtimeMachine := sessiontree.RuntimeMachine(n)
	device, ok := c.sessionTreeDevice(ctx, runtimeMachine)
	if !ok || !device.Reachable {
		return false
	}
	handle := cmp.Or(n.ResumeHandle, n.SessionID)
	if !device.SessionTreeLifecycle {
		live, found := c.sessionTreeLiveSession(ctx, runtimeMachine, handle)
		if !found || live.Status == proto.StatusUnknown || live.Status == "" {
			return false
		}
		return c.settleSessionTreeProcess(ctx, n, live.Status != proto.StatusOffline && !stoppedAgent(live), n.HandoverPending && n.SuccessorRef == "")
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var result struct {
		Live *bool `json:"live"`
	}
	if err := c.host.Call(probe, runtimeMachine, assistantwire.DeviceSessionTreeProcess, map[string]string{"session_id": handle}, &result); err != nil || result.Live == nil {
		return false
	}
	return c.settleSessionTreeProcess(ctx, n, *result.Live, false)
}

func (c *Component) settleSessionTreeProcess(ctx context.Context, n proto.SessionTreeNode, live, abandonHandover bool) bool {
	hibernated, clear := !live, false
	if !abandonHandover && !n.Hibernating && n.Hibernated == hibernated {
		return false
	}
	var since *time.Time
	if !hibernated {
		since = new(time.Time)
	}
	patch := proto.SessionTreeRuntimePatch{
		Machine: n.MachineID, Session: n.SessionID, Hibernated: &hibernated, Hibernating: &clear, HibernatedAt: since,
	}
	if abandonHandover {
		patch.HandoverPending = &clear
	}
	_, err := c.sessionTreeStore().SessionTreePatchRuntime(ctx, patch, n.UpdatedAt)
	return err == nil
}

func (c *Component) sessionTreeResume(ctx context.Context, req proto.SessionTreeResumeRequest) (proto.SessionTreeNode, error) {
	node, err := c.sessionTreeRequestNode(ctx, req.Machine, req.Session)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	return c.resumeSessionTreeNode(ctx, sessiontree.KeyOf(*node))
}

func (c *Component) resumeSessionTreeNode(ctx context.Context, key sessiontree.NodeKey) (proto.SessionTreeNode, error) {
	c.rt.lifecycle.Lock()
	defer c.rt.lifecycle.Unlock()
	mid, sid := key.MachineID, key.SessionID
	st := c.sessionTreeStore()
	node, err := st.SessionTreeGet(ctx, mid, sid)
	if err != nil || node == nil {
		return proto.SessionTreeNode{}, cmp.Or(err, sessiontree.ErrNodeNotFound)
	}
	if node.Observed {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	if node.Kind == proto.SessionTreeKindProject {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %w", sessiontree.ErrInvalidState, i18n.Err("project.use_project_route"))
	}
	runtimeMachine := sessiontree.RuntimeMachine(*node)
	if node.Hibernating && !node.HandoverPending && !c.sessionTreeLifecycleCapable(ctx, runtimeMachine) &&
		c.reconcileSessionTreeHibernationsOnMachine(ctx, runtimeMachine) > 0 {
		node, err = st.SessionTreeGet(ctx, mid, sid)
		if err != nil || node == nil {
			return proto.SessionTreeNode{}, cmp.Or(err, sessiontree.ErrNodeNotFound)
		}
	}
	if node.Hibernating || node.HandoverPending || node.State.Terminal() {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	if !node.Hibernated {
		return *node, nil
	}
	m, reachable := c.sessionTreeDevice(ctx, sessiontree.RuntimeMachine(*node))
	if !reachable || !m.Reachable {
		return proto.SessionTreeNode{}, fmt.Errorf("machine %s is offline; cannot resume %s", node.MachineID, node.EntityRef())
	}

	resumeHandle := cmp.Or(strings.TrimSpace(node.ResumeHandle), node.SessionID)
	cwd := cmp.Or(strings.TrimSpace(node.Workspace.Path), strings.TrimSpace(node.Workspace.BaseCWD))
	if node.Depth > 0 && node.Policy.AllowWrite {
		cwd, err = c.verifiedSessionTreeWorktree(ctx, *node)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
	}
	params := map[string]any{
		"cwd":                   cwd,
		"resume_session_id":     resumeHandle,
		"tree_session_id":       node.SessionID,
		"tree_handover_release": sessionTreeHandoverFence(*node),
		"tab_name":              cmp.Or(node.Title, node.SessionID),
	}
	if err := c.host.ApplyModel(ctx, "agent.new", params); err != nil {
		c.host.Logf("session_tree resume %s: applyModel fallback: %v", node.EntityRef(), err)
	}
	applySessionTreePermission(params, node.Policy.AllowWrite || node.Depth == 0)
	if node.Depth > 0 && node.Policy.AllowWrite {
		params["tree_writer"] = true
		params["prompt_language"] = c.host.Lang(ctx)
		params["worktree_engine"] = node.Workspace.EngineKind
		// The node retains the writer's original launcher on resume.
		delete(params, "launcher")
		launcher, err := c.sessionTreeResumeLauncher(ctx, runtimeMachine, resumeHandle)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		if launcher != "" {
			params["launcher"] = launcher
		}
		delete(params, "model")
		delete(params, "effort")
	}
	op := assistantwire.SessionTreeLaunchOperation{
		OperationID: sessionTreeOperationID("resume", mid, sid, node.UpdatedAt.Format(time.RFC3339Nano)),
		MachineID:   wireids.MachineID(mid), SessionID: wireids.SessionID(sid),
		Target: wireids.SessionID(resumeHandle), Resume: true, Phase: assistantwire.SessionTreeLaunchDispatched,
	}
	params["op_id"] = sessionTreeNodeOperation(op.OperationID, node.Depth > 0 && node.Policy.AllowWrite)
	op.StartParams, err = json.Marshal(params)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if !m.SessionTreeLifecycle {
		return c.resumeSessionTreeOnOlderNode(ctx, *node, params)
	}
	res := assistantwire.SessionTreeLaunchReservation{
		OperationID: op.OperationID, Target: op.Target, StartParams: op.StartParams, Resume: true,
	}
	if _, err := st.SessionTreeClaimResume(ctx, *node, c.sessionTreeRuntimeConfig(ctx).MaxLiveChildrenPerMachine, res); err != nil {
		return proto.SessionTreeNode{}, err
	}
	updated, err := c.sendSessionTreeStart(ctx, m.ID, op)
	if err == nil {
		c.broadcastSessionTreeChanged(ctx)
	}
	return updated, err
}

func (c *Component) resumeSessionTreeOnOlderNode(ctx context.Context, n proto.SessionTreeNode, params map[string]any) (proto.SessionTreeNode, error) {
	st := c.sessionTreeStore()
	nodes, err := st.SessionTreeListByRoot(ctx, n.RootMachineID, n.RootSessionID)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if err := sessiontree.CheckResumeBudget(nodes, n); err != nil {
		return proto.SessionTreeNode{}, err
	}
	live, err := st.SessionTreeListAll(ctx, 2000)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	runtimeMachine := sessiontree.RuntimeMachine(n)
	count := 0
	for _, row := range live {
		if sessiontree.RuntimeMachine(row) == runtimeMachine && row.Depth > 0 && row.ResumeHandle != "" && (!row.Hibernated || row.Hibernating) {
			count++
		}
	}
	if err := sessiontree.CheckMachineLiveCap(runtimeMachine, count, c.sessionTreeRuntimeConfig(ctx)); err != nil {
		return proto.SessionTreeNode{}, err
	}
	method := assistantwire.DeviceSessionStart
	if n.Depth > 0 && n.Policy.AllowWrite {
		method = assistantwire.DeviceSessionTreeWriterStart
	}
	var receipt struct {
		Session proto.Session `json:"session"`
	}
	if err := c.host.Call(ctx, runtimeMachine, method, params, &receipt); err != nil {
		return proto.SessionTreeNode{}, err
	}
	handle := receipt.Session.SessionID
	if handle == "" {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	no, zero, state := false, time.Time{}, proto.SessionTreeStateActive
	updated, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: n.MachineID, Session: n.SessionID, Hibernated: &no, Hibernating: &no, HibernatedAt: &zero,
		ResumeHandle: &handle, State: &state,
	}, n.UpdatedAt)
	if err == nil {
		c.host.SyncFoldLink(updated)
		c.broadcastSessionTreeChanged(ctx)
	}
	return updated, err
}

func sessionTreeHandoverFence(n proto.SessionTreeNode) string {
	if n.HandoverArtifact == "" || n.HibernatedAt.IsZero() {
		return ""
	}
	return n.HibernatedAt.UTC().Format(time.RFC3339Nano)
}

// ---- Capability 4: Errors Back to the Tree + Turn Completion ----

func (c *Component) sessionTreeLiveSession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	if sess, ok := c.host.DecoratedSession(machine, sid); ok {
		return sess, true
	}
	if c.host.HasHub() || c.host.HasDevs() {
		if sess, ok := c.host.Session(ctx, machine, sid); ok {
			return sess, true
		}
	}
	for _, item := range c.host.FleetShownSessions()[machine] {
		if item.SessionID == sid {
			return item, true
		}
	}
	return proto.Session{}, false
}

// sessionTreeTurnSettled observes a settled turn on any session tree node.
// Structured turn errors are checked FIRST so an errored turn never flashes 'done'.
// On error-free completion, isolated_worktree children compute uncommitted git diff summaries.
func (c *Component) sessionTreeTurnSettled(ctx context.Context, machine, sid string) {
	node, err := c.findSessionTreeNode(ctx, machine, sid)
	if err != nil || node == nil || node.Observed || node.State.Terminal() || node.Hibernated || node.Hibernating {
		return
	}
	if node.Depth == 0 && c.host.IsMainRootSession(ctx, node.MachineID, node.SessionID) {
		return
	}
	sess, ok := c.sessionTreeLiveSession(ctx, machine, sid)
	if !ok || sess.Status == proto.StatusWorking || sess.Starting {
		return
	}
	now := time.Now().UTC()

	// 1. Check structured turn errors BEFORE marking a turn done so an errored turn never flashes 'done'.
	turnErr, turnKind, turnCode := c.host.LatestTurnError(sess)
	if strings.TrimSpace(turnErr) != "" || strings.TrimSpace(turnKind) != "" || strings.TrimSpace(turnCode) != "" {
		anchor := sessionTreeRetryAnchor(sess, turnErr, turnKind, turnCode)
		cfg := c.sessionTreeRuntimeConfig(ctx)
		dec := sessiontree.NextErrorTransition(*node, anchor, turnErr, turnKind, turnCode, cfg, now)
		if dec.NoOp {
			return
		}
		st := dec.NextState
		rc := dec.RetryCount
		ra := dec.RetryAfter
		anc := dec.RetryAnchor
		lastErr := textfmt.Clip(textfmt.OneLine(turnErr), 300)
		lastKind := cmp.Or(turnKind, string(dec.Class))
		var notifiedPtr *bool
		var events []proto.SessionTreeEvent
		if sessiontree.IsProjectSessionID(node.SessionID) && st.Terminal() {
			st = proto.SessionTreeStateActive
		}
		if dec.EmitParentEvent {
			t := true
			notifiedPtr = &t
			if node.ParentSessionID != "" {
				events = append(events, makeSessionTreeEvent(proto.SessionTreeEvent{
					Kind: proto.SessionTreeEventErrorFinal, RootRef: node.RootEntityRef(), ParentRef: node.ParentEntityRef(), NodeRef: node.EntityRef(),
					Text: lastErr, Suggestion: dec.Suggestion, CreatedAt: now,
				}))
			}
		}
		c.rt.lifecycle.Lock()
		updated, perr := c.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
			Machine: node.MachineID, Session: node.SessionID, State: &st,
			RetryCount: &rc, RetryAfter: &ra, RetryAnchor: &anc, LastError: &lastErr, LastErrorKind: &lastKind, FinalFailureNotified: notifiedPtr,
		}, node.UpdatedAt, events...)
		c.rt.lifecycle.Unlock()
		if perr != nil {
			c.host.Logf("session_tree error transition %s: %v", node.EntityRef(), perr)
			return
		}
		for _, ev := range events {
			c.publishSessionTreeReport(ctx, updated, ev)
		}
		c.broadcastSessionTreeChanged(ctx)
		return
	}

	// 2. Clean turn completion (no error): reset transient retry counters if recovering from retrying.
	patch := proto.SessionTreeRuntimePatch{
		Machine: node.MachineID,
		Session: node.SessionID,
	}
	changed := false
	if node.State == proto.SessionTreeStateRetrying || node.RetryCount > 0 || node.LastError != "" {
		zero := 0
		empty := ""
		zeroTime := time.Time{}
		patch.RetryCount = &zero
		patch.RetryAfter = &zeroTime
		patch.LastError = &empty
		patch.LastErrorKind = &empty
		changed = true
	}

	// 3. For isolated_worktree children, compute uncommitted git diff summary without auto-committing.
	if node.Depth > 0 && node.Workspace.Mode == proto.WorkspaceModeIsolatedWorktree && strings.TrimSpace(node.Workspace.Path) != "" {
		if diff, derr := c.computeSessionTreeDiff(ctx, *node); derr == nil {
			d := diff.Dirty
			summary := sessiontree.FormatArtifactSummaryWithDiff(node.ArtifactSummary, diff)
			patch.Dirty = &d
			patch.ArtifactSummary = &summary
			if diff.Dirty {
				inRev := proto.SessionTreeStateInReview
				patch.State = &inRev
			} else if node.State == proto.SessionTreeStateRetrying {
				active := proto.SessionTreeStateActive
				patch.State = &active
			}
			changed = true
		}
	} else if node.State == proto.SessionTreeStateRetrying {
		active := proto.SessionTreeStateActive
		patch.State = &active
		changed = true
	}

	if changed {
		c.rt.lifecycle.Lock()
		_, err := c.sessionTreeStore().SessionTreePatchRuntime(ctx, patch, node.UpdatedAt)
		c.rt.lifecycle.Unlock()
		if err == nil {
			c.broadcastSessionTreeChanged(ctx)
		}
	}
}

func sessionTreeRetryAnchor(sess proto.Session, turnErr, turnKind, turnCode string) string {
	return fmt.Sprintf("rev:%d|up:%d|k:%s|c:%s|e:%s",
		sess.Rev, sess.UpdatedAt.UTC().UnixNano(), turnKind, turnCode, textfmt.Clip(textfmt.OneLine(turnErr), 80))
}

// runSessionTreeRetryPass dispatches due bounded retries for nodes in state='retrying'.
func (c *Component) runSessionTreeRetryPass(ctx context.Context, now time.Time) int {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	st := c.sessionTreeStore()
	all, err := st.SessionTreeListAll(ctx, 2000)
	if err != nil {
		return 0
	}
	cfg := c.sessionTreeRuntimeConfig(ctx)
	retried := 0
	for _, n := range all {
		if n.State != proto.SessionTreeStateRetrying || n.Hibernated || n.Hibernating || now.Before(n.RetryAfter) {
			continue
		}
		if n.RetryAfter.IsZero() && now.Sub(n.UpdatedAt) <= 30*time.Second {
			continue // a retry was claimed; give its bounded RPC time to finish
		}
		if c.dispatchSessionTreeRetry(ctx, n, cfg.MaxRetries) {
			retried++
		}
	}
	return retried
}

func (c *Component) dispatchSessionTreeRetry(ctx context.Context, n proto.SessionTreeNode, limit int) bool {
	c.rt.lifecycle.Lock()
	var publish func()
	defer func() {
		c.rt.lifecycle.Unlock()
		if publish != nil {
			publish()
		}
	}()
	st := c.sessionTreeStore()
	runtimeMachine := sessiontree.RuntimeMachine(n)
	terminal := n.RetryAfter.IsZero() || n.RetryCount < 1 || n.RetryCount > limit
	if !terminal {
		if !c.sessionTreeLifecycleCapable(ctx, runtimeMachine) {
			return false
		}
	}
	zero := time.Time{}
	claim, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: n.MachineID, Session: n.SessionID, RetryAfter: &zero,
	}, n.UpdatedAt)
	if err != nil {
		return false
	}
	next := proto.SessionTreeStateActive
	var failure string
	var deferUntil *time.Time
	if terminal {
		failure = claim.LastError
		if failure == "" {
			failure = string(proto.SessionTreeStateError)
		}
	} else {
		sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := c.host.Call(sctx, runtimeMachine, assistantwire.DeviceSessionTreeIdleSend, map[string]any{
			"session_id":    cmp.Or(n.ResumeHandle, n.SessionID),
			"text":          "Previous turn hit a transient error. Please retry and continue from where you left off.",
			"client_msg_id": string(sessionTreeOperationID("retry", n.MachineID, n.SessionID, n.RetryAnchor, strconv.Itoa(n.RetryCount))),
		}, nil)
		cancel()
		if err != nil {
			if c.host.RefusedWith(err, "agent_busy") {
				delay := 15 * time.Second
				if cfg := c.sessionTreeRuntimeConfig(ctx); len(cfg.RetryBackoffSeconds) > 0 && cfg.RetryBackoffSeconds[0] > 0 {
					delay = time.Duration(cfg.RetryBackoffSeconds[0]) * time.Second
				}
				retryAt := time.Now().UTC().Add(delay)
				next = proto.SessionTreeStateRetrying
				deferUntil = &retryAt
			} else {
				failure = textfmt.Clip(textfmt.OneLine(err.Error()), 300)
			}
		}
	}
	patch := proto.SessionTreeRuntimePatch{Machine: n.MachineID, Session: n.SessionID, State: &next, RetryAfter: deferUntil}
	var events []proto.SessionTreeEvent
	if failure != "" {
		next = proto.SessionTreeStateError
		if sessiontree.IsProjectSessionID(n.SessionID) {
			next = proto.SessionTreeStateActive
		}
		patch.LastError = &failure
		yes := true
		patch.FinalFailureNotified = &yes
		if !n.FinalFailureNotified && n.ParentSessionID != "" {
			events = append(events, makeSessionTreeEvent(proto.SessionTreeEvent{
				Kind: proto.SessionTreeEventErrorFinal, RootRef: n.RootEntityRef(), ParentRef: n.ParentEntityRef(), NodeRef: n.EntityRef(), Text: failure,
			}))
		}
	}
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	updated, err := st.SessionTreePatchRuntime(keep, patch, claim.UpdatedAt, events...)
	if err != nil {
		return false
	}
	publish = func() {
		for _, ev := range events {
			c.publishSessionTreeReport(context.WithoutCancel(ctx), updated, ev)
		}
		c.broadcastSessionTreeChanged(context.WithoutCancel(ctx))
	}
	return failure == "" && deferUntil == nil
}

// ---- Capability 5: Handover for Long-Lived Parents ----

// runSessionTreeHandoverPass checks long-lived parent nodes whose context usage has passed
// HandoverContextPct (default 60%) while idle with nothing queued, and asks them to write a
// handover snapshot (state, decisions, open children, next steps).
func (c *Component) runSessionTreeHandoverPass(ctx context.Context) int {
	st := c.sessionTreeStore()
	all, err := st.SessionTreeListAll(ctx, 2000)
	if err != nil || len(all) == 0 {
		return 0
	}
	cfg := c.sessionTreeRuntimeConfig(ctx)
	openChildrenByParent := make(map[sessiontree.NodeKey][]string)
	for _, n := range all {
		if n.ParentMachineID == "" || n.ParentSessionID == "" || n.State.Terminal() {
			continue
		}
		pk := sessiontree.NodeKey{MachineID: n.ParentMachineID, SessionID: n.ParentSessionID}
		label := fmt.Sprintf("%s (%s, state=%s)", cmp.Or(n.Title, n.SessionID), n.EntityRef(), n.State)
		openChildrenByParent[pk] = append(openChildrenByParent[pk], label)
	}
	liveByKey := make(map[sessiontree.NodeKey]proto.Session)
	for _, ls := range c.liveFleetSessions() {
		liveByKey[sessiontree.NodeKey{MachineID: ls.MachineID, SessionID: ls.SessionID}] = ls
	}
	requested := 0
	for _, n := range all {
		kids := openChildrenByParent[sessiontree.KeyOf(n)]
		if len(kids) == 0 || n.Observed || sessiontree.IsProjectSessionID(n.SessionID) {
			continue
		}
		if !c.sessionTreeLifecycleCapable(ctx, n.MachineID) {
			continue
		}
		handle := cmp.Or(n.ResumeHandle, n.SessionID)
		ls, ok := liveByKey[sessiontree.NodeKey{MachineID: n.MachineID, SessionID: handle}]
		if !ok {
			continue
		}
		if snapshot, ready := sessionTreeHandoverReply(n, ls.LastText); ready && !c.sessionTreeBusy(ls, false) {
			_, _ = c.completeSessionTreeHandover(ctx, proto.SessionTreeHandoverRequest{
				Machine: n.MachineID, Session: n.SessionID,
				Snapshot: proto.SessionTreeHandoverSnapshot{NodeRef: n.EntityRef(), State: snapshot},
			}, n.UpdatedAt)
			continue
		}
		idle := !c.host.RuntimeSessionBusy(ls) && ls.Status != proto.StatusOffline && !stoppedAgent(ls)
		queued := len(ls.Queued)
		if _, hasBrief := c.sessionTreePendingBrief(n.MachineID, handle); hasBrief {
			queued++
		}
		if !sessiontree.ShouldHandover(n, int(ls.ContextTokens), int(ls.ContextWindow), idle, queued, true, cfg) {
			continue
		}
		if c.dispatchSessionTreeHandoverPrompt(ctx, n, handle, kids) {
			requested++
		}
	}
	return requested
}

func (c *Component) dispatchSessionTreeHandoverPrompt(ctx context.Context, n proto.SessionTreeNode, handle string, kids []string) bool {
	c.rt.lifecycle.Lock()
	defer c.rt.lifecycle.Unlock()
	st := c.sessionTreeStore()
	current, err := st.SessionTreeGet(ctx, n.MachineID, n.SessionID)
	if err != nil || current == nil || !c.sessionTreeLifecycleCapable(ctx, n.MachineID) ||
		sessiontree.CheckRuntimeVersion(*current, n.UpdatedAt) != nil ||
		current.State.Terminal() || current.State == proto.SessionTreeStateInReview || !c.sessionTreeLaunchSettled(ctx, *current) {
		return false
	}
	marker := sessionTreeHandoverMarker(n)
	prompt := sessiontree.HandoverPrompt(n, kids) + "\nBegin the snapshot with this line: " + marker
	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	err = c.host.Call(sctx, n.MachineID, assistantwire.DeviceSessionTreeIdleSend, map[string]any{
		"session_id": handle, "text": prompt, "client_msg_id": marker,
	}, nil)
	cancel()
	if err != nil {
		return false
	}
	pending := true
	if _, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: n.MachineID, Session: n.SessionID, HandoverPending: &pending,
	}, n.UpdatedAt); err != nil {
		return false
	}
	return true
}

func sessionTreeHandoverMarker(n proto.SessionTreeNode) string {
	return "tree-handover:" + n.SessionID + ":" + strconv.Itoa(n.HandoverCount+1)
}

func sessionTreeHandoverReply(n proto.SessionTreeNode, text string) (string, bool) {
	line, body, _ := strings.Cut(strings.TrimSpace(text), "\n")
	body = strings.TrimSpace(body)
	return body, !n.State.Terminal() && n.State != proto.SessionTreeStateInReview && n.HandoverPending && !n.Hibernated && !n.Hibernating && line == sessionTreeHandoverMarker(n) && body != ""
}

func (c *Component) completeSessionTreeHandover(ctx context.Context, req proto.SessionTreeHandoverRequest, expected time.Time) (proto.SessionTreeNode, error) {
	if sessiontree.IsProjectSessionID(req.Session) {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	c.rt.lifecycle.Lock()
	defer c.rt.lifecycle.Unlock()
	mid := strings.TrimSpace(req.Machine)
	sid := strings.TrimSpace(req.Session)
	if mid == "" || sid == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
	}
	st := c.sessionTreeStore()
	node, err := st.SessionTreeGet(ctx, mid, sid)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if node == nil {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, sid)
	}
	if !expected.IsZero() && (node.State == proto.SessionTreeStateInReview ||
		!node.HandoverPending || sessiontree.CheckRuntimeVersion(*node, expected) != nil) {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	if target, exists := strings.CutPrefix(string(node.SuccessorRef), string(proto.SessionEntityRef(mid, ""))); exists {
		opID := sessionTreeOperationID("handover", mid, sid, target)
		if next, found, err := c.sessionTreeLaunchResult(ctx, opID, true); found || err != nil {
			return next, err
		}
		// Continuations created before launch attempts had their own operation IDs.
		if next, found, err := c.sessionTreeLaunchResult(ctx, sessionTreeOperationID("handover", mid, sid), true); found || err != nil {
			return next, err
		}
	}
	if !c.sessionTreeLaunchSettled(ctx, *node) {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: predecessor start is awaiting confirmation", sessiontree.ErrInvalidState)
	}
	if node.HandoverPending && node.Hibernated && !node.State.Terminal() {
		return c.finishSessionTreeHandover(ctx, *node)
	}
	if node.Hibernating || node.State.Terminal() {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: cannot hand over terminal node (%s)", sessiontree.ErrInvalidState, node.State)
	}

	// Populate open children automatically if caller left them empty.
	snap := req.Snapshot
	if snap.NodeRef == "" {
		snap.NodeRef = node.EntityRef()
	}
	if len(snap.OpenChildren) == 0 {
		if treeNodes, err := st.SessionTreeListByRoot(ctx, node.RootMachineID, node.RootSessionID); err == nil {
			for _, child := range treeNodes {
				if child.ParentMachineID == node.MachineID && child.ParentSessionID == node.SessionID && !child.State.Terminal() {
					snap.OpenChildren = append(snap.OpenChildren, fmt.Sprintf("%s (%s, state=%s)",
						cmp.Or(child.Title, child.SessionID), child.EntityRef(), child.State))
				}
			}
		}
	}

	cfg := c.sessionTreeRuntimeConfig(ctx)
	artifact := sessiontree.AssembleHandoverArtifact(snap, cfg.HandoverBudgetBytes)

	// Reuse compact_recovery.go to append any bound to-do decisions/pins within the remaining 10 KB budget.
	startupContext := artifact
	if remaining := cfg.HandoverBudgetBytes - len(artifact) - 2; remaining >= 512 {
		if extra := strings.TrimSpace(c.host.CompactRecoveryExtra(ctx, node.MachineID, node.SessionID, remaining)); extra != "" {
			if len(artifact)+2+len(extra) <= cfg.HandoverBudgetBytes {
				startupContext = artifact + "\n\n" + extra
			}
		}
	}

	if !c.sessionTreeLifecycleCapable(ctx, node.MachineID) {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	yes := true
	fenceAt := time.Now().UTC()
	needsStop := !node.Hibernated
	claim, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: mid, Session: sid, HandoverPending: &yes, HandoverArtifact: &startupContext,
		Hibernated: &yes, Hibernating: &needsStop, HibernatedAt: &fenceAt,
	}, node.UpdatedAt)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	return c.finishSessionTreeHandover(ctx, claim)
}

func (c *Component) finishSessionTreeHandover(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	st := c.sessionTreeStore()
	m, ok := c.sessionTreeDevice(ctx, node.MachineID)
	if !ok || !m.Reachable || !m.SessionTreeLifecycle {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	if node.SuccessorRef != "" || !c.sessionTreeLaunchSettled(ctx, node) {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	if err := c.closeSessionTreeProcess(ctx, node.MachineID, cmp.Or(node.ResumeHandle, node.SessionID), sessionTreeHandoverFence(node)); err != nil {
		// A definite refusal leaves the predecessor where it was before the transition.
		if c.host.RefusedWith(err, "not_retirable") || c.host.IsNoTerminalStopError(err) {
			no, asleep := false, !node.Hibernating
			_, _ = st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
				Machine: node.MachineID, Session: node.SessionID, HandoverPending: &no, Hibernated: &asleep, Hibernating: &no,
			}, node.UpdatedAt)
		}
		return proto.SessionTreeNode{}, err
	}
	if node.Hibernating {
		no := false
		stopped, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
			Machine: node.MachineID, Session: node.SessionID, Hibernating: &no,
		}, node.UpdatedAt)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		node = stopped
	}
	target := newStartSessionID()
	reservation := assistantwire.SessionTreeLaunchReservation{
		OperationID: sessionTreeOperationID("handover", node.MachineID, node.SessionID, target), Target: wireids.SessionID(target),
		Brief: node.HandoverArtifact, MachineCap: c.sessionTreeRuntimeConfig(ctx).MaxLiveChildrenPerMachine,
	}
	aliases := slices.Concat(c.host.PhysicalAliases(node.MachineID), c.host.PhysicalAliases(sessiontree.RuntimeMachine(node)))
	continued, err := st.SessionTreeContinueNode(ctx, node.MachineID, node.SessionID, node.UpdatedAt, reservation, aliases...)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	op := assistantwire.SessionTreeLaunchOperation{
		OperationID: reservation.OperationID, MachineID: wireids.MachineID(continued.MachineID), SessionID: wireids.SessionID(continued.SessionID), Target: reservation.Target, Phase: assistantwire.SessionTreeLaunchReserved,
	}
	return c.dispatchSessionTreeContinuation(ctx, m, continued, op)
}

func (c *Component) isLegacyCommittedContinuation(ctx context.Context, next proto.SessionTreeNode) bool {
	if next.PredecessorRef == "" {
		return false
	}
	oldID, ok := strings.CutPrefix(string(next.PredecessorRef), string(proto.SessionEntityRef(next.MachineID, "")))
	if !ok || oldID == "" {
		return false
	}
	old, err := c.sessionTreeStore().SessionTreeGet(ctx, next.MachineID, oldID)
	return err == nil && old != nil && old.SuccessorRef == next.EntityRef() && !old.HandoverPending && old.State == proto.SessionTreeStateCompleted
}

func (c *Component) ensureSessionTreeContinuationFence(ctx context.Context, next proto.SessionTreeNode) error {
	oldID, _ := strings.CutPrefix(string(next.PredecessorRef), string(proto.SessionEntityRef(next.MachineID, "")))
	st := c.sessionTreeStore()
	old, err := st.SessionTreeGet(ctx, next.MachineID, oldID)
	if err != nil {
		return err
	}
	legacyCommitted := old != nil && old.SuccessorRef == next.EntityRef() && !old.HandoverPending && old.State == proto.SessionTreeStateCompleted
	if old == nil || old.SuccessorRef != next.EntityRef() || (!legacyCommitted && (old.State.Terminal() || !old.HandoverPending)) {
		return sessiontree.ErrInvalidState
	}
	if legacyCommitted {
		fence := cmp.Or(sessionTreeHandoverFence(*old), "legacy-handover:"+next.SessionID)
		return c.closeSessionTreeProcess(ctx, sessiontree.RuntimeMachine(*old), cmp.Or(old.ResumeHandle, old.SessionID), fence)
	}
	if old.HibernatedAt.IsZero() {
		now := time.Now().UTC()
		updated, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
			Machine: old.MachineID, Session: old.SessionID, HibernatedAt: &now,
		}, old.UpdatedAt)
		if err != nil {
			return err
		}
		old = &updated
	}
	return c.closeSessionTreeProcess(ctx, sessiontree.RuntimeMachine(*old), cmp.Or(old.ResumeHandle, old.SessionID), sessionTreeHandoverFence(*old))
}

func (c *Component) continuationPool(ctx context.Context, n proto.SessionTreeNode) (*proto.ExecutionPoolResolveResult, error) {
	if n.DefaultPool == "" {
		return nil, nil
	}
	if _, found := c.host.LookupEffectivePool(ctx, n.DefaultPool); !found {
		return nil, nil
	}
	res, err := c.host.ResolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
		Pool: n.DefaultPool, StickyMachine: n.MachineID, AllowedMachines: []string{n.MachineID},
	}, c.host.Lang(ctx))
	if err != nil {
		return nil, err
	}
	if res.Kind == proto.ExecutionPoolNode && res.Machine == n.MachineID && !res.Saturated {
		return &res, nil
	}
	return nil, nil
}

func (c *Component) continuationStartParams(ctx context.Context, m assistantwire.Device, n proto.SessionTreeNode, op assistantwire.SessionTreeLaunchOperation) (json.RawMessage, error) {
	pool, err := c.continuationPool(ctx, n)
	if err != nil {
		return nil, err
	}
	return c.sessionTreeStartParams(ctx, m, n, proto.SessionTreeSpawnRequest{}, pool, op)
}

func (c *Component) dispatchSessionTreeContinuation(ctx context.Context, m assistantwire.Device, n proto.SessionTreeNode, op assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error) {
	pool, err := c.continuationPool(ctx, n)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	return c.dispatchReservedSessionTreeLaunch(ctx, m, n, n, proto.SessionTreeSpawnRequest{}, pool, op)
}

// ---- Background Runtime Loop ----

func (c *Component) reconcileSessionTreeFleet(ctx context.Context) {
	byMachine := make(map[string][]proto.Session)
	for _, live := range c.liveFleetSessions() {
		byMachine[live.MachineID] = append(byMachine[live.MachineID], live)
	}
	c.rt.lifecycle.Lock()
	defer c.rt.lifecycle.Unlock()
	for machine, sessions := range byMachine {
		c.reconcileSessionTreePublications(ctx, assistantwire.DeviceSessions{MachineID: machine, Sessions: sessions})
		c.drainSessionTreeBriefs(ctx, machine, sessions)
	}
}

func (c *Component) sessionTreeRuntimeLoop(ctx context.Context) {
	interval := c.rt.runtimePassTick
	if interval <= 0 {
		interval = sessionTreeRuntimeTick
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if c.host.Hello(ctx).Assistant.Standby {
				continue
			}
			now := time.Now().UTC()
			c.reconcileSessionTreeLaunches(ctx)
			c.reconcileSessionTreeHibernations(ctx)
			c.reconcileSessionTreeFleet(ctx)
			c.runSessionTreeRetryPass(ctx, now)
			c.runSessionTreeHibernatePass(ctx, now)
			c.runSessionTreeHandoverPass(ctx)
		}
	}
}
