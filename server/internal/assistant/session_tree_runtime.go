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

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

const (
	sessionTreeRuntimeTick = 30 * time.Second
	maxSessionTreeEvents   = 256
)

// queuedTreeBrief holds a child's startup brief until the launched agent leaves startup prompts
// and confirms delivery.
type queuedTreeBrief struct {
	Machine       string
	TargetSession string
	NodeSession   string
	Text          string
	ClientMsgID   string
	QueuedAt      time.Time
}

// sessionTreeRuntimeBook tracks in-memory brief queues, structured tree events, and screen/transcript
// activity baselines for safe hibernation re-sampling. Unexported so internal/assistant stays clean.
type sessionTreeRuntimeBook struct {
	mu              sync.Mutex
	briefs          map[sessiontree.NodeKey]queuedTreeBrief
	events          []proto.SessionTreeEvent
	eventSeq        uint64
	screenBaseline  map[sessiontree.NodeKey]string
	itemsBaseline   map[sessiontree.NodeKey]int
	sessionStarted  map[sessiontree.NodeKey]time.Time
	configOverride  *proto.SessionTreeRuntimeConfig
	runtimePassTick time.Duration // 0 => sessionTreeRuntimeTick (tests may shorten)
}

func (r *sessionTreeRuntimeBook) ensureLocked() {
	if r.briefs == nil {
		r.briefs = make(map[sessiontree.NodeKey]queuedTreeBrief)
	}
	if r.screenBaseline == nil {
		r.screenBaseline = make(map[sessiontree.NodeKey]string)
	}
	if r.itemsBaseline == nil {
		r.itemsBaseline = make(map[sessiontree.NodeKey]int)
	}
	if r.sessionStarted == nil {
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
	st := s.sessionTreeStore()
	if n, err := st.SessionTreeGet(ctx, machine, session); err != nil || n != nil {
		return n, err
	}
	all, err := st.SessionTreeListAll(ctx, 2000)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].MachineID == machine && all[i].ResumeHandle == session {
			cp := all[i]
			return &cp, nil
		}
	}
	return nil, nil
}

// countMachineLiveTreeChildren counts non-terminal, non-hibernated child nodes currently live on machine.
func (s *Service) countMachineLiveTreeChildren(ctx context.Context, machine string) int {
	all, err := s.sessionTreeStore().SessionTreeListAll(ctx, 2000)
	if err != nil {
		return 0
	}
	liveByKey := make(map[sessiontree.NodeKey]proto.Session)
	for _, ls := range s.liveFleetSessions() {
		if ls.MachineID == machine {
			liveByKey[sessiontree.NodeKey{MachineID: ls.MachineID, SessionID: ls.SessionID}] = ls
		}
	}
	count := 0
	for _, n := range all {
		if n.MachineID != machine || n.Depth <= 0 || n.State.Terminal() || n.Hibernated {
			continue
		}
		handle := cmp.Or(n.ResumeHandle, n.SessionID)
		if ls, ok := liveByKey[sessiontree.NodeKey{MachineID: n.MachineID, SessionID: handle}]; ok {
			if ls.Status != proto.StatusOffline && !stoppedAgent(ls) {
				count++
			}
		} else if len(liveByKey) == 0 && n.ResumeHandle != "" {
			// When no fleet snapshot has been published yet, treat launched non-hibernated nodes as live.
			count++
		}
	}
	return count
}

