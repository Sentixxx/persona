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

	"github.com/nwverse/persona/server/internal/apierr"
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
	return s.resolveSessionTreeNode(ctx, session, machine)
}

func (s *Service) resolveSessionTreeNode(ctx context.Context, session string, machines ...string) (*proto.SessionTreeNode, error) {
	st := s.sessionTreeStore()
	keys := make([]sessiontree.NodeKey, 0, len(machines))
	for _, machine := range machines {
		keys = append(keys, sessiontree.NodeKey{MachineID: strings.TrimSpace(machine), SessionID: strings.TrimSpace(session)})
	}
	return sessiontree.ResolveNode(keys, func(key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
		if byHandle {
			return st.SessionTreeGetByHandle(ctx, key.MachineID, key.SessionID)
		}
		return st.SessionTreeGet(ctx, key.MachineID, key.SessionID)
	})
}

func (s *Service) sessionTreeStartParams(ctx context.Context, m Device, planned proto.SessionTreeNode, req proto.SessionTreeSpawnRequest, poolRes *proto.ExecutionPoolResolveResult, op assistantwire.SessionTreeLaunchOperation) (json.RawMessage, error) {
	cwd := cmp.Or(strings.TrimSpace(planned.Workspace.Path), strings.TrimSpace(planned.Workspace.BaseCWD))
	params := map[string]any{
		"cwd":             cwd,
		"op_id":           string(op.OperationID),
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
	return json.Marshal(params)
}

func (s *Service) launchSessionTreeAgent(ctx context.Context, m Device, planned proto.SessionTreeNode, op assistantwire.SessionTreeLaunchOperation) (proto.Session, error) {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartTimeout)
	defer cancel()
	var res struct {
		Session proto.Session `json:"session"`
	}
	if err := s.call(sctx, m.ID, DeviceSessionStart, op.StartParams, &res); err != nil {
		return proto.Session{}, fmt.Errorf("launch child agent on %s: %w", m.ID, err)
	}
	launched := res.Session
	launched.MachineID = cmp.Or(strings.TrimSpace(launched.MachineID), m.ID)
	s.sessionTreeRT.mu.Lock()
	s.sessionTreeRT.ensureLocked()
	s.sessionTreeRT.sessionStarted[sessiontree.NodeKey{MachineID: launched.MachineID, SessionID: cmp.Or(launched.SessionID, planned.SessionID)}] = time.Now().UTC()
	s.sessionTreeRT.mu.Unlock()
	return launched, nil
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
	s.DrainSessionTreeBriefs(ctx, d.MachineID, d.Sessions)
	// A connected node has published again. Confirm any interrupted close against that node.
	if s.sessionTreeRT.lifecycle.TryLock() {
		s.reconcileSessionTreeHibernationsOnMachine(ctx, d.MachineID)
		s.sessionTreeRT.lifecycle.Unlock()
	}
}

func readyRegisteredSession(s proto.Session) bool {
	return s.SessionID != "" && !s.Assistant && !s.IsDeleted() && !s.Archived &&
		s.Status != proto.StatusOffline && !stoppedAgent(s) && !sessiontree.IsProjectSessionID(s.SessionID)
}

