package assistant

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
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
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
func (s *Service) findSessionTreeNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	return s.resolveSessionTreeNode(ctx, session, s.physicalAliases(machine)...)
}

func (s *Service) resolveSessionTreeNode(ctx context.Context, session string, machines ...string) (*proto.SessionTreeNode, error) {
	st := s.sessionTreeStore()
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
		if live, ok := s.sessionTreeLiveSession(ctx, m, trimmed); ok && live.SessionID == trimmed {
			for _, alias := range live.Aliases() {
				if n, err := st.SessionTreeGetByHandle(ctx, m, alias); err != nil || n != nil {
					return n, err
				}
			}
		}
	}
	return nil, nil
}

func (s *Service) sessionTreeStartParams(ctx context.Context, m Device, planned proto.SessionTreeNode, req proto.SessionTreeSpawnRequest, poolRes *proto.ExecutionPoolResolveResult, op assistantwire.SessionTreeLaunchOperation) (json.RawMessage, error) {
	cwd := cmp.Or(strings.TrimSpace(planned.Workspace.Path), strings.TrimSpace(planned.Workspace.BaseCWD))
	params := map[string]any{
		"cwd":             cwd,
		"op_id":           sessionTreeNodeOperation(op.OperationID, planned.Depth > 0 && planned.Policy.AllowWrite),
		"session_id":      op.Target,
		"tree_session_id": planned.SessionID,
		"tab_name":        cmp.Or(strings.TrimSpace(planned.Title), localTabName(req.Prompt)),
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
		if err := s.applyModel(ctx, "agent.new", params); err != nil {
			s.logf("session_tree spawn %s: applyModel fallback: %v", planned.EntityRef(), err)
		}
	}
	applySessionTreePermission(params, planned.Policy.AllowWrite)
	if _, err := s.agentStartedHost(ctx, m, params); err != nil {
		return nil, err
	}
	if planned.Depth > 0 && planned.Policy.AllowWrite {
		params["tree_writer"] = true
		params["prompt_language"] = s.lang(ctx)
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

// SessionTreePendingBrief returns the queued brief text for (machine, session), if not yet delivered.
func (s *Service) SessionTreePendingBrief(machine, session string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	briefs, err := s.sessionTreeStore().SessionTreeBriefs(ctx, machine)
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

func (s *Service) sessionTreeSessionsChanged(ctx context.Context, d DeviceSessions) {
	var live []string
	for _, session := range d.Sessions {
		if readyRegisteredSession(session) {
			live = append(live, session.SessionID)
		}
	}
	if err := s.sessionTreeStore().SessionTreeObserveRegisteredSessions(ctx, d.MachineID, live); err != nil {
		s.logf("observe registered tree sessions: %v", err)
	}
	if !s.sessionTreeRT.lifecycle.TryLock() {
		return
	}
	defer s.sessionTreeRT.lifecycle.Unlock()
	s.reconcileSessionTreePublications(ctx, d)
	s.reconcileSessionTreeHibernationsOnMachine(ctx, d.MachineID)
	s.drainSessionTreeBriefs(ctx, d.MachineID, d.Sessions)
}

func readyRegisteredSession(s proto.Session) bool {
	return s.SessionID != "" && !s.Assistant && !s.IsDeleted() && !s.Archived &&
		s.Status != proto.StatusOffline && !stoppedAgent(s) && !sessiontree.IsProjectSessionID(s.SessionID)
}

// DrainSessionTreeBriefs delivers the stored startup text using a stable node message ID.
func (s *Service) DrainSessionTreeBriefs(ctx context.Context, machine string, sessions []proto.Session) int {
	s.sessionTreeRT.lifecycle.Lock()
	defer s.sessionTreeRT.lifecycle.Unlock()
	return s.drainSessionTreeBriefs(ctx, machine, sessions)
}

func (s *Service) drainSessionTreeBriefs(ctx context.Context, machine string, sessions []proto.Session) int {
	st := s.sessionTreeStore()
	briefs, err := st.SessionTreeBriefs(ctx, machine)
	if err != nil {
		return 0
	}
	byID := make(map[string]proto.Session, len(sessions))
	for _, sess := range sessions {
		byID[sess.SessionID] = sess
	}
	delivered := 0
	idleDelivery := len(briefs) > 0 && s.sessionTreeLifecycleCapable(ctx, machine)
	for _, brief := range briefs {
		sess, ok := byID[brief.Target.String()]
		if !ok || !sessionReadyForBrief(sess) {
			continue
		}
		n, err := st.SessionTreeGet(ctx, brief.Machine.String(), brief.Node.String())
		if err == nil && n == nil {
			n, err = s.projectSessionNode(ctx, brief.Machine.String(), brief.Target.String())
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
		err = s.call(sctx, machine, method, map[string]any{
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
			if s.moveSessionTreeHandle(ctx, *n, handle) {
				s.broadcastSessionTreeChanged(ctx)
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

func (s *Service) recordSessionTreeEvent(ctx context.Context, ev proto.SessionTreeEvent) proto.SessionTreeEvent {
	ev = makeSessionTreeEvent(ev)
	if err := s.sessionTreeStore().SessionTreeAddEvent(ctx, ev); err != nil {
		s.logf("session_tree record event: %v", err)
	}
	return ev
}

// SessionTreeEvents returns the stored events for a parent or child.
func (s *Service) SessionTreeEvents(parentRef, nodeRef proto.EntityRef) []proto.SessionTreeEvent {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	events, _, _, _ := s.sessionTreeStore().SessionTreeReadEvents(ctx, parentRef, nodeRef)
	return events
}

// syncSessionTreeFoldLink bridges a SessionTreeNode's parent-child edge into s.fleet.subagents
// so upstream fleet_fold folds child nodes under their parent (and unfolds detached roots)
// without custom snapshot.md sections.
func (s *Service) syncSessionTreeFoldLink(node proto.SessionTreeNode) {
	if node.Observed || node.MachineID == "" || node.SessionID == "" {
		return
	}
	s.fleet.subagentsMu.Lock()
	defer s.fleet.subagentsMu.Unlock()
	if node.ParentSessionID == "" {
		if s.fleet.subagents != nil {
			delete(s.fleet.subagents, [2]string{node.MachineID, node.SessionID})
			if node.ResumeHandle != "" && node.ResumeHandle != node.SessionID {
				delete(s.fleet.subagents, [2]string{node.MachineID, node.ResumeHandle})
			}
		}
		return
	}
	link := subagentLink{
		ParentMachine: node.ParentMachineID,
		ParentSession: node.ParentSessionID,
		Origin:        proto.SubagentOriginSpawned,
	}
	s.putSubagentLinkLocked(node.MachineID, node.SessionID, link)
	if node.ResumeHandle != "" && node.ResumeHandle != node.SessionID {
		s.putSubagentLinkLocked(node.MachineID, node.ResumeHandle, link)
	}
}

// sessionTreeContextExcluded checks the path-level Assistant context filter for a non-Todo tree
// node before escalating or waking the main conversation.
func (s *Service) sessionTreeContextExcluded(ctx context.Context, child proto.SessionTreeNode) bool {
	handle := cmp.Or(child.ResumeHandle, child.SessionID)
	sess, ok := s.sessionTreeLiveSession(ctx, child.MachineID, handle)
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
		if root, err := s.sessionTreeStore().SessionTreeGet(ctx, child.RootMachineID, child.RootSessionID); err == nil && root != nil {
			sess.Cwd = cmp.Or(strings.TrimSpace(root.Workspace.BaseCWD), strings.TrimSpace(root.Workspace.Path))
		}
	}
	return s.excludedByContextDirFilter(ctx, child.MachineID, sess)
}

// deliverSessionTreeEvent records a structured SessionTreeEvent for the parent node, bridges
// Todo-bound escalations into upstream supervise_signals, and applies the context dir filter
// before escalating or waking the main conversation for non-Todo trees — never injecting a fake
// user message.
func (s *Service) deliverSessionTreeEvent(ctx context.Context, child proto.SessionTreeNode, ev proto.SessionTreeEvent) {
	s.publishSessionTreeReport(ctx, child, s.recordSessionTreeEvent(ctx, ev))
}

func (s *Service) publishSessionTreeReport(ctx context.Context, child proto.SessionTreeNode, ev proto.SessionTreeEvent) {
	if child.ParentSessionID == "" {
		return
	}
	parent := s.referenceKey(child.ParentMachineID, child.ParentSessionID)
	if ev.Kind == proto.SessionTreeEventReport &&
		s.checkTreeReportParent(ctx, s.referenceKey(child.MachineID, child.SessionID), parent) != nil {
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
	activelySupervised := false
	if child.TodoID != "" {
		if t, ok := s.todoNow(child.TodoID); ok && t.DoneAt == nil && t.Supervision != nil && t.Supervision.Supervisor != "" {
			activelySupervised = true
		}
	}
	if !activelySupervised && s.sessionTreeContextExcluded(ctx, child) {
		// Excluded trees remain observable in SessionTreeEvents and Sidebar/Sessions,
		// but do not emit supervision escalations or wake the main Assistant conversation.
		return
	}
	if s.deliverProjectReport(ctx, child, ev, detail) {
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
			g := superviseSignal{
				Todo:     child.TodoID,
				Kind:     sigReport,
				Key:      "session_tree_failure:" + ev.EventKey,
				Machine:  child.MachineID,
				Session:  cmp.Or(child.ResumeHandle, child.SessionID),
				Report:   reportKind,
				Detail:   clip(oneLine(detail), 300),
				Evidence: ev.Evidence,
			}
			if ev.Kind == proto.SessionTreeEventReport {
				g.Key = "session_tree_report:" + ev.EventKey
				g.Session = child.SessionID
				g.ReferenceRecipient = sessiontree.NodeKey{MachineID: child.ParentMachineID, SessionID: child.ParentSessionID}
				g.To = parent.SessionID
				// Route the wake to the direct parent. A coding Agent already supervising
				// the task can receive it through the task leader's normal delivery path.
				if p, ok := s.decoratedSession(parent.MachineID, parent.SessionID); ok && p.Assistant {
					s.signal(g)
				} else if t, ok := s.todoNow(child.TodoID); ok {
					lead, _, reachable := s.leaderSupervisor(t)
					if reachable && s.referenceKey(lead.MachineID, lead.SessionID) == parent {
						g.To = leaderRef(parent.MachineID, parent.SessionID)
						s.signal(g)
					}
				}
			} else {
				s.signal(g)
			}
		}
	}
	if parentSess, ok := s.decoratedSession(child.ParentMachineID, child.ParentSessionID); ok && parentSess.Assistant {
		body := reportBody{
			Kind:     cmp.Or(ev.ReportKind, string(ev.Kind)),
			Text:     detail,
			Evidence: ev.Evidence,
		}
		if _, err := s.appendFeed(ctx, child.ParentSessionID, feedReport, cmp.Or(child.TodoID, string(child.EntityRef())), body); err != nil {
			s.logf("session_tree event feed %s -> %s: %v", child.EntityRef(), child.ParentEntityRef(), err)
		}
	}
	// For non-Todo trees that pass the context filter, queue an active relay wakeup for the parent
	// Assistant conversation, owning Project Master (+ any extra report_to assistants), or main conversation
	// so final failures are never silently dropped.
	if child.TodoID == "" && ev.Kind == proto.SessionTreeEventErrorFinal {
		var targets []string
		addTarget := func(id string) {
			id = strings.TrimSpace(id)
			if id != "" && !slices.Contains(targets, id) {
				targets = append(targets, id)
			}
		}
		target, err := s.resolveTargetSession(ctx, deliverySubject{Kind: deliveryReport,
			Source: SessionRef{MachineID: child.MachineID, SessionID: cmp.Or(child.ResumeHandle, child.SessionID)}, Tree: &child}, true)
		if err != nil {
			s.logf("session tree failure route %s: %v", child.EntityRef(), err)
		} else {
			addTarget(target.SessionID)
			for _, extra := range target.ReportTo {
				addTarget(extra)
			}
		}
		if len(targets) > 0 {
			title := cmp.Or(strings.TrimSpace(child.Title), child.SessionID)
			text := fmt.Sprintf("Session tree worker failed (%s, machine=%s session_id=%s): %s",
				title, child.MachineID, cmp.Or(child.ResumeHandle, child.SessionID), detail)
			queuedAny := false
			for _, to := range targets {
				if n, qerr := s.queueRelayDurable(to, relayMsg{
					From:      superviseTool,
					FromTitle: title,
					Tool:      superviseTool,
					Text:      text,
					At:        time.Now().UTC(),
					Urgent:    true,
				}); qerr == nil && n > 0 {
					queuedAny = true
					if home := s.conversationMachine(ctx, to, ""); home != "" {
						s.drainAfter(home, to, 0)
					}
				}
			}
			if queuedAny {
				s.publish(ctx)
			}
		}
	}
}

// ---- Capability 2: Diff Summary on Completion ----

// computeSessionTreeDiff queries the node's read-only git.status helper for an isolated worktree
// and summarizes changed files and +N/-M line stats without ever auto-committing.
func (s *Service) computeSessionTreeDiff(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeDiffSummary, error) {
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
	if err := s.call(gctx, node.MachineID, "git.status", map[string]any{"cwd": cwd}, &status); err != nil {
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
			if err := s.call(gctx, node.MachineID, "git.diff", map[string]any{"cwd": cwd, "path": f.Path}, &diff); err == nil && !diff.Truncated {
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
func (s *Service) resampleSessionTreeActive(ctx context.Context, machine, handle string, allowStarting bool) bool {
	if sess, ok := s.decoratedSession(machine, handle); ok {
		if sessionTreeBusy(sess, allowStarting) {
			return true
		}
	} else if sess, ok := s.session(ctx, machine, handle); ok {
		if sessionTreeBusy(sess, allowStarting) {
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
	if err := s.call(rctx, machine, "session.screen", map[string]any{"session_id": handle, "lines": 20}, &screenRes); err == nil {
		if screenRes.Status == proto.StatusWorking || screenRes.Status == proto.StatusBlocked {
			return true
		}
		trimmed := strings.TrimSpace(screenRes.Text)
		s.sessionTreeRT.mu.Lock()
		s.sessionTreeRT.ensureLocked()
		prev, hadPrev := s.sessionTreeRT.screenBaseline[key]
		s.sessionTreeRT.screenBaseline[key] = trimmed
		s.sessionTreeRT.mu.Unlock()
		if hadPrev && trimmed != prev {
			return true
		}
	}

	// Re-sample transcript items.
	var itemsRes struct {
		ToSeq int64 `json:"to_seq"`
	}
	if err := s.call(rctx, machine, DeviceSessionItems, map[string]any{"session_id": handle, "limit": 5}, &itemsRes); err == nil {
		count := itemsRes.ToSeq
		s.sessionTreeRT.mu.Lock()
		s.sessionTreeRT.ensureLocked()
		prev, hadPrev := s.sessionTreeRT.itemsBaseline[key]
		s.sessionTreeRT.itemsBaseline[key] = count
		s.sessionTreeRT.mu.Unlock()
		if hadPrev && count > prev {
			return true
		}
	}
	return false
}

func sessionTreeBusy(sess proto.Session, allowStarting bool) bool {
	if allowStarting {
		sess.Starting = false
	}
	return runtimeSessionBusy(sess) || sess.PendingInteractions != 0
}

func (s *Service) closeSessionTreeProcess(ctx context.Context, machine, handle, fence string) error {
	return s.closeSessionTreeProcessKind(ctx, machine, handle, fence, false)
}

// closeSessionTreeProcessKind stops a tree node's process. A project manager is
// an Assistant leader: the node hibernates it through the idle-stop path.
// Ordinary tree sessions use the fenced tree stop with activity guards.
func (s *Service) closeSessionTreeProcessKind(ctx context.Context, machine, handle, fence string, assistant bool) error {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var result struct {
		Stopped *bool `json:"stopped"`
	}
	var err error
	if assistant {
		err = s.call(cctx, machine, nodeproto.StopIfIdle, map[string]any{
			"session_id": handle, "retire": true, "stop_cause": proto.StopIdle, "assistant": true,
		}, &result)
	} else {
		params := map[string]any{"session_id": handle, "tree_handover_fence": fence}
		if live, ok := s.sessionTreeLiveSession(ctx, machine, handle); ok && !stoppedAgent(live) && live.Status != proto.StatusOffline {
			params["expected_pane_id"] = live.PaneID
			params["expected_rev"] = live.Rev
			params["expected_updated_at"] = live.UpdatedAt
		}
		err = s.call(cctx, machine, assistantwire.DeviceSessionTreeStop, params, &result)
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

// RunSessionTreeHibernatePass runs one per-machine hibernation pass in strict priority order:
// (a) startup no-output >= 30m, (b) idle > 120m, (c) >6 live children on machine & LRU idle > 15m,
// capped at 2 reclaimed per machine per pass, with activity re-sampling and two-phase persistence.
func (s *Service) RunSessionTreeHibernatePass(ctx context.Context, now time.Time) []proto.SessionTreeHibernateDecision {
	if s.hub == nil && s.devs == nil {
		return nil
	}
	s.sessionTreeRT.lifecycle.Lock()
	defer s.sessionTreeRT.lifecycle.Unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	st := s.sessionTreeStore()
	all, err := st.SessionTreeListAll(ctx, 2000)
	if err != nil || len(all) == 0 {
		return nil
	}
	cfg := s.sessionTreeRuntimeConfig(ctx)
	liveByKey := make(map[sessiontree.NodeKey]proto.Session)
	for _, ls := range s.treeFleetSessions(true) {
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
	for _, m := range s.devices(ctx) {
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
				if m, reachable := s.sessionTreeDevice(ctx, sessiontree.RuntimeMachine(n)); reachable && m.Reachable {
					yes := true
					if claimed, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
						Machine: n.MachineID, Session: n.SessionID, Hibernated: &yes, Hibernating: &yes, HibernatedAt: &now,
					}, n.UpdatedAt); err == nil {
						_, _ = s.finishSessionTreeHibernate(ctx, claimed)
					}
				}
			}
			continue
		}
		s.sessionTreeRT.mu.Lock()
		started := s.sessionTreeRT.sessionStarted[sessiontree.NodeKey{MachineID: machine, SessionID: handle}]
		s.sessionTreeRT.mu.Unlock()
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
			Busy:           sessionTreeBusy(ls, !hasOutput) || ls.SourceKind == proto.SourceRuntime && ls.PaneID == "" && !ls.Assistant,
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
			if s.resampleSessionTreeActive(ctx, sessiontree.RuntimeMachine(node), handle, dec.Reason == proto.HibernateReasonStartupNoOutput) {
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
			updated, err := s.finishSessionTreeHibernate(ctx, claim)
			if err != nil {
				continue
			}
			s.deliverSessionTreeEvent(ctx, updated, proto.SessionTreeEvent{
				Kind: proto.SessionTreeEventHibernated, RootRef: updated.RootEntityRef(), ParentRef: updated.ParentEntityRef(), NodeRef: updated.EntityRef(),
				Text: fmt.Sprintf("Hibernated (%s) after %s; worktree and transcript preserved.", dec.Reason, dec.IdleFor.Round(time.Minute)), CreatedAt: now.UTC(),
			})
			reclaimed = append(reclaimed, dec)
			s.broadcastSessionTreeChanged(ctx)
		}
	}
	return reclaimed
}

func (s *Service) finishSessionTreeHibernate(ctx context.Context, n proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	st := s.sessionTreeStore()
	handle := cmp.Or(n.ResumeHandle, n.SessionID)
	if err := s.closeSessionTreeProcessKind(ctx, sessiontree.RuntimeMachine(n), handle, "", n.Kind == proto.SessionTreeKindProject); err != nil {
		// A busy/unsupported node refused before closing. Keep unknown outcomes fenced until a receipt arrives.
		if refusedWith(err, "not_retirable") || isNoTerminalStopError(err) {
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

func (s *Service) reconcileSessionTreeHibernations(ctx context.Context) int {
	s.sessionTreeRT.lifecycle.Lock()
	defer s.sessionTreeRT.lifecycle.Unlock()
	return s.reconcileSessionTreeHibernationsOnMachine(ctx, "")
}

func (s *Service) reconcileSessionTreeHibernationsOnMachine(ctx context.Context, machine string) int {
	st := s.sessionTreeStore()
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
			device, ok := s.sessionTreeDevice(ctx, n.MachineID)
			if !ok || !device.Reachable {
				continue
			}
			if device.SessionTreeLifecycle {
				if _, err := s.finishSessionTreeHandover(ctx, n); err == nil {
					reconciled++
				}
			} else if s.reconcileSessionTreeProcess(ctx, n) {
				reconciled++
			}
			continue
		}
		if !n.Hibernating || resumes[sessiontree.KeyOf(n)] {
			continue
		}
		if s.reconcileSessionTreeProcess(ctx, n) {
			reconciled++
		}
	}
	if reconciled > 0 {
		s.broadcastSessionTreeChanged(ctx)
	}
	return reconciled
}

// A regular Resume can happen outside the tree UI. Reconcile it when the
// node publishes the resumed session, including rows already marked asleep.
func (s *Service) reconcileSessionTreePublications(ctx context.Context, d DeviceSessions) {
	changed := false
	for _, live := range d.Sessions {
		if live.Status == proto.StatusOffline || stoppedAgent(live) {
			continue
		}
		n, err := s.findSessionTreeNode(ctx, d.MachineID, live.SessionID)
		for _, alias := range live.Aliases() {
			if n != nil || err != nil {
				break
			}
			n, err = s.sessionTreeStore().SessionTreeGetByHandle(ctx, d.MachineID, alias)
		}
		if err != nil || n == nil {
			continue
		}
		if n.ResumeHandle != live.SessionID && slices.Contains(live.Aliases(), n.ResumeHandle) {
			changed = s.moveSessionTreeHandle(ctx, *n, live.SessionID) || changed
			n, err = s.sessionTreeStore().SessionTreeGet(ctx, n.MachineID, n.SessionID)
		}
		if err == nil && n != nil && n.Hibernated && !n.Hibernating && !n.HandoverPending {
			changed = s.reconcileSessionTreeProcess(ctx, *n) || changed
		}
	}
	if changed {
		s.broadcastSessionTreeChanged(ctx)
	}
}

func (s *Service) moveSessionTreeHandle(ctx context.Context, n proto.SessionTreeNode, handle string) bool {
	updated, err := s.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: n.MachineID, Session: n.SessionID, ResumeHandle: &handle,
	}, n.UpdatedAt)
	if err != nil {
		return false
	}
	s.syncSessionTreeFoldLink(updated)
	return true
}

func (s *Service) reconcileSessionTreeProcess(ctx context.Context, n proto.SessionTreeNode) bool {
	runtimeMachine := sessiontree.RuntimeMachine(n)
	device, ok := s.sessionTreeDevice(ctx, runtimeMachine)
	if !ok || !device.Reachable {
		return false
	}
	handle := cmp.Or(n.ResumeHandle, n.SessionID)
	if !device.SessionTreeLifecycle {
		live, found := s.sessionTreeLiveSession(ctx, runtimeMachine, handle)
		if !found || live.Status == proto.StatusUnknown || live.Status == "" {
			return false
		}
		return s.settleSessionTreeProcess(ctx, n, live.Status != proto.StatusOffline && !stoppedAgent(live), n.HandoverPending && n.SuccessorRef == "")
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var result struct {
		Live *bool `json:"live"`
	}
	if err := s.call(probe, runtimeMachine, assistantwire.DeviceSessionTreeProcess, map[string]string{"session_id": handle}, &result); err != nil || result.Live == nil {
		return false
	}
	return s.settleSessionTreeProcess(ctx, n, *result.Live, false)
}

func (s *Service) settleSessionTreeProcess(ctx context.Context, n proto.SessionTreeNode, live, abandonHandover bool) bool {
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
	_, err := s.sessionTreeStore().SessionTreePatchRuntime(ctx, patch, n.UpdatedAt)
	return err == nil
}

// SessionTreeResume relaunches a hibernated session tree node with its runtime resume handle,
// preserving its isolated worktree and transcript.
func (s *Service) SessionTreeResume(ctx context.Context, req proto.SessionTreeResumeRequest) (proto.SessionTreeNode, error) {
	node, err := s.sessionTreeRequestNode(ctx, req.Machine, req.Session)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	return s.resumeSessionTreeNode(ctx, sessiontree.KeyOf(*node))
}

func (s *Service) resumeSessionTreeNode(ctx context.Context, key sessiontree.NodeKey) (proto.SessionTreeNode, error) {
	s.sessionTreeRT.lifecycle.Lock()
	defer s.sessionTreeRT.lifecycle.Unlock()
	mid, sid := key.MachineID, key.SessionID
	st := s.sessionTreeStore()
	node, err := st.SessionTreeGet(ctx, mid, sid)
	if err != nil || node == nil {
		return proto.SessionTreeNode{}, cmp.Or(err, sessiontree.ErrNodeNotFound)
	}
	if node.Observed {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	if node.Kind == proto.SessionTreeKindProject {
		return s.resumeProjectManager(ctx, *node)
	}
	runtimeMachine := sessiontree.RuntimeMachine(*node)
	if node.Hibernating && !node.HandoverPending && !s.sessionTreeLifecycleCapable(ctx, runtimeMachine) &&
		s.reconcileSessionTreeHibernationsOnMachine(ctx, runtimeMachine) > 0 {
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
	m, reachable := s.sessionTreeDevice(ctx, sessiontree.RuntimeMachine(*node))
	if !reachable || !m.Reachable {
		return proto.SessionTreeNode{}, fmt.Errorf("machine %s is offline; cannot resume %s", node.MachineID, node.EntityRef())
	}

	resumeHandle := cmp.Or(strings.TrimSpace(node.ResumeHandle), node.SessionID)
	cwd := cmp.Or(strings.TrimSpace(node.Workspace.Path), strings.TrimSpace(node.Workspace.BaseCWD))
	if node.Depth > 0 && node.Policy.AllowWrite {
		cwd, err = s.verifiedSessionTreeWorktree(ctx, *node)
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
	if err := s.applyModel(ctx, "agent.new", params); err != nil {
		s.logf("session_tree resume %s: applyModel fallback: %v", node.EntityRef(), err)
	}
	applySessionTreePermission(params, node.Policy.AllowWrite || node.Depth == 0)
	if node.Depth > 0 && node.Policy.AllowWrite {
		params["tree_writer"] = true
		params["prompt_language"] = s.lang(ctx)
		params["worktree_engine"] = node.Workspace.EngineKind
		// The node retains the writer's original launcher on resume.
		delete(params, "launcher")
		launcher, err := s.sessionTreeResumeLauncher(ctx, runtimeMachine, resumeHandle)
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
		return s.resumeSessionTreeOnOlderNode(ctx, *node, params)
	}
	res := assistantwire.SessionTreeLaunchReservation{
		OperationID: op.OperationID, Target: op.Target, StartParams: op.StartParams, Resume: true,
	}
	if _, err := st.SessionTreeClaimResume(ctx, *node, s.sessionTreeRuntimeConfig(ctx).MaxLiveChildrenPerMachine, res); err != nil {
		return proto.SessionTreeNode{}, err
	}
	updated, err := s.sendSessionTreeStart(ctx, m.ID, op)
	if err == nil {
		s.broadcastSessionTreeChanged(ctx)
	}
	return updated, err
}

func (s *Service) resumeSessionTreeOnOlderNode(ctx context.Context, n proto.SessionTreeNode, params map[string]any) (proto.SessionTreeNode, error) {
	st := s.sessionTreeStore()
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
	if err := sessiontree.CheckMachineLiveCap(runtimeMachine, count, s.sessionTreeRuntimeConfig(ctx)); err != nil {
		return proto.SessionTreeNode{}, err
	}
	method := DeviceSessionStart
	if n.Depth > 0 && n.Policy.AllowWrite {
		method = assistantwire.DeviceSessionTreeWriterStart
	}
	var receipt struct {
		Session proto.Session `json:"session"`
	}
	if err := s.call(ctx, runtimeMachine, method, params, &receipt); err != nil {
		return proto.SessionTreeNode{}, err
	}
	handle := receipt.Session.SessionID
	if handle == "" {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	no, zero := false, time.Time{}
	state, err := sessiontree.ResumeState(n, false)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	updated, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: n.MachineID, Session: n.SessionID, Hibernated: &no, Hibernating: &no, HibernatedAt: &zero,
		ResumeHandle: &handle, State: &state, StateEvent: string(proto.EventResume),
	}, n.UpdatedAt)
	if err == nil {
		s.syncSessionTreeFoldLink(updated)
		s.broadcastSessionTreeChanged(ctx)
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

// sessionTreeTurnSettled observes a settled turn on any session tree node.
// Structured turn errors are checked FIRST so an errored turn never flashes 'done'.
// On error-free completion, isolated_worktree children compute uncommitted git diff summaries.
func (s *Service) sessionTreeLiveSession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	if sess, ok := s.decoratedSession(machine, sid); ok {
		return sess, true
	}
	if s.hub != nil || s.devs != nil {
		if sess, ok := s.session(ctx, machine, sid); ok {
			return sess, true
		}
	}
	s.fleet.shownMu.Lock()
	defer s.fleet.shownMu.Unlock()
	for _, item := range s.fleet.shown[machine] {
		if item.SessionID == sid {
			return item, true
		}
	}
	return proto.Session{}, false
}

func (s *Service) sessionTreeTurnSettled(ctx context.Context, machine, sid string) {
	node, err := s.findSessionTreeNode(ctx, machine, sid)
	if err != nil || node == nil || node.Observed || node.State.Terminal() || node.Hibernated || node.Hibernating {
		return
	}
	if node.Depth == 0 {
		cfg, _ := s.settingsLastGood(ctx)
		if node.SessionID == cfg.Main && s.physicalSameMachine(node.MachineID, cfg.mainRouteMachine()) {
			return
		}
	}
	sess, ok := s.sessionTreeLiveSession(ctx, machine, sid)
	if !ok || sess.Status == proto.StatusWorking || sess.Starting {
		return
	}
	now := time.Now().UTC()

	// 1. Check structured turn errors BEFORE marking a turn done so an errored turn never flashes 'done'.
	turnErr, turnKind := latestTurnError(sess)
	turnCode := cmp.Or(strings.TrimSpace(sess.TurnErrorCode), turnErrorCode(turnErr))
	if strings.TrimSpace(turnErr) != "" || strings.TrimSpace(turnKind) != "" || strings.TrimSpace(turnCode) != "" {
		anchor := sessionTreeRetryAnchor(sess, turnErr, turnKind, turnCode)
		cfg := s.sessionTreeRuntimeConfig(ctx)
		dec := sessiontree.NextErrorTransition(*node, anchor, turnErr, turnKind, turnCode, cfg, now)
		if dec.NoOp {
			return
		}
		st := dec.NextState
		rc := dec.RetryCount
		ra := dec.RetryAfter
		anc := dec.RetryAnchor
		lastErr := clip(oneLine(turnErr), 300)
		lastKind := cmp.Or(turnKind, string(dec.Class))
		var notifiedPtr *bool
		var events []proto.SessionTreeEvent
		if sessiontree.IsProjectSessionID(node.SessionID) && st.Terminal() {
			st = proto.SessionTreeStateNeedsYou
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
		s.sessionTreeRT.lifecycle.Lock()
		updated, perr := s.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
			Machine: node.MachineID, Session: node.SessionID, State: &st, StateEvent: string(proto.EventTurnErrored),
			RetryCount: &rc, RetryAfter: &ra, RetryAnchor: &anc, LastError: &lastErr, LastErrorKind: &lastKind, FinalFailureNotified: notifiedPtr,
		}, node.UpdatedAt, events...)
		s.sessionTreeRT.lifecycle.Unlock()
		if perr != nil {
			s.logf("session_tree error transition %s: %v", node.EntityRef(), perr)
			return
		}
		for _, ev := range events {
			s.publishSessionTreeReport(ctx, updated, ev)
		}
		s.broadcastSessionTreeChanged(ctx)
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
		if diff, derr := s.computeSessionTreeDiff(ctx, *node); derr == nil {
			d := diff.Dirty
			summary := sessiontree.FormatArtifactSummaryWithDiff(node.ArtifactSummary, diff)
			patch.Dirty = &d
			patch.ArtifactSummary = &summary
			if diff.Dirty {
				inRev := proto.SessionTreeStateInReview
				patch.State = &inRev
				patch.StateEvent = string(proto.EventTurnSettled)
			} else if node.State == proto.SessionTreeStateRetrying {
				active := proto.SessionTreeStateActive
				patch.State = &active
				patch.StateEvent = string(proto.EventTurnSettled)
			}
			changed = true
		}
	} else if node.State == proto.SessionTreeStateRetrying {
		active := proto.SessionTreeStateActive
		patch.State = &active
		patch.StateEvent = string(proto.EventTurnSettled)
		changed = true
	}

	if changed {
		s.sessionTreeRT.lifecycle.Lock()
		_, err := s.sessionTreeStore().SessionTreePatchRuntime(ctx, patch, node.UpdatedAt)
		s.sessionTreeRT.lifecycle.Unlock()
		if err == nil {
			s.broadcastSessionTreeChanged(ctx)
		}
	}

}

func sessionTreeRetryAnchor(sess proto.Session, turnErr, turnKind, turnCode string) string {
	return fmt.Sprintf("rev:%d|up:%d|k:%s|c:%s|e:%s",
		sess.Rev, sess.UpdatedAt.UTC().UnixNano(), turnKind, turnCode, clip(oneLine(turnErr), 80))
}

// RunSessionTreeRetryPass dispatches due bounded retries for nodes in state='retrying'.
func (s *Service) RunSessionTreeRetryPass(ctx context.Context, now time.Time) int {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	st := s.sessionTreeStore()
	all, err := st.SessionTreeListAll(ctx, 2000)
	if err != nil {
		return 0
	}
	cfg := s.sessionTreeRuntimeConfig(ctx)
	retried := 0
	for _, n := range all {
		if n.State != proto.SessionTreeStateRetrying || n.Hibernated || n.Hibernating || now.Before(n.RetryAfter) {
			continue
		}
		if n.RetryAfter.IsZero() && now.Sub(n.UpdatedAt) <= 30*time.Second {
			continue // a retry was claimed; give its bounded RPC time to finish
		}
		if s.dispatchSessionTreeRetry(ctx, n, cfg.MaxRetries) {
			retried++
		}
	}
	return retried
}

func (s *Service) dispatchSessionTreeRetry(ctx context.Context, n proto.SessionTreeNode, limit int) bool {
	s.sessionTreeRT.lifecycle.Lock()
	var publish func()
	defer func() {
		s.sessionTreeRT.lifecycle.Unlock()
		if publish != nil {
			publish()
		}
	}()
	st := s.sessionTreeStore()
	runtimeMachine := sessiontree.RuntimeMachine(n)
	terminal := n.RetryAfter.IsZero() || n.RetryCount < 1 || n.RetryCount > limit
	if !terminal {
		if !s.sessionTreeLifecycleCapable(ctx, runtimeMachine) {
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
		err := s.call(sctx, runtimeMachine, assistantwire.DeviceSessionTreeIdleSend, map[string]any{
			"session_id":    cmp.Or(n.ResumeHandle, n.SessionID),
			"text":          "Previous turn hit a transient error. Please retry and continue from where you left off.",
			"client_msg_id": string(sessionTreeOperationID("retry", n.MachineID, n.SessionID, n.RetryAnchor, strconv.Itoa(n.RetryCount))),
		}, nil)
		cancel()
		if err != nil {
			if refusedWith(err, "agent_busy") {
				delay := 15 * time.Second
				if cfg := s.sessionTreeRuntimeConfig(ctx); len(cfg.RetryBackoffSeconds) > 0 && cfg.RetryBackoffSeconds[0] > 0 {
					delay = time.Duration(cfg.RetryBackoffSeconds[0]) * time.Second
				}
				retryAt := time.Now().UTC().Add(delay)
				next = proto.SessionTreeStateRetrying
				deferUntil = &retryAt
			} else {
				failure = clip(oneLine(err.Error()), 300)
			}
		}
	}
	patch := proto.SessionTreeRuntimePatch{
		Machine: n.MachineID, Session: n.SessionID, State: &next,
		StateEvent: string(proto.EventTurnStarted), RetryAfter: deferUntil,
	}
	var events []proto.SessionTreeEvent
	if failure != "" {
		next = proto.SessionTreeStateError
		if sessiontree.IsProjectSessionID(n.SessionID) {
			next = proto.SessionTreeStateNeedsYou
		}
		patch.StateEvent = string(proto.EventTurnErrored)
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
			s.publishSessionTreeReport(context.WithoutCancel(ctx), updated, ev)
		}
		s.broadcastSessionTreeChanged(context.WithoutCancel(ctx))
	}
	return failure == "" && deferUntil == nil
}

// ---- Capability 5: Handover for Long-Lived Parents ----

// RunSessionTreeHandoverPass checks long-lived parent nodes whose context usage has passed
// HandoverContextPct (default 60%) while idle with nothing queued, and asks them to write a
// handover snapshot (state, decisions, open children, next steps).
func (s *Service) RunSessionTreeHandoverPass(ctx context.Context) int {
	st := s.sessionTreeStore()
	all, err := st.SessionTreeListAll(ctx, 2000)
	if err != nil || len(all) == 0 {
		return 0
	}
	cfg := s.sessionTreeRuntimeConfig(ctx)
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
	for _, ls := range s.liveFleetSessions() {
		liveByKey[sessiontree.NodeKey{MachineID: ls.MachineID, SessionID: ls.SessionID}] = ls
	}
	requested := 0
	for _, n := range all {
		kids := openChildrenByParent[sessiontree.KeyOf(n)]
		if len(kids) == 0 || n.Observed || sessiontree.IsProjectSessionID(n.SessionID) {
			continue
		}
		if !s.sessionTreeLifecycleCapable(ctx, n.MachineID) {
			continue
		}
		handle := cmp.Or(n.ResumeHandle, n.SessionID)
		ls, ok := liveByKey[sessiontree.NodeKey{MachineID: n.MachineID, SessionID: handle}]
		if !ok {
			continue
		}
		if snapshot, ready := sessionTreeHandoverReply(n, ls.LastText); ready && !sessionTreeBusy(ls, false) {
			_, _ = s.completeSessionTreeHandover(ctx, proto.SessionTreeHandoverRequest{
				Machine: n.MachineID, Session: n.SessionID,
				Snapshot: proto.SessionTreeHandoverSnapshot{NodeRef: n.EntityRef(), State: snapshot},
			}, n.UpdatedAt)
			continue
		}
		idle := !runtimeSessionBusy(ls) && ls.Status != proto.StatusOffline && !stoppedAgent(ls)
		queued := len(ls.Queued)
		if _, hasBrief := s.SessionTreePendingBrief(n.MachineID, handle); hasBrief {
			queued++
		}
		if !sessiontree.ShouldHandover(n, int(ls.ContextTokens), int(ls.ContextWindow), idle, queued, true, cfg) {
			continue
		}
		if s.dispatchSessionTreeHandoverPrompt(ctx, n, handle, kids) {
			requested++
		}
	}
	return requested
}

func (s *Service) dispatchSessionTreeHandoverPrompt(ctx context.Context, n proto.SessionTreeNode, handle string, kids []string) bool {
	s.sessionTreeRT.lifecycle.Lock()
	defer s.sessionTreeRT.lifecycle.Unlock()
	st := s.sessionTreeStore()
	current, err := st.SessionTreeGet(ctx, n.MachineID, n.SessionID)
	if err != nil || current == nil || !s.sessionTreeLifecycleCapable(ctx, n.MachineID) ||
		sessiontree.CheckRuntimeVersion(*current, n.UpdatedAt) != nil ||
		current.State.Terminal() || current.State == proto.SessionTreeStateInReview || !s.sessionTreeLaunchSettled(ctx, *current) {
		return false
	}
	marker := sessionTreeHandoverMarker(n)
	prompt := sessiontree.HandoverPrompt(n, kids) + "\nBegin the snapshot with this line: " + marker
	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	err = s.call(sctx, n.MachineID, assistantwire.DeviceSessionTreeIdleSend, map[string]any{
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

// SessionTreeCompleteHandover stores the handover snapshot as a <=10 KB artifact on the parent node,
// launches a continuation session on the same tree node with that snapshot as its first context,
// and links old -> new (PredecessorRef / SuccessorRef) while keeping children attached.
func (s *Service) SessionTreeCompleteHandover(ctx context.Context, req proto.SessionTreeHandoverRequest) (proto.SessionTreeNode, error) {
	return s.completeSessionTreeHandover(ctx, req, time.Time{})
}

func (s *Service) completeSessionTreeHandover(ctx context.Context, req proto.SessionTreeHandoverRequest, expected time.Time) (proto.SessionTreeNode, error) {
	if sessiontree.IsProjectSessionID(req.Session) {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	s.sessionTreeRT.lifecycle.Lock()
	defer s.sessionTreeRT.lifecycle.Unlock()
	mid := strings.TrimSpace(req.Machine)
	sid := strings.TrimSpace(req.Session)
	if mid == "" || sid == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
	}
	st := s.sessionTreeStore()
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
		if next, found, err := s.sessionTreeLaunchResult(ctx, opID, true); found || err != nil {
			return next, err
		}
		// Continuations created before launch attempts had their own operation IDs.
		if next, found, err := s.sessionTreeLaunchResult(ctx, sessionTreeOperationID("handover", mid, sid), true); found || err != nil {
			return next, err
		}
	}
	if !s.sessionTreeLaunchSettled(ctx, *node) {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: predecessor start is awaiting confirmation", sessiontree.ErrInvalidState)
	}
	if node.HandoverPending && node.Hibernated && !node.State.Terminal() {
		return s.finishSessionTreeHandover(ctx, *node)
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

	cfg := s.sessionTreeRuntimeConfig(ctx)
	artifact := sessiontree.AssembleHandoverArtifact(snap, cfg.HandoverBudgetBytes)

	// Reuse compact_recovery.go to append any bound to-do decisions/pins within the remaining 10 KB budget.
	startupContext := artifact
	if remaining := cfg.HandoverBudgetBytes - len(artifact) - 2; remaining >= 512 {
		recoveryData := s.compactRecoverySource(ctx, ContextParams{MachineID: node.MachineID, SessionID: node.SessionID})
		if extra := strings.TrimSpace(assembleCompactRecovery(s.toolLanguage(ctx), "handover:"+node.SessionID, recoveryData, remaining)); extra != "" {
			if len(artifact)+2+len(extra) <= cfg.HandoverBudgetBytes {
				startupContext = artifact + "\n\n" + extra
			}
		}
	}

	if !s.sessionTreeLifecycleCapable(ctx, node.MachineID) {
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
	return s.finishSessionTreeHandover(ctx, claim)
}

func (s *Service) finishSessionTreeHandover(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	st := s.sessionTreeStore()
	m, ok := s.sessionTreeDevice(ctx, node.MachineID)
	if !ok || !m.Reachable || !m.SessionTreeLifecycle {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	if node.SuccessorRef != "" || !s.sessionTreeLaunchSettled(ctx, node) {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	if err := s.closeSessionTreeProcess(ctx, node.MachineID, cmp.Or(node.ResumeHandle, node.SessionID), sessionTreeHandoverFence(node)); err != nil {
		// A definite refusal leaves the predecessor where it was before the transition.
		if refusedWith(err, "not_retirable") || isNoTerminalStopError(err) {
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
		Brief: node.HandoverArtifact, MachineCap: s.sessionTreeRuntimeConfig(ctx).MaxLiveChildrenPerMachine,
	}
	aliases := slices.Concat(s.physicalAliases(node.MachineID), s.physicalAliases(sessiontree.RuntimeMachine(node)))
	continued, err := st.SessionTreeContinueNode(ctx, node.MachineID, node.SessionID, node.UpdatedAt, reservation, aliases...)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	op := assistantwire.SessionTreeLaunchOperation{
		OperationID: reservation.OperationID, MachineID: wireids.MachineID(continued.MachineID), SessionID: wireids.SessionID(continued.SessionID), Target: reservation.Target, Phase: assistantwire.SessionTreeLaunchReserved,
	}
	return s.dispatchSessionTreeContinuation(ctx, m, continued, op)
}

func (s *Service) isLegacyCommittedContinuation(ctx context.Context, next proto.SessionTreeNode) bool {
	if next.PredecessorRef == "" {
		return false
	}
	oldID, ok := strings.CutPrefix(string(next.PredecessorRef), string(proto.SessionEntityRef(next.MachineID, "")))
	if !ok || oldID == "" {
		return false
	}
	old, err := s.sessionTreeStore().SessionTreeGet(ctx, next.MachineID, oldID)
	return err == nil && old != nil && old.SuccessorRef == next.EntityRef() && !old.HandoverPending && old.State == proto.SessionTreeStateCompleted
}

func (s *Service) ensureSessionTreeContinuationFence(ctx context.Context, next proto.SessionTreeNode) error {
	oldID, _ := strings.CutPrefix(string(next.PredecessorRef), string(proto.SessionEntityRef(next.MachineID, "")))
	st := s.sessionTreeStore()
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
		return s.closeSessionTreeProcess(ctx, sessiontree.RuntimeMachine(*old), cmp.Or(old.ResumeHandle, old.SessionID), fence)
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
	return s.closeSessionTreeProcess(ctx, sessiontree.RuntimeMachine(*old), cmp.Or(old.ResumeHandle, old.SessionID), sessionTreeHandoverFence(*old))
}

func (s *Service) continuationPool(ctx context.Context, n proto.SessionTreeNode) (*proto.ExecutionPoolResolveResult, error) {
	if n.DefaultPool == "" {
		return nil, nil
	}
	if _, found := s.lookupEffectivePool(ctx, n.DefaultPool); !found {
		return nil, nil
	}
	res, err := s.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
		Pool: n.DefaultPool, StickyMachine: n.MachineID, AllowedMachines: []string{n.MachineID},
	}, s.lang(ctx))
	if err != nil {
		return nil, err
	}
	if res.Kind == proto.ExecutionPoolNode && res.Machine == n.MachineID && !res.Saturated {
		return &res, nil
	}
	return nil, nil
}

func (s *Service) continuationStartParams(ctx context.Context, m Device, n proto.SessionTreeNode, op assistantwire.SessionTreeLaunchOperation) (json.RawMessage, error) {
	pool, err := s.continuationPool(ctx, n)
	if err != nil {
		return nil, err
	}
	return s.sessionTreeStartParams(ctx, m, n, proto.SessionTreeSpawnRequest{}, pool, op)
}

func (s *Service) dispatchSessionTreeContinuation(ctx context.Context, m Device, n proto.SessionTreeNode, op assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error) {
	pool, err := s.continuationPool(ctx, n)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	return s.dispatchReservedSessionTreeLaunch(ctx, m, n, n, proto.SessionTreeSpawnRequest{}, pool, op)
}

// ---- Background Runtime Loop ----

func (s *Service) reconcileSessionTreeFleet(ctx context.Context) {
	byMachine := make(map[string][]proto.Session)
	for _, live := range s.liveFleetSessions() {
		byMachine[live.MachineID] = append(byMachine[live.MachineID], live)
	}
	s.sessionTreeRT.lifecycle.Lock()
	defer s.sessionTreeRT.lifecycle.Unlock()
	for machine, sessions := range byMachine {
		s.reconcileSessionTreePublications(ctx, DeviceSessions{MachineID: machine, Sessions: sessions})
		s.drainSessionTreeBriefs(ctx, machine, sessions)
	}
}

func (s *Service) sessionTreeRuntimeLoop(ctx context.Context) {
	interval := s.sessionTreeRT.runtimePassTick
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
			if s.hello(ctx).Assistant.Standby {
				continue
			}
			now := time.Now().UTC()
			s.reconcileSessionTreeLaunches(ctx)
			s.reconcileSessionTreeHibernations(ctx)
			s.reconcileSessionTreeFleet(ctx)
			s.RunSessionTreeRetryPass(ctx, now)
			s.RunSessionTreeHibernatePass(ctx, now)
			s.RunSessionTreeHandoverPass(ctx)
		}
	}
}