// launchSessionTreeAgent starts a child coding agent through the existing manager launch path
// (DeviceSessionStart + execution pool / agent.new model defaults).
func (s *Service) launchSessionTreeAgent(ctx context.Context, planned proto.SessionTreeNode, req proto.SessionTreeSpawnRequest, poolRes *proto.ExecutionPoolResolveResult) (proto.Session, bool, error) {
	if s.hub == nil && s.devs == nil {
		if req.LaunchRequired {
			return proto.Session{}, false, fmt.Errorf("machine %s is offline or unavailable for spawn", planned.MachineID)
		}
		return proto.Session{}, false, nil
	}
	m, reachable := s.device(ctx, planned.MachineID)
	if !reachable || !m.Reachable {
		if req.LaunchRequired {
			return proto.Session{}, false, fmt.Errorf("machine %s is offline or unavailable for spawn", planned.MachineID)
		}
		return proto.Session{}, false, nil
	}
	cwd := cmp.Or(strings.TrimSpace(planned.Workspace.Path), strings.TrimSpace(planned.Workspace.BaseCWD))
	if cwd == "" {
		if req.LaunchRequired {
			return proto.Session{}, false, fmt.Errorf("%w: workspace cwd is required to launch child agent", sessiontree.ErrWorkspaceViolation)
		}
		return proto.Session{}, false, nil
	}
	params := map[string]any{
		"cwd":      cwd,
		"tab_name": cmp.Or(strings.TrimSpace(planned.Title), localTabName(req.Prompt)),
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
	if !planned.Policy.AllowWrite && params["permission_mode"] == nil {
		params["permission_mode"] = "plan"
	}
	if params["launcher"] == nil {
		if err := s.applyModel(ctx, "agent.new", params); err != nil {
			s.logf("session_tree spawn %s: applyModel fallback: %v", planned.EntityRef(), err)
		}
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartTimeout)
	defer cancel()
	var res struct {
		Session proto.Session `json:"session"`
	}
	if err := s.call(sctx, m.ID, DeviceSessionStart, params, &res); err != nil {
		return proto.Session{}, false, fmt.Errorf("launch child agent on %s: %w", m.ID, err)
	}
	launched := res.Session
	launched.MachineID = cmp.Or(strings.TrimSpace(launched.MachineID), m.ID)
	s.sessionTreeRT.mu.Lock()
	s.sessionTreeRT.ensureLocked()
	s.sessionTreeRT.sessionStarted[sessiontree.NodeKey{MachineID: launched.MachineID, SessionID: cmp.Or(launched.SessionID, planned.SessionID)}] = time.Now().UTC()
	s.sessionTreeRT.mu.Unlock()
	return launched, true, nil
}

// ---- Brief Queue & Resilient Delivery ----

func (s *Service) enqueueSessionTreeBrief(ctx context.Context, machine, targetSession, nodeSession, text string) {
	text = strings.TrimSpace(text)
	if machine == "" || targetSession == "" || text == "" {
		return
	}
	key := sessiontree.NodeKey{MachineID: machine, SessionID: targetSession}
	item := queuedTreeBrief{
		Machine:       machine,
		TargetSession: targetSession,
		NodeSession:   nodeSession,
		Text:          text,
		ClientMsgID:   "tree-brief:" + cmp.Or(nodeSession, targetSession),
		QueuedAt:      time.Now().UTC(),
	}
	s.sessionTreeRT.mu.Lock()
	s.sessionTreeRT.ensureLocked()
	s.sessionTreeRT.briefs[key] = item
	s.sessionTreeRT.mu.Unlock()

	// Attempt immediate delivery only if the session is already ready (not stuck on a startup prompt).
	if sess, ok := s.decoratedSession(machine, targetSession); ok {
		if !sessionReadyForBrief(sess) {
			return
		}
	} else if sess, ok := s.session(ctx, machine, targetSession); ok {
		if !sessionReadyForBrief(sess) {
			return
		}
	}
	_ = s.tryDeliverSessionTreeBrief(ctx, key)
}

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
	s.sessionTreeRT.mu.Lock()
	defer s.sessionTreeRT.mu.Unlock()
	item, ok := s.sessionTreeRT.briefs[sessiontree.NodeKey{MachineID: machine, SessionID: session}]
	return item.Text, ok
}