// DrainSessionTreeBriefs delivers the stored startup text using a stable node message ID.
func (s *Service) DrainSessionTreeBriefs(ctx context.Context, machine string, sessions []proto.Session) int {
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
	for _, brief := range briefs {
		sess, ok := byID[brief.Target.String()]
		if !ok || !sessionReadyForBrief(sess) {
			continue
		}
		n, err := st.SessionTreeGet(ctx, brief.Machine.String(), brief.Node.String())
		if err == nil && n == nil {
			n, err = s.projectSessionNode(ctx, brief.Machine.String(), brief.Target.String())
		}
		if err != nil || n == nil || n.SessionID != brief.Node.String() || n.Hibernated || n.Hibernating {
			continue
		}
		if n.State.Terminal() {
			_ = st.SessionTreeDeleteBrief(ctx, brief.Machine.String(), brief.Target.String())
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err = s.call(sctx, machine, DeviceSessionSend, map[string]any{
			"session_id": brief.Target, "text": brief.Text, "client_msg_id": "tree-brief:" + brief.Node.String(),
		}, nil)
		cancel()
		if err == nil && st.SessionTreeDeleteBrief(ctx, machine, brief.Target.String()) == nil {
			delivered++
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
	events, _ := s.sessionTreeStore().SessionTreeReadEvents(ctx, parentRef, nodeRef)
	return events
}

// syncSessionTreeFoldLink bridges a SessionTreeNode's parent-child edge into s.fleet.subagents
// so upstream fleet_fold folds child nodes under their parent (and unfolds detached roots)
// without custom snapshot.md sections.
func (s *Service) syncSessionTreeFoldLink(node proto.SessionTreeNode) {
	if node.MachineID == "" || node.SessionID == "" {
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
			s.signal(superviseSignal{
				Todo:     child.TodoID,
				Kind:     sigReport,
				Key:      "session_tree:" + ev.EventKey,
				Machine:  child.MachineID,
				Session:  cmp.Or(child.ResumeHandle, child.SessionID),
				Report:   reportKind,
				Detail:   clip(oneLine(detail), 300),
				Evidence: ev.Evidence,
			})
		}
	}
	parentIsAssistant := false
	if parentSess, ok := s.decoratedSession(child.ParentMachineID, child.ParentSessionID); ok && parentSess.Assistant {
		parentIsAssistant = true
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
		if parentIsAssistant {
			addTarget(child.ParentSessionID)
		} else {
			handle := cmp.Or(child.ResumeHandle, child.SessionID)
			routeSess, ok := s.sessionTreeLiveSession(ctx, child.MachineID, handle)
			if !ok {
				routeSess = proto.Session{
					MachineID: child.MachineID,
					SessionID: handle,
					Cwd:       cmp.Or(strings.TrimSpace(child.Workspace.BaseCWD), strings.TrimSpace(child.Workspace.Path)),
				}
			}
			if s.sessionRoutingConfig(ctx).Enabled {
				res := s.ResolveSessionRoute(ctx, child.MachineID, routeSess)
				if res.DirectionID != "" {
					addTarget(res.DirectionID)
				} else if main := s.settings(ctx).Main; main != "" {
					addTarget(main)
				}
				for _, extra := range res.ReportTo {
					addTarget(extra)
				}
			} else if main := s.settings(ctx).Main; main != "" {
				addTarget(main)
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

func (s *Service) closeSessionTreeProcess(ctx context.Context, machine, handle string) error {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var result struct {
		Stopped *bool `json:"stopped"`
	}
	err := s.call(cctx, machine, nodeproto.StopIfIdle, map[string]any{
		"session_id": handle, "retire": true, "stop_cause": proto.StopIdle,
	}, &result)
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
	for _, ls := range s.liveFleetSessions() {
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
	byMachine := make(map[string][]proto.SessionTreeHibernateCandidate)
	nodeByKey := make(map[sessiontree.NodeKey]proto.SessionTreeNode, len(all))
	for _, n := range all {
		nodeByKey[sessiontree.KeyOf(n)] = n
		if n.Depth <= 0 || n.Hibernated || n.Hibernating || n.HandoverPending || pending[sessiontree.KeyOf(n)] {
			continue
		}
		handle := cmp.Or(n.ResumeHandle, n.SessionID)
		machine := sessiontree.RuntimeMachine(n)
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
			Busy:           sessionTreeBusy(ls, !hasOutput) || ls.SourceKind == proto.SourceRuntime && ls.PaneID == "",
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
	if err := s.closeSessionTreeProcess(ctx, sessiontree.RuntimeMachine(n), handle); err != nil {
		// A busy/unsupported node refused before closing. Keep unknown outcomes fenced until a receipt arrives.
		if refusedWith(err, "not_retirable") || isNoTerminalStopError(err) {
			no := false
			zero := time.Time{}
			_, _ = st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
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
	reconciled := 0
	for _, n := range all {
		if machine != "" && sessiontree.RuntimeMachine(n) != machine {
			continue
		}
		if n.HandoverPending && n.Hibernated && !n.State.Terminal() {
			if _, err := s.finishSessionTreeHandover(ctx, n); err == nil {
				reconciled++
			}
			continue
		}
		if !n.Hibernating {
			continue
		}
		if n.Hibernated {
			if d, ok := s.sessionTreeDevice(ctx, sessiontree.RuntimeMachine(n)); !ok || !d.Reachable {
				continue
			}
			if _, err := s.finishSessionTreeHibernate(ctx, n); err == nil {
				reconciled++
			}
			continue
		}
		// Resume was sent but its result could be lost. Only a live row confirms it came back.
		if live, ok := s.sessionTreeLiveSession(ctx, sessiontree.RuntimeMachine(n), n.ResumeHandle); ok && live.Status != proto.StatusOffline && !stoppedAgent(live) {
			no := false
			zero := time.Time{}
			if _, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
				Machine: n.MachineID, Session: n.SessionID, Hibernating: &no, HibernatedAt: &zero,
			}, n.UpdatedAt); err == nil {
				reconciled++
			}
		}
	}
	if reconciled > 0 {
		s.broadcastSessionTreeChanged(ctx)
	}
	return reconciled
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
	project := sessiontree.IsProjectSessionID(sid)
	if project {
		if err := s.requireActiveProjectNode(ctx, *node); err != nil {
			return proto.SessionTreeNode{}, err
		}
		if !s.projectManagerReachable(ctx, sessiontree.RuntimeMachine(*node)) {
			return proto.SessionTreeNode{}, apierr.ErrOffline
		}
	}
	if project && node.Hibernated && node.HibernatedAt.IsZero() {
		projects, err := s.projectStore().ListProjects(ctx)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		for _, p := range projects {
			if p.NodeKey == string(node.EntityRef()) && s.legacyProjectManagerLive(ctx, *node, p) {
				no := false
				return st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
					Machine: mid, Session: sid, Hibernated: &no,
				}, node.UpdatedAt)
			}
		}
	}
	if node.Hibernating || node.HandoverPending || node.State.Terminal() {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	if !node.Hibernated {
		if project {
			return s.projectManagerLaunchState(ctx, *node)
		}
		return *node, nil
	}
	m, reachable := s.sessionTreeDevice(ctx, sessiontree.RuntimeMachine(*node))
	if !reachable || !m.Reachable {
		return proto.SessionTreeNode{}, fmt.Errorf("machine %s is offline; cannot resume %s", node.MachineID, node.EntityRef())
	}

	if sessiontree.IsProjectSessionID(node.SessionID) && node.ResumeHandle == "" {
		return s.launchDormantProject(ctx, m, *node)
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
		"cwd":               cwd,
		"resume_session_id": resumeHandle,
		"tree_session_id":   node.SessionID,
		"tab_name":          cmp.Or(node.Title, node.SessionID),
	}
	if err := s.applyModel(ctx, "agent.new", params); err != nil {
		s.logf("session_tree resume %s: applyModel fallback: %v", node.EntityRef(), err)
	}
	applySessionTreePermission(params, node.Policy.AllowWrite || node.Depth == 0)
	claim, err := st.SessionTreeClaimResume(ctx, *node, s.sessionTreeRuntimeConfig(ctx).MaxLiveChildrenPerMachine)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartTimeout)
	defer cancel()
	var res struct {
		Session proto.Session `json:"session"`
	}
	if err := s.call(sctx, m.ID, DeviceSessionStart, params, &res); err != nil {
		if !startResultUnknown(err) && !sendUnknown(err) {
			yes, no := true, false
			_, _ = st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
				Machine: mid, Session: sid, Hibernated: &yes, Hibernating: &no,
			}, claim.UpdatedAt)
		}
		return proto.SessionTreeNode{}, fmt.Errorf("resume child agent %s: %w", node.EntityRef(), err)
	}
	newHandle := cmp.Or(strings.TrimSpace(res.Session.SessionID), resumeHandle)
	hibFalse := false
	zeroTime := time.Time{}
	active := proto.SessionTreeStateActive
	updated, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine:      node.MachineID,
		Session:      node.SessionID,
		State:        &active,
		Hibernated:   &hibFalse,
		Hibernating:  &hibFalse,
		HibernatedAt: &zeroTime,
		ResumeHandle: &newHandle,
	}, claim.UpdatedAt)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	s.syncSessionTreeFoldLink(updated)
	s.deliverSessionTreeEvent(ctx, updated, proto.SessionTreeEvent{
		Kind:      proto.SessionTreeEventResumed,
		RootRef:   updated.RootEntityRef(),
		ParentRef: updated.ParentEntityRef(),
		NodeRef:   updated.EntityRef(),
		Text:      fmt.Sprintf("Resumed session %s using resume handle %s.", updated.EntityRef(), newHandle),
		CreatedAt: time.Now().UTC(),
	})
	s.broadcastSessionTreeChanged(ctx)
	return updated, nil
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
	if err != nil || node == nil || node.State.Terminal() || node.Hibernated || node.Hibernating {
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
		updated, perr := s.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
			Machine: node.MachineID, Session: node.SessionID, State: &st,
			RetryCount: &rc, RetryAfter: &ra, RetryAnchor: &anc, LastError: &lastErr, LastErrorKind: &lastKind, FinalFailureNotified: notifiedPtr,
		}, node.UpdatedAt, events...)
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
		if _, err := s.sessionTreeStore().SessionTreePatchRuntime(ctx, patch, node.UpdatedAt); err == nil {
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
	terminal := n.RetryAfter.IsZero() || n.RetryCount < 1 || n.RetryCount > limit
	if !terminal {
		if m, ok := s.sessionTreeDevice(ctx, n.MachineID); !ok || !m.Reachable {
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
	if terminal {
		failure = claim.LastError
		if failure == "" {
			failure = string(proto.SessionTreeStateError)
		}
	} else {
		sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := s.call(sctx, n.MachineID, DeviceSessionSend, map[string]any{
			"session_id":    cmp.Or(n.ResumeHandle, n.SessionID),
			"text":          "Previous turn hit a transient error. Please retry and continue from where you left off.",
			"client_msg_id": string(sessionTreeOperationID("retry", n.MachineID, n.SessionID, n.RetryAnchor, strconv.Itoa(n.RetryCount))),
		}, nil)
		cancel()
		if err != nil {
			failure = clip(oneLine(err.Error()), 300)
		}
	}
	patch := proto.SessionTreeRuntimePatch{Machine: n.MachineID, Session: n.SessionID, State: &next}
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
			s.publishSessionTreeReport(context.WithoutCancel(ctx), updated, ev)
		}
		s.broadcastSessionTreeChanged(context.WithoutCancel(ctx))
	}
	return failure == ""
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
		if len(kids) == 0 || sessiontree.IsProjectSessionID(n.SessionID) {
			continue
		}
		handle := cmp.Or(n.ResumeHandle, n.SessionID)
		ls, ok := liveByKey[sessiontree.NodeKey{MachineID: n.MachineID, SessionID: handle}]
		if !ok {
			continue
		}
		if snapshot, ready := sessionTreeHandoverReply(n, ls.LastText); ready && !sessionTreeBusy(ls, false) {
			_, _ = s.SessionTreeCompleteHandover(ctx, proto.SessionTreeHandoverRequest{
				Machine: n.MachineID, Session: n.SessionID,
				Snapshot: proto.SessionTreeHandoverSnapshot{NodeRef: n.EntityRef(), State: snapshot},
			})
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
		marker := sessionTreeHandoverMarker(n)
		prompt := sessiontree.HandoverPrompt(n, kids) + "\nBegin the snapshot with this line: " + marker
		sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := s.call(sctx, n.MachineID, DeviceSessionSend, map[string]any{
			"session_id": handle, "text": prompt, "client_msg_id": marker,
		}, nil)
		cancel()
		if err != nil {
			continue
		}
		pending := true
		if _, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
			Machine: n.MachineID, Session: n.SessionID, HandoverPending: &pending,
		}, n.UpdatedAt); err != nil {
			continue
		}
		requested++
	}
	return requested
}

func sessionTreeHandoverMarker(n proto.SessionTreeNode) string {
	return "tree-handover:" + n.SessionID + ":" + strconv.Itoa(n.HandoverCount+1)
}

func sessionTreeHandoverReply(n proto.SessionTreeNode, text string) (string, bool) {
	line, body, _ := strings.Cut(strings.TrimSpace(text), "\n")
	body = strings.TrimSpace(body)
	return body, n.HandoverPending && !n.Hibernated && !n.Hibernating && line == sessionTreeHandoverMarker(n) && body != ""
}

// SessionTreeCompleteHandover stores the handover snapshot as a <=10 KB artifact on the parent node,
// launches a continuation session on the same tree node with that snapshot as its first context,
// and links old -> new (PredecessorRef / SuccessorRef) while keeping children attached.
func (s *Service) SessionTreeCompleteHandover(ctx context.Context, req proto.SessionTreeHandoverRequest) (proto.SessionTreeNode, error) {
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
	operationID := sessionTreeOperationID("handover", mid, sid)
	if old, found, err := s.sessionTreeLaunchResult(ctx, operationID); found || err != nil {
		return old, err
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

	if m, reachable := s.sessionTreeDevice(ctx, node.MachineID); !reachable || !m.Reachable {
		return proto.SessionTreeNode{}, fmt.Errorf("machine %s is offline; cannot start continuation session", node.MachineID)
	}
	yes := true
	needsStop := !node.Hibernated
	claim, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: mid, Session: sid, HandoverPending: &yes, HandoverArtifact: &startupContext,
		Hibernated: &yes, Hibernating: &needsStop,
	}, node.UpdatedAt)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	return s.finishSessionTreeHandover(ctx, claim)
}