func (s *Service) tryDeliverSessionTreeBrief(ctx context.Context, key sessiontree.NodeKey) bool {
	s.sessionTreeRT.mu.Lock()
	item, ok := s.sessionTreeRT.briefs[key]
	s.sessionTreeRT.mu.Unlock()
	if !ok {
		return false
	}
	m, reachable := s.device(ctx, item.Machine)
	if !reachable || !m.Reachable {
		return false
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	params := map[string]any{
		"session_id":    item.TargetSession,
		"text":          item.Text,
		"client_msg_id": item.ClientMsgID,
	}
	if err := s.call(sctx, item.Machine, DeviceSessionSend, params, nil); err != nil {
		s.logf("session_tree brief delivery %s/%s deferred: %v", item.Machine, short(item.TargetSession), err)
		return false
	}
	s.sessionTreeRT.mu.Lock()
	if cur, exists := s.sessionTreeRT.briefs[key]; exists && cur.ClientMsgID == item.ClientMsgID {
		delete(s.sessionTreeRT.briefs, key)
	}
	s.sessionTreeRT.mu.Unlock()
	return true
}

func (s *Service) sessionTreeSessionsChanged(ctx context.Context, d DeviceSessions) {
	s.DrainSessionTreeBriefs(ctx, d.MachineID, d.Sessions)
}

// DrainSessionTreeBriefs attempts delivery of any queued child briefs on machine whose sessions
// have cleared startup prompts and are ready to accept input.
func (s *Service) DrainSessionTreeBriefs(ctx context.Context, machine string, sessions []proto.Session) int {
	byID := make(map[string]proto.Session, len(sessions))
	for _, sess := range sessions {
		byID[sess.SessionID] = sess
	}
	s.sessionTreeRT.mu.Lock()
	var due []sessiontree.NodeKey
	for k := range s.sessionTreeRT.briefs {
		if k.MachineID != machine {
			continue
		}
		if sess, ok := byID[k.SessionID]; ok && sessionReadyForBrief(sess) {
			due = append(due, k)
		}
	}
	s.sessionTreeRT.mu.Unlock()
	delivered := 0
	for _, k := range due {
		if s.tryDeliverSessionTreeBrief(ctx, k) {
			delivered++
		}
	}
	return delivered
}

// ---- Structured Parent Events (never fake user messages) ----

func (s *Service) recordSessionTreeEvent(_ context.Context, ev proto.SessionTreeEvent) proto.SessionTreeEvent {
	s.sessionTreeRT.mu.Lock()
	s.sessionTreeRT.eventSeq++
	if ev.EventKey == "" {
		ev.EventKey = fmt.Sprintf("ste_%d", s.sessionTreeRT.eventSeq)
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	s.sessionTreeRT.events = append(s.sessionTreeRT.events, ev)
	if len(s.sessionTreeRT.events) > maxSessionTreeEvents {
		s.sessionTreeRT.events = s.sessionTreeRT.events[len(s.sessionTreeRT.events)-maxSessionTreeEvents:]
	}
	s.sessionTreeRT.mu.Unlock()
	return ev
}

// SessionTreeEvents returns recorded structured events filtered by optional parentRef and/or nodeRef.
func (s *Service) SessionTreeEvents(parentRef, nodeRef proto.EntityRef) []proto.SessionTreeEvent {
	s.sessionTreeRT.mu.Lock()
	defer s.sessionTreeRT.mu.Unlock()
	out := make([]proto.SessionTreeEvent, 0, len(s.sessionTreeRT.events))
	for _, ev := range s.sessionTreeRT.events {
		if parentRef != "" && ev.ParentRef != parentRef {
			continue
		}
		if nodeRef != "" && ev.NodeRef != nodeRef {
			continue
		}
		out = append(out, ev)
	}
	return out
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
	ev = s.recordSessionTreeEvent(ctx, ev)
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
func (s *Service) resampleSessionTreeActive(ctx context.Context, machine, handle string) bool {
	if sess, ok := s.decoratedSession(machine, handle); ok {
		if runtimeSessionBusy(sess) {
			return true
		}
	} else if sess, ok := s.session(ctx, machine, handle); ok {
		if runtimeSessionBusy(sess) {
			return true
		}
	}
	key := sessiontree.NodeKey{MachineID: machine, SessionID: handle}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	// Re-sample terminal screen output.
	var screenRes struct {
		Text   string `json:"text"`
		Active bool   `json:"active"`
	}
	if err := s.call(rctx, machine, "session.screen", map[string]any{"session_id": handle, "lines": 20}, &screenRes); err == nil {
		if screenRes.Active {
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
		Items []json.RawMessage `json:"items"`
		Total int               `json:"total"`
	}
	if err := s.call(rctx, machine, DeviceSessionItems, map[string]any{"session_id": handle, "limit": 5}, &itemsRes); err == nil {
		count := max(itemsRes.Total, len(itemsRes.Items))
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

func (s *Service) closeSessionTreeProcess(ctx context.Context, machine, handle string, live *proto.Session) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	if live != nil && runtimeCanClose(*live) {
		return s.call(cctx, machine, "session.close", map[string]any{"session_id": handle}, nil)
	}
	err := s.call(cctx, machine, nodeproto.StopIfIdle, map[string]any{
		"session_id":     handle,
		"retire":         true,
		"stop_cause":     proto.StopIdle,
		"close_terminal": false,
	}, nil)
	if err != nil && isNoTerminalStopError(err) {
		return s.call(cctx, machine, "session.close", map[string]any{"session_id": handle}, nil)
	}
	return err
}

// RunSessionTreeHibernatePass runs one per-machine hibernation pass in strict priority order:
// (a) startup no-output >= 30m, (b) idle > 120m, (c) >6 live children on machine & LRU idle > 15m,
// capped at 2 reclaimed per machine per pass, with activity re-sampling and two-phase persistence.
func (s *Service) RunSessionTreeHibernatePass(ctx context.Context, now time.Time) []proto.SessionTreeHibernateDecision {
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

	byMachine := make(map[string][]proto.SessionTreeHibernateCandidate)
	nodeByKey := make(map[sessiontree.NodeKey]proto.SessionTreeNode, len(all))
	for _, n := range all {
		nodeByKey[sessiontree.KeyOf(n)] = n
		if n.Depth <= 0 || n.State.Terminal() || n.Hibernated {
			continue
		}
		handle := cmp.Or(n.ResumeHandle, n.SessionID)
		ls, ok := liveByKey[sessiontree.NodeKey{MachineID: n.MachineID, SessionID: handle}]
		if !ok || ls.Status == proto.StatusOffline || stoppedAgent(ls) {
			continue
		}
		s.sessionTreeRT.mu.Lock()
		started := s.sessionTreeRT.sessionStarted[sessiontree.NodeKey{MachineID: n.MachineID, SessionID: handle}]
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
		byMachine[n.MachineID] = append(byMachine[n.MachineID], proto.SessionTreeHibernateCandidate{
			Node:           n,
			Live:           true,
			Busy:           runtimeSessionBusy(ls),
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
			if s.resampleSessionTreeActive(ctx, node.MachineID, handle) {
				s.logf("session_tree hibernate skip %s: recent screen/transcript activity detected", node.EntityRef())
				continue
			}
			// Two-phase protocol: Phase 1 — persist hibernated=true, hibernating=true FIRST.
			hibTrue := true
			hibAt := now.UTC()
			if _, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
				Machine:      node.MachineID,
				Session:      node.SessionID,
				Hibernated:   &hibTrue,
				Hibernating:  &hibTrue,
				HibernatedAt: &hibAt,
				ResumeHandle: &handle,
			}); err != nil {
				s.logf("session_tree hibernate phase 1 %s: %v", node.EntityRef(), err)
				continue
			}
			// Phase 2 — close the live process while keeping worktree and transcript intact.
			ls, hasLive := liveByKey[sessiontree.NodeKey{MachineID: node.MachineID, SessionID: handle}]
			var livePtr *proto.Session
			if hasLive {
				livePtr = &ls
			}
			if err := s.closeSessionTreeProcess(ctx, node.MachineID, handle, livePtr); err != nil {
				s.logf("session_tree hibernate phase 2 close %s: %v (left for reconciliation)", node.EntityRef(), err)
				continue
			}
			hibFalse := false
			if updated, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
				Machine:     node.MachineID,
				Session:     node.SessionID,
				Hibernating: &hibFalse,
			}); err == nil {
				s.deliverSessionTreeEvent(ctx, updated, proto.SessionTreeEvent{
					Kind:      proto.SessionTreeEventHibernated,
					RootRef:   updated.RootEntityRef(),
					ParentRef: updated.ParentEntityRef(),
					NodeRef:   updated.EntityRef(),
					Text:      fmt.Sprintf("Hibernated (%s) after %s; worktree and transcript preserved.", dec.Reason, dec.IdleFor.Round(time.Minute)),
					CreatedAt: now.UTC(),
				})
			}
			reclaimed = append(reclaimed, dec)
			s.broadcastSessionTreeChanged(ctx)
		}
	}
	return reclaimed
}

// reconcileSessionTreeHibernations finishes any half-done two-phase hibernations left behind
// across a manager restart (nodes persisted with Hibernated=true and Hibernating=true or still live).
func (s *Service) reconcileSessionTreeHibernations(ctx context.Context) int {
	st := s.sessionTreeStore()
	all, err := st.SessionTreeListAll(ctx, 2000)
	if err != nil {
		return 0
	}
	liveByKey := make(map[sessiontree.NodeKey]proto.Session)
	for _, ls := range s.liveFleetSessions() {
		liveByKey[sessiontree.NodeKey{MachineID: ls.MachineID, SessionID: ls.SessionID}] = ls
	}
	reconciled := 0
	for _, n := range all {
		if !n.Hibernated {
			continue
		}
		handle := cmp.Or(n.ResumeHandle, n.SessionID)
		ls, stillLive := liveByKey[sessiontree.NodeKey{MachineID: n.MachineID, SessionID: handle}]
		if !n.Hibernating && (!stillLive || ls.Status == proto.StatusOffline || stoppedAgent(ls)) {
			continue
		}
		var livePtr *proto.Session
		if stillLive {
			livePtr = &ls
		}
		if stillLive && ls.Status != proto.StatusOffline && !stoppedAgent(ls) {
			if err := s.closeSessionTreeProcess(ctx, n.MachineID, handle, livePtr); err != nil {
				s.logf("session_tree reconcile hibernate close %s: %v", n.EntityRef(), err)
				continue
			}
		}
		hibFalse := false
		if _, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
			Machine:     n.MachineID,
			Session:     n.SessionID,
			Hibernating: &hibFalse,
		}); err == nil {
			reconciled++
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
	if !node.Hibernated {
		return *node, nil
	}
	if node.State.Terminal() {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: cannot resume terminal node (%s)", sessiontree.ErrInvalidState, node.State)
	}
	rtCfg := s.sessionTreeRuntimeConfig(ctx)
	if node.Depth > 0 {
		if err := sessiontree.CheckMachineLiveCap(node.MachineID, s.countMachineLiveTreeChildren(ctx, node.MachineID), rtCfg); err != nil {
			return proto.SessionTreeNode{}, err
		}
	}
	m, reachable := s.device(ctx, node.MachineID)
	if !reachable || !m.Reachable {
		return proto.SessionTreeNode{}, fmt.Errorf("machine %s is offline; cannot resume %s", node.MachineID, node.EntityRef())
	}

	resumeHandle := cmp.Or(strings.TrimSpace(node.ResumeHandle), node.SessionID)
	cwd := cmp.Or(strings.TrimSpace(node.Workspace.Path), strings.TrimSpace(node.Workspace.BaseCWD))
	params := map[string]any{
		"cwd":               cwd,
		"resume_session_id": resumeHandle,
		"tab_name":          cmp.Or(node.Title, node.SessionID),
	}
	if err := s.applyModel(ctx, "agent.new", params); err != nil {
		s.logf("session_tree resume %s: applyModel fallback: %v", node.EntityRef(), err)
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartTimeout)
	defer cancel()
	var res struct {
		Session proto.Session `json:"session"`
	}
	if err := s.call(sctx, m.ID, DeviceSessionStart, params, &res); err != nil {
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
	})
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
	if err != nil || node == nil || node.State.Terminal() {
		return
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
		if dec.EmitParentEvent {
			t := true
			notifiedPtr = &t
		}
		updated, perr := s.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
			Machine:              node.MachineID,
			Session:              node.SessionID,
			State:                &st,
			RetryCount:           &rc,
			RetryAfter:           &ra,
			RetryAnchor:          &anc,
			LastError:            &lastErr,
			LastErrorKind:        &lastKind,
			FinalFailureNotified: notifiedPtr,
		})
		if perr != nil {
			s.logf("session_tree error transition %s: %v", node.EntityRef(), perr)
			return
		}
		if dec.EmitParentEvent && updated.ParentSessionID != "" {
			s.deliverSessionTreeEvent(ctx, updated, proto.SessionTreeEvent{
				Kind:       proto.SessionTreeEventErrorFinal,
				RootRef:    updated.RootEntityRef(),
				ParentRef:  updated.ParentEntityRef(),
				NodeRef:    updated.EntityRef(),
				Text:       lastErr,
				Suggestion: dec.Suggestion,
				CreatedAt:  now,
			})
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
		if _, err := s.sessionTreeStore().SessionTreePatchRuntime(ctx, patch); err == nil {
			s.broadcastSessionTreeChanged(ctx)
		}
	}

	// 4. If this parent was waiting on a handover snapshot response, complete the handover now.
	if node.HandoverPending && strings.TrimSpace(sess.LastText) != "" {
		_, _ = s.SessionTreeCompleteHandover(ctx, proto.SessionTreeHandoverRequest{
			Machine: node.MachineID,
			Session: node.SessionID,
			Snapshot: proto.SessionTreeHandoverSnapshot{
				NodeRef: node.EntityRef(),
				State:   strings.TrimSpace(sess.LastText),
			},
		})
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
	all, err := s.sessionTreeStore().SessionTreeListAll(ctx, 2000)
	if err != nil {
		return 0
	}
	retried := 0
	for _, n := range all {
		if n.State != proto.SessionTreeStateRetrying || n.RetryAfter.IsZero() || now.Before(n.RetryAfter) {
			continue
		}
		handle := cmp.Or(n.ResumeHandle, n.SessionID)
		m, reachable := s.device(ctx, n.MachineID)
		if !reachable || !m.Reachable {
			continue
		}
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		params := map[string]any{
			"session_id":    handle,
			"text":          "Previous turn hit a transient error. Please retry and continue from where you left off.",
			"client_msg_id": fmt.Sprintf("tree-retry:%s:%d", n.SessionID, n.RetryCount),
		}
		err := s.call(rctx, n.MachineID, DeviceSessionSend, params, nil)
		cancel()
		if err != nil {
			s.logf("session_tree retry %s attempt %d failed: %v", n.EntityRef(), n.RetryCount, err)
			continue
		}
		zeroTime := time.Time{}
		active := proto.SessionTreeStateActive
		if _, perr := s.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
			Machine:    n.MachineID,
			Session:    n.SessionID,
			State:      &active,
			RetryAfter: &zeroTime,
		}); perr == nil {
			retried++
		}
	}
	if retried > 0 {
		s.broadcastSessionTreeChanged(ctx)
	}
	return retried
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
		if len(kids) == 0 {
			continue
		}
		handle := cmp.Or(n.ResumeHandle, n.SessionID)
		ls, ok := liveByKey[sessiontree.NodeKey{MachineID: n.MachineID, SessionID: handle}]
		if !ok {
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
		prompt := sessiontree.HandoverPrompt(n, kids)
		pendingTrue := true
		if _, err := st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
			Machine:         n.MachineID,
			Session:         n.SessionID,
			HandoverPending: &pendingTrue,
		}); err != nil {
			continue
		}
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		err := s.call(sctx, n.MachineID, DeviceSessionSend, map[string]any{
			"session_id":    handle,
			"text":          prompt,
			"client_msg_id": "tree-handover:" + n.SessionID + ":" + strconv.Itoa(n.HandoverCount+1),
		}, nil)
		cancel()
		if err != nil {
			pendingFalse := false
			_, _ = st.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
				Machine:         n.MachineID,
				Session:         n.SessionID,
				HandoverPending: &pendingFalse,
			})
			continue
		}
		requested++
	}
	return requested
}