func (s *Service) finishSessionTreeHandover(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	st := s.sessionTreeStore()
	m, ok := s.sessionTreeDevice(ctx, node.MachineID)
	if !ok || !m.Reachable {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	if node.Hibernating {
		if err := s.closeSessionTreeProcess(ctx, node.MachineID, cmp.Or(node.ResumeHandle, node.SessionID)); err != nil {
			// The authoritative activity check refused. Leave the predecessor running and make another request possible.
			if refusedWith(err, "not_retirable") || isNoTerminalStopError(err) {
				no := false
				_, _ = st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
					Machine: node.MachineID, Session: node.SessionID, HandoverPending: &no, Hibernated: &no, Hibernating: &no,
				}, node.UpdatedAt)
			}
			return proto.SessionTreeNode{}, err
		}
		no := false
		stopped, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
			Machine: node.MachineID, Session: node.SessionID, Hibernating: &no,
		}, node.UpdatedAt)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		node = stopped
	}
	reservation := assistantwire.SessionTreeLaunchReservation{
		OperationID: sessionTreeOperationID("handover", node.MachineID, node.SessionID), Target: wireids.SessionID(newStartSessionID()),
		Brief: node.HandoverArtifact, MachineCap: s.sessionTreeRuntimeConfig(ctx).MaxLiveChildrenPerMachine,
	}
	continued, err := st.SessionTreeContinueNode(ctx, node.MachineID, node.SessionID, node.UpdatedAt, reservation)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	op := assistantwire.SessionTreeLaunchOperation{
		OperationID: reservation.OperationID, MachineID: wireids.MachineID(continued.MachineID), SessionID: wireids.SessionID(continued.SessionID), Target: reservation.Target, Phase: assistantwire.SessionTreeLaunchReserved,
	}
	return s.dispatchSessionTreeContinuation(ctx, m, continued, op)
}

func (s *Service) dispatchSessionTreeContinuation(ctx context.Context, m Device, n proto.SessionTreeNode, op assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error) {
	var pool *proto.ExecutionPoolResolveResult
	if n.DefaultPool != "" {
		if _, found := s.lookupEffectivePool(ctx, n.DefaultPool); found {
			res, err := s.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
				Pool: n.DefaultPool, StickyMachine: n.MachineID, AllowedMachines: []string{n.MachineID},
			}, s.lang(ctx))
			if err != nil {
				return proto.SessionTreeNode{}, err
			}
			if res.Kind == proto.ExecutionPoolNode && res.Machine == n.MachineID && !res.Saturated {
				pool = &res
			}
		}
	}
	continued, err := s.dispatchReservedSessionTreeLaunch(ctx, m, n, n, proto.SessionTreeSpawnRequest{}, pool, op)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	s.syncSessionTreeFoldLink(continued)
	if nodes, err := s.sessionTreeStore().SessionTreeListByRoot(ctx, continued.RootMachineID, continued.RootSessionID); err == nil {
		for _, child := range nodes {
			if child.ParentMachineID == continued.MachineID && child.ParentSessionID == continued.SessionID {
				s.syncSessionTreeFoldLink(child)
			}
		}
	}
	s.recordSessionTreeEvent(ctx, proto.SessionTreeEvent{
		Kind: proto.SessionTreeEventHandover, RootRef: continued.RootEntityRef(), ParentRef: continued.ParentEntityRef(), NodeRef: continued.EntityRef(),
		Text: fmt.Sprintf("Handed over %s to %s.", continued.PredecessorRef, continued.EntityRef()),
	})
	s.broadcastSessionTreeChanged(ctx)
	return continued, nil
}

// ---- Background Runtime Loop ----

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
			s.RunSessionTreeRetryPass(ctx, now)
			s.RunSessionTreeHibernatePass(ctx, now)
			s.RunSessionTreeHandoverPass(ctx)
		}
	}
}