// SessionTreeCompleteHandover stores the handover snapshot as a <=10 KB artifact on the parent node,
// launches a continuation session on the same tree node with that snapshot as its first context,
// and links old -> new (PredecessorRef / SuccessorRef) while keeping children attached.
func (s *Service) SessionTreeCompleteHandover(ctx context.Context, req proto.SessionTreeHandoverRequest) (proto.SessionTreeNode, error) {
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
	if node.State.Terminal() {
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

	m, reachable := s.device(ctx, node.MachineID)
	if !reachable || !m.Reachable {
		return proto.SessionTreeNode{}, fmt.Errorf("machine %s is offline; cannot start continuation session", node.MachineID)
	}
	cwd := cmp.Or(strings.TrimSpace(node.Workspace.Path), strings.TrimSpace(node.Workspace.BaseCWD))
	params := map[string]any{
		"cwd":      cwd,
		"tab_name": cmp.Or(node.Title, node.SessionID),
	}
	if node.DefaultPool != "" {
		if _, found := s.lookupEffectivePool(ctx, node.DefaultPool); found {
			if poolRes, perr := s.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
				Pool:          node.DefaultPool,
				StickyMachine: node.MachineID,
			}, s.lang(ctx)); perr == nil && poolRes.Kind == proto.ExecutionPoolNode && poolRes.Launcher != "" {
				params["launcher"] = poolRes.Launcher
				if poolRes.Spec.Model != "" {
					params["model"] = poolRes.Spec.Model
				}
				if poolRes.Spec.Effort != "" {
					params["effort"] = poolRes.Spec.Effort
				}
			}
		}
	}
	if params["launcher"] == nil {
		if err := s.applyModel(ctx, "agent.new", params); err != nil {
			s.logf("session_tree handover %s: applyModel fallback: %v", node.EntityRef(), err)
		}
	}

	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartTimeout)
	defer cancel()
	var res struct {
		Session proto.Session `json:"session"`
	}
	if err := s.call(sctx, m.ID, DeviceSessionStart, params, &res); err != nil {
		return proto.SessionTreeNode{}, fmt.Errorf("start continuation session for %s: %w", node.EntityRef(), err)
	}
	newSessionID := cmp.Or(strings.TrimSpace(res.Session.SessionID), "st_cont_"+randomHex(6))

	continued, err := st.SessionTreeContinueNode(ctx, node.MachineID, node.SessionID, newSessionID, artifact)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	s.syncSessionTreeFoldLink(continued)
	if treeNodes, lerr := st.SessionTreeListByRoot(ctx, continued.RootMachineID, continued.RootSessionID); lerr == nil {
		for _, child := range treeNodes {
			if child.ParentMachineID == continued.MachineID && child.ParentSessionID == continued.SessionID {
				s.syncSessionTreeFoldLink(child)
			}
		}
	}

	// Queue the bounded handover snapshot as the continuation session's first context.
	s.enqueueSessionTreeBrief(ctx, continued.MachineID, newSessionID, continued.SessionID, startupContext)

	s.recordSessionTreeEvent(ctx, proto.SessionTreeEvent{
		Kind:      proto.SessionTreeEventHandover,
		RootRef:   continued.RootEntityRef(),
		ParentRef: continued.ParentEntityRef(),
		NodeRef:   continued.EntityRef(),
		Text:      fmt.Sprintf("Handed over %s -> %s (artifact %d bytes).", node.EntityRef(), continued.EntityRef(), len(artifact)),
		CreatedAt: time.Now().UTC(),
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
			s.RunSessionTreeRetryPass(ctx, now)
			s.RunSessionTreeHibernatePass(ctx, now)
			s.RunSessionTreeHandoverPass(ctx)
		}
	}
}
