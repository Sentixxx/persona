package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistant/sessiontreecomp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

const codeSessionReferenceDenied = sessiontreecomp.CodeSessionReferenceDenied

// sessionTreeHost adapts *Service to sessiontreecomp.Host, embedding *Service for platform.Base.
type sessionTreeHost struct{ *Service }

var _ sessiontreecomp.Host = sessionTreeHost{}

func (h sessionTreeHost) HasHub() bool     { return h.hub != nil }
func (h sessionTreeHost) HasDevs() bool    { return h.devs != nil }
func (h sessionTreeHost) HasStoreFn() bool { return h.storeFn.Load() != nil }

// --- Broadcast, settings, and caller context ---

func (h sessionTreeHost) BroadcastSessionTreeChanged(ctx context.Context) {
	if h.hub == nil {
		return
	}
	h.broadcastEvent(context.WithoutCancel(ctx), assistantwire.ChangedEvent{Type: assistantwire.SessionTreeChanged})
}

func (h sessionTreeHost) SessionTreeRuntimeSetting(ctx context.Context) *proto.SessionTreeRuntimeConfig {
	return h.settings(ctx).SessionTreeRuntime
}

func (h sessionTreeHost) SaveSessionTreeRuntimeSetting(ctx context.Context, cfg proto.SessionTreeRuntimeConfig) error {
	_, err := h.updateSettings(ctx, func(st *Settings) error {
		cp := cfg
		st.SessionTreeRuntime = &cp
		return nil
	})
	return err
}

func (h sessionTreeHost) IsMainRootSession(ctx context.Context, machine, session string) bool {
	cfg, _ := h.settingsLastGood(ctx)
	return session == cfg.Main && h.physicalSameMachine(machine, cfg.mainRouteMachine())
}

func (h sessionTreeHost) ToolLanguage(ctx context.Context) string {
	return h.toolLanguage(ctx)
}

func (h sessionTreeHost) ToolCaller(ctx context.Context) (string, string) {
	caller, _ := ctx.Value(toolCallerKey{}).(toolCaller)
	return caller.machine, caller.conversation
}

// --- Machines, fleet, subagents, archives, and directions ---

func (h sessionTreeHost) Canonical(machine string) string { return h.canonical(machine) }

func (h sessionTreeHost) ReferenceMachine(machine string) string {
	return h.referenceMachine(machine)
}

func (h sessionTreeHost) PhysicalAliases(machine string) []string {
	return h.physicalAliases(machine)
}

func (h sessionTreeHost) ResolvePhysicalMachine(machine string) (string, []string) {
	return h.resolvePhysicalMachine(machine)
}

func (h sessionTreeHost) FleetMachineIDs() []string {
	list := h.fleetMachines()
	out := make([]string, len(list))
	for i, m := range list {
		out[i] = m.ID
	}
	return out
}

func (h sessionTreeHost) DecoratedSessions(machine string) []proto.Session {
	return h.decorated(machine)
}

func (h sessionTreeHost) DecoratedSession(machine, sid string) (proto.Session, bool) {
	return h.decoratedSession(machine, sid)
}

func (h sessionTreeHost) NodeSession(machine, id string) (proto.Session, bool) {
	return h.nodeSession(machine, id)
}

func (h sessionTreeHost) NodeSessions(machine string) []proto.Session {
	return h.nodeSessions(machine)
}

func (h sessionTreeHost) FleetShownSessions() map[string][]proto.Session {
	h.fleet.shownMu.Lock()
	defer h.fleet.shownMu.Unlock()
	return maps.Clone(h.fleet.shown)
}

func (h sessionTreeHost) SyncFoldLink(node proto.SessionTreeNode) {
	h.syncSessionTreeFoldLink(node)
}

func (h sessionTreeHost) EnsureSubagentsChecked(ctx context.Context, machine string, sessions []string) {
	h.ensureSubagentsChecked(ctx, machine, sessions)
}

func (h sessionTreeHost) SubagentParentLinks(keys []sessiontree.NodeKey) map[sessiontree.NodeKey]sessiontree.NodeKey {
	f := &h.fleet
	f.subagentsMu.RLock()
	defer f.subagentsMu.RUnlock()
	out := make(map[sessiontree.NodeKey]sessiontree.NodeKey, len(keys))
	for _, key := range keys {
		link := f.subagents[[2]string{key.MachineID, key.SessionID}]
		if link.ParentSession != "" {
			out[key] = sessiontree.NodeKey{MachineID: link.ParentMachine, SessionID: link.ParentSession}
		}
	}
	return out
}

func (h sessionTreeHost) ExcludedByContextDirFilter(ctx context.Context, machine string, sess proto.Session) bool {
	return h.excludedByContextDirFilter(ctx, machine, sess)
}

func (h sessionTreeHost) ArchiveSessions(ctx context.Context) ([]proto.Session, error) {
	st := h.store()
	if st == nil {
		return nil, nil
	}
	var archive map[string]agentArchive
	if _, err := st.Setting(ctx, agentArchivesKey, &archive); err != nil {
		return nil, err
	}
	out := make([]proto.Session, 0, len(archive))
	for _, record := range archive {
		out = append(out, archiveRow(record))
	}
	return out, nil
}

func (h sessionTreeHost) DirectionMachines(ctx context.Context) map[string]string {
	out := make(map[string]string)
	h.directions.mu.Lock()
	if h.directionsLocked(ctx) {
		for id, direction := range h.directions.m {
			if direction != nil {
				out[id] = direction.MachineID
			}
		}
	}
	h.directions.mu.Unlock()
	return out
}

// --- Projects ---

func (h sessionTreeHost) InitializeProjectTree(ctx context.Context) error {
	return h.initializeProjectTree(ctx)
}

func (h sessionTreeHost) ProjectTreeRoot(ctx context.Context) (sessiontree.NodeKey, error) {
	return h.projectStore().ProjectTreeRoot(ctx)
}

func (h sessionTreeHost) ProjectSessionNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	return h.projectSessionNode(ctx, machine, session)
}

func (h sessionTreeHost) ProjectLiveSessions(sessions []proto.Session, complete bool) []proto.Session {
	return h.projectLiveSessions(sessions, complete)
}

func (h sessionTreeHost) KnownProjectSessions(ctx context.Context) ([]proto.Session, error) {
	var out []proto.Session
	seen := make(map[sessiontree.NodeKey]bool)
	if st, ok := h.projectStore().(interface {
		KnownProjectSessions(context.Context, [2]string, int) ([]proto.Session, error)
	}); ok {
		for after := ([2]string{}); ; {
			page, err := st.KnownProjectSessions(ctx, after, projects.ProjectSortBatch)
			if err != nil {
				return nil, err
			}
			for _, row := range page {
				out = append(out, row)
				if row.SessionID != "" && !row.IsDeleted() {
					m, _ := h.resolvePhysicalMachine(row.MachineID)
					seen[sessiontree.NodeKey{MachineID: m, SessionID: row.SessionID}] = true
				}
			}
			if len(page) < projects.ProjectSortBatch {
				break
			}
			last := page[len(page)-1]
			after = [2]string{last.MachineID, last.SessionID}
		}
	}
	for after := ""; ; {
		ids, err := h.projectStore().ProjectSubjectIDs(ctx, "session", after, projects.ProjectSortBatch)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			var ref [2]string
			if err := json.Unmarshal([]byte(id), &ref); err != nil {
				return nil, err
			}
			key := sessiontree.NodeKey{MachineID: ref[0], SessionID: ref[1]}
			if !seen[key] {
				out = append(out, proto.Session{MachineID: ref[0], SessionID: ref[1]})
			}
		}
		if len(ids) < projects.ProjectSortBatch {
			break
		}
		after = ids[len(ids)-1]
	}
	return out, nil
}

func (h sessionTreeHost) RegisterObservedSession(ctx context.Context, row proto.Session, parent sessiontree.NodeKey) (bool, error) {
	return h.projectStore().RegisterObservedSession(ctx, row, parent)
}

func (h sessionTreeHost) SessionWorkerSupervisors(ctx context.Context, keys []sessiontree.NodeKey) (map[sessiontree.NodeKey]string, error) {
	workers := make(map[sessiontree.NodeKey]string)
	if st, ok := h.projectStore().(interface {
		ProjectWorkerSupervisors(context.Context, []sessiontree.NodeKey) (map[sessiontree.NodeKey]string, error)
	}); ok {
		for batch := range slices.Chunk(keys, projects.ProjectSortBatch) {
			more, err := st.ProjectWorkerSupervisors(ctx, batch)
			if err != nil {
				return nil, err
			}
			maps.Copy(workers, more)
		}
		return workers, nil
	}
	keySet := make(map[sessiontree.NodeKey]bool, len(keys))
	for _, k := range keys {
		keySet[k] = true
	}
	h.todos.mu.RLock()
	for _, todo := range h.todos.todos {
		if todo.Supervision == nil || todo.Supervision.Supervisor == "" {
			continue
		}
		for _, worker := range todo.Agents {
			key := sessiontree.NodeKey{MachineID: worker.MachineID, SessionID: worker.SessionID}
			if keySet[key] {
				workers[key] = todo.Supervision.Supervisor
			}
		}
	}
	h.todos.mu.RUnlock()
	return workers, nil
}

func (h sessionTreeHost) ProjectManagerNodeKeys(ctx context.Context) (map[string]sessiontree.NodeKey, error) {
	projectList, err := h.projectStore().ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]sessiontree.NodeKey)
	for _, project := range projectList {
		if project.MasterDirectionID != "" {
			out[project.MasterDirectionID.String()] = projects.ProjectNodeKey(project.NodeKey)
		}
	}
	return out, nil
}

func (h sessionTreeHost) ReparentFiling(key, parent sessiontree.NodeKey) (proto.SessionTreeNode, error) {
	return h.projects().ReparentFiling(key, parent)
}

func (h sessionTreeHost) ResumeProjectManager(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	return h.resumeProjectManager(ctx, node)
}

func (h sessionTreeHost) DeliverProjectReport(ctx context.Context, child proto.SessionTreeNode, ev proto.SessionTreeEvent, text string) bool {
	return h.deliverProjectReport(ctx, child, ev, text)
}

func (h sessionTreeHost) RoutedPoolForWork(ctx context.Context, machine, cwd, explicitPool string) string {
	return h.routedPoolForWork(ctx, machine, cwd, explicitPool)
}

func (h sessionTreeHost) WithHideSessionTreeProjects(ctx context.Context) context.Context {
	return context.WithValue(ctx, projects.HideSessionTreeProjects{}, true)
}

func (h sessionTreeHost) SessionTreeProjects(ctx context.Context, nodes []proto.SessionTreeNode, live []proto.Session) map[sessiontree.NodeKey]proto.SessionTreeProject {
	return h.sessionTreeProjects(ctx, nodes, live)
}

func (h sessionTreeHost) SessionTreeVisibleInputs(ctx context.Context, nodes []proto.SessionTreeNode, live []proto.Session) ([]proto.SessionTreeNode, []proto.Session) {
	return projects.SessionTreeVisibleInputs(ctx, nodes, live)
}

func (h sessionTreeHost) SessionTreeVisibleAncestors(ancestors []proto.SessionTreeNode, root sessiontree.NodeKey) []proto.SessionTreeNode {
	return projects.SessionTreeVisibleAncestors(ancestors, root)
}

func (h sessionTreeHost) IsLeader(ctx context.Context, sessionID string) bool {
	return h.isLeader(ctx, sessionID)
}

// --- Execution pools, models, worktree, and agent runtime helpers ---

func (h sessionTreeHost) LookupEffectivePool(ctx context.Context, idOrAlias string) (proto.ExecutionPoolConfig, bool) {
	return h.lookupEffectivePool(ctx, idOrAlias)
}

func (h sessionTreeHost) ResolveExecutionPool(ctx context.Context, req proto.ExecutionPoolResolveRequest, lang i18n.Lang) (proto.ExecutionPoolResolveResult, error) {
	return h.resolveExecutionPool(ctx, req, lang)
}

func (h sessionTreeHost) ApplyModel(ctx context.Context, op string, params map[string]any) error {
	return h.applyModel(ctx, op, params)
}

func (h sessionTreeHost) AgentStartedHost(ctx context.Context, m assistantwire.Device, params map[string]any) error {
	_, err := h.agentStartedHost(ctx, m, params)
	return err
}

func (h sessionTreeHost) NewWorktreeOn(ctx context.Context, machine, base, branch, engineKind string, isolated bool) (string, string, error) {
	wt, err := h.newWorktreeOn(ctx, machine, base, branch, engineKind, isolated)
	if err != nil {
		return "", "", err
	}
	return wt.Path, wt.Branch, nil
}

func (h sessionTreeHost) LauncherScopeErr(ctx context.Context, machine, launcher string) error {
	return h.launcherScopeErr(ctx, machine, launcher)
}

func (h sessionTreeHost) StartTimeout() time.Duration       { return agentStartTimeout }
func (h sessionTreeHost) StartResultUnknown(err error) bool { return startResultUnknown(err) }
func (h sessionTreeHost) SendUnknown(err error) bool        { return sendUnknown(err) }
func (h sessionTreeHost) RefusedWith(err error, code string) bool {
	return refusedWith(err, code)
}
func (h sessionTreeHost) IsNoTerminalStopError(err error) bool { return isNoTerminalStopError(err) }
func (h sessionTreeHost) LocalTabName(prompt string) string    { return localTabName(prompt) }

func (h sessionTreeHost) LatestTurnError(sess proto.Session) (string, string, string) {
	turnErr, turnKind := latestTurnError(sess)
	turnCode := cmp.Or(strings.TrimSpace(sess.TurnErrorCode), turnErrorCode(turnErr))
	return turnErr, turnKind, turnCode
}

func (h sessionTreeHost) RuntimeSessionBusy(sess proto.Session) bool {
	return runtimeSessionBusy(sess)
}

// --- Tools, guards, mentions, and compact recovery ---

func (h sessionTreeHost) CheckTreeSpawnGuards(ctx context.Context, machine, handle, session string) error {
	if err := h.toolVisibilityRefusal(ctx, machine, handle, "agent_start"); err != nil {
		return err
	}
	if err := h.guardRefusal(ctx, machine, handle, "agent_start"); err != nil {
		return err
	}
	if err := h.dispatchToolGuard(ctx, machine, handle, "agent_start"); err != nil {
		return err
	}
	if err := h.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	if err := h.workerRefusal(ctx, machine, handle); err != nil {
		return err
	}
	if handle != session {
		if err := h.workerRefusal(ctx, machine, session); err != nil {
			return err
		}
	}
	return nil
}

func (h sessionTreeHost) AllowUpReport(machine, session string, now time.Time) (bool, int, int) {
	return h.upReports.allow(machine, session, now), reportLimit, int(reportWindow.Minutes())
}

func (h sessionTreeHost) ResolveA2ARef(ctx context.Context, machine, session string) (string, string) {
	ref := h.a2aResolve(ctx, assistantwire.A2AConfig{}, a2aRef{machine, session})
	return ref.Machine, ref.Session
}

func (h sessionTreeHost) RecheckRoutedQuestions(ctx context.Context, now time.Time) {
	h.recheckRoutedQuestions(ctx, now)
}

func (h sessionTreeHost) CompactRecoveryExtra(ctx context.Context, machine, session string, remaining int) string {
	recoveryData := h.compactRecoverySource(ctx, ContextParams{MachineID: machine, SessionID: session})
	return assembleCompactRecovery(h.toolLanguage(ctx), "handover:"+session, recoveryData, remaining)
}

// --- Todos, supervision signals, feed, and relay wakeups ---

func (h sessionTreeHost) CreateTodoForNode(ctx context.Context, title, description, fallbackID string) (string, error) {
	if err := h.ensureTodosLoaded(ctx); err != nil {
		return "", err
	}
	t := strings.TrimSpace(title)
	if t == "" {
		t = strings.TrimSpace(fallbackID)
	}
	if t == "" {
		t = "Issue"
	}
	taskType := "task"
	plan := db.TodoEdit{ItemType: &taskType}
	todo, err := h.createPlainTodo(ctx, t, strings.TrimSpace(description), plan, nil)
	if err != nil {
		return "", err
	}
	return todo.ID, nil
}

func (h sessionTreeHost) BindNodeTodo(ctx context.Context, node proto.SessionTreeNode) {
	if node.TodoID == "" {
		return
	}
	if err := h.ensureTodosLoaded(ctx); err != nil {
		return
	}
	if _, ok := h.todoNow(node.TodoID); !ok {
		return
	}
	_ = h.linkTodoAgentWithSourceAllowingDone(ctx, node.TodoID, node.MachineID, node.SessionID, node.Title, node.Workspace.Path, "", "", "manual", "", true)
	h.superviseLinkedTodo(ctx, node.TodoID)
}

func (h sessionTreeHost) UnbindNodeTodo(ctx context.Context, todoID, mid, sid string) {
	if todoID == "" || mid == "" || sid == "" {
		return
	}
	if err := h.ensureTodosLoaded(ctx); err != nil {
		return
	}
	key := [2]string{mid, sid}
	h.todos.writing.Lock()
	if st := h.todoDB(); st != nil {
		_ = st.UnlinkTodoAgent(ctx, todoID, mid, sid)
	}
	now := time.Now().UTC()
	h.todos.mu.Lock()
	if target, ok := h.todos.todos[todoID]; ok {
		for i := range target.Agents {
			if target.Agents[i].MachineID == mid && target.Agents[i].SessionID == sid {
				target.Agents[i].ReleasedAt = &now
				target.Agents[i].DismissedAt = &now
				break
			}
		}
		target.UpdatedAt = now
	}
	if h.todos.activeBySession[key] == todoID {
		delete(h.todos.activeBySession, key)
	}
	h.todos.mu.Unlock()
	h.todos.writing.Unlock()
	h.todosChanged(ctx)
}

func (h sessionTreeHost) SyncTodoFromNodeState(ctx context.Context, node proto.SessionTreeNode) {
	if node.TodoID == "" {
		return
	}
	if err := h.ensureTodosLoaded(ctx); err != nil {
		return
	}
	cur, ok := h.todoNow(node.TodoID)
	if !ok {
		return
	}
	switch node.State {
	case proto.SessionTreeStateCompleted:
		if cur.DoneAt == nil {
			done := true
			_, _ = h.editTodo(ctx, node.TodoID, db.TodoEdit{Done: &done})
		}
	case proto.SessionTreeStateActive:
		if cur.DoneAt != nil {
			done := false
			_, _ = h.editTodo(ctx, node.TodoID, db.TodoEdit{Done: &done})
		}
	}
}

func (h sessionTreeHost) IsTodoActivelySupervised(todoID string) bool {
	t, ok := h.todoNow(todoID)
	return ok && t.DoneAt == nil && t.Supervision != nil && t.Supervision.Supervisor != ""
}

func (h sessionTreeHost) EmitTreeSuperviseSignal(ctx context.Context, child proto.SessionTreeNode, parent sessiontree.NodeKey, ev proto.SessionTreeEvent, reportKind, detail string) {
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
		if p, ok := h.decoratedSession(parent.MachineID, parent.SessionID); ok && p.Assistant {
			h.signal(g)
		} else if t, ok := h.todoNow(child.TodoID); ok {
			lead, _, reachable := h.leaderSupervisor(t)
			if reachable && h.referenceKey(lead.MachineID, lead.SessionID) == parent {
				g.To = leaderRef(parent.MachineID, parent.SessionID)
				h.signal(g)
			}
		}
	} else {
		h.signal(g)
	}
}

func (h sessionTreeHost) AppendReportFeed(ctx context.Context, parentSessionID, ref, kind, text string, evidence []string) error {
	body := reportBody{
		Kind:     kind,
		Text:     text,
		Evidence: evidence,
	}
	_, err := h.appendFeed(ctx, parentSessionID, feedReport, ref, body)
	return err
}

func (h sessionTreeHost) WakeFailureTargets(ctx context.Context, child proto.SessionTreeNode, detail string) {
	var targets []string
	addTarget := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !slices.Contains(targets, id) {
			targets = append(targets, id)
		}
	}
	target, err := h.resolveTargetSession(ctx, deliverySubject{Kind: deliveryReport,
		Source: SessionRef{MachineID: child.MachineID, SessionID: cmp.Or(child.ResumeHandle, child.SessionID)}, Tree: &child}, true)
	if err != nil {
		h.logf("session tree failure route %s: %v", child.EntityRef(), err)
	} else {
		addTarget(target.SessionID)
		for _, extra := range target.ReportTo {
			addTarget(extra)
		}
	}
	if len(targets) == 0 {
		return
	}
	title := cmp.Or(strings.TrimSpace(child.Title), child.SessionID)
	text := fmt.Sprintf("Session tree worker failed (%s, machine=%s session_id=%s): %s",
		title, child.MachineID, cmp.Or(child.ResumeHandle, child.SessionID), detail)
	queuedAny := false
	for _, to := range targets {
		if n, qerr := h.queueRelayDurable(to, relayMsg{
			From:      superviseTool,
			FromTitle: title,
			Tool:      superviseTool,
			Text:      text,
			At:        time.Now().UTC(),
			Urgent:    true,
		}); qerr == nil && n > 0 {
			queuedAny = true
			if home := h.conversationMachine(ctx, to, ""); home != "" {
				h.drainAfter(home, to, 0)
			}
		}
	}
	if queuedAny {
		h.publish(ctx)
	}
}

// --- Thin outward methods on *Service delegating to s.sessionTree() ---

// sessionTree returns the initialized session tree component, lazily constructing one if a test
// built a bare &Service{} struct literal without calling New.
func (s *Service) sessionTree() *sessiontreecomp.Component {
	if c := s.sessionTreeComp.Load(); c != nil {
		return c
	}
	c := sessiontreecomp.New(sessionTreeHost{s})
	if s.sessionTreeComp.CompareAndSwap(nil, c) {
		return c
	}
	return s.sessionTreeComp.Load()
}

func (s *Service) sessionTreeStore() sessiontreecomp.Store { return s.sessionTree().Store() }

func (s *Service) referenceMachine(machine string) string {
	machine = strings.TrimSpace(machine)
	if d := s.physicalDevices(); d != nil && machine != "" {
		return d.Canonical(machine)
	}
	return machine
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

func (s *Service) broadcastSessionTreeChanged(ctx context.Context) {
	s.sessionTree().BroadcastChanged(ctx)
}

func (s *Service) SessionTreeUpsertRoot(ctx context.Context, req proto.SessionTreeRootRequest) (proto.SessionTreeNode, error) {
	return s.sessionTree().UpsertRoot(ctx, req)
}

func (s *Service) SessionTreeSpawnChild(ctx context.Context, req proto.SessionTreeSpawnRequest) (proto.SessionTreeNode, error) {
	return s.sessionTree().SpawnChild(ctx, req)
}

func (s *Service) SessionTreeGet(ctx context.Context, machine, session string) (proto.SessionTreeView, error) {
	return s.sessionTree().Get(ctx, machine, session)
}

func (s *Service) SessionTreeProject(ctx context.Context, opts proto.SessionTreeQuery) (proto.SessionTreeListResponse, error) {
	return s.sessionTree().Project(ctx, opts)
}

func (s *Service) SessionTreeListRoots(ctx context.Context, limit int) ([]proto.SessionTreeView, error) {
	return s.sessionTree().ListRoots(ctx, limit)
}

func (s *Service) SessionTreeListByTodoProjected(ctx context.Context, todoID string) (proto.SessionTreeTodoResponse, error) {
	return s.sessionTree().ListByTodoProjected(ctx, todoID)
}

func (s *Service) SessionTreeUpdateState(ctx context.Context, req proto.SessionTreeStateRequest) (proto.SessionTreeNode, error) {
	return s.sessionTree().UpdateState(ctx, req)
}

func (s *Service) SessionTreeUpdateConfig(ctx context.Context, req proto.SessionTreeConfigRequest) (proto.SessionTreeNode, error) {
	return s.sessionTree().UpdateConfig(ctx, req)
}

func (s *Service) SessionTreeReparent(ctx context.Context, req proto.SessionTreeReparentRequest) (proto.SessionTreeNode, error) {
	return s.sessionTree().Reparent(ctx, req)
}

func (s *Service) SessionTreeCancelSubtree(ctx context.Context, req proto.SessionTreeCancelRequest) (proto.SessionTreeCancelResult, error) {
	return s.sessionTree().CancelSubtree(ctx, req)
}

func (s *Service) SessionTreeResume(ctx context.Context, req proto.SessionTreeResumeRequest) (proto.SessionTreeNode, error) {
	return s.sessionTree().Resume(ctx, req)
}

func (s *Service) SessionTreeCompleteHandover(ctx context.Context, req proto.SessionTreeHandoverRequest) (proto.SessionTreeNode, error) {
	return s.sessionTree().CompleteHandover(ctx, req)
}

func (s *Service) SessionTreeEvents(parentRef, nodeRef proto.EntityRef) []proto.SessionTreeEvent {
	return s.sessionTree().Events(parentRef, nodeRef)
}

func (s *Service) SessionTreePendingBrief(machine, session string) (string, bool) {
	return s.sessionTree().PendingBrief(machine, session)
}

func (s *Service) DrainSessionTreeBriefs(ctx context.Context, machine string, sessions []proto.Session) int {
	return s.sessionTree().DrainBriefs(ctx, machine, sessions)
}

func (s *Service) RunSessionTreeHibernatePass(ctx context.Context, now time.Time) []proto.SessionTreeHibernateDecision {
	return s.sessionTree().RunHibernatePass(ctx, now)
}

func (s *Service) RunSessionTreeRetryPass(ctx context.Context, now time.Time) int {
	return s.sessionTree().RunRetryPass(ctx, now)
}

func (s *Service) RunSessionTreeHandoverPass(ctx context.Context) int {
	return s.sessionTree().RunHandoverPass(ctx)
}

func (s *Service) reconcileSessionTreeHibernations(ctx context.Context) int {
	return s.sessionTree().ReconcileHibernations(ctx)
}

func (s *Service) sessionTreeRuntimeConfig(ctx context.Context) proto.SessionTreeRuntimeConfig {
	return s.sessionTree().RuntimeConfig(ctx)
}

func (s *Service) sessionTreeRuntimeLoop(ctx context.Context) { s.sessionTree().RuntimeLoop(ctx) }

func (s *Service) sessionTreeTurnSettled(ctx context.Context, machine, sid string) {
	s.sessionTree().TurnSettled(ctx, machine, sid)
}

func (s *Service) sessionTreeSessionsChanged(ctx context.Context, d DeviceSessions) {
	s.sessionTree().SessionsChanged(ctx, d)
}

func (s *Service) syncSessionTreeFromTodoDone(ctx context.Context, todoID string, done bool) {
	s.sessionTree().SyncFromTodoDone(ctx, todoID, done)
}

func (s *Service) backfillSessionTreeOnStartup(ctx context.Context) {
	s.sessionTree().BackfillOnStartup(ctx)
}

func (s *Service) registerSessionTreeRows(ctx context.Context, rows []proto.Session) error {
	return s.sessionTree().RegisterRows(ctx, rows)
}

func (s *Service) resolveSessionTreeNode(ctx context.Context, session string, machines ...string) (*proto.SessionTreeNode, error) {
	return s.sessionTree().ResolveNode(ctx, session, machines...)
}

func (s *Service) sessionTreeDevice(ctx context.Context, machine string) (Device, bool) {
	return s.sessionTree().Device(ctx, machine)
}

func (s *Service) sessionTreeLiveSession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	return s.sessionTree().LiveSession(ctx, machine, sid)
}

func (s *Service) sessionTreeResumeLauncher(ctx context.Context, machine, handle string) (string, error) {
	return s.sessionTree().ResumeLauncher(ctx, machine, handle)
}

func (s *Service) prepareRegularTreeResume(ctx context.Context, machine, id string, params map[string]any) error {
	return s.sessionTree().PrepareRegularResume(ctx, machine, id, params)
}

func (s *Service) recordSessionTreeEvent(ctx context.Context, ev proto.SessionTreeEvent) proto.SessionTreeEvent {
	return s.sessionTree().RecordEvent(ctx, ev)
}

func (s *Service) referenceKey(machine, session string) sessiontree.NodeKey {
	return s.sessionTree().ReferenceKey(machine, session)
}

func (s *Service) sessionReferenceRules(ctx context.Context, machine, session string) (sessiontreecomp.ReferenceRules, error) {
	return s.sessionTree().ReferenceRules(ctx, machine, session)
}

func (s *Service) toolSessionReferenceRules(ctx context.Context) (sessiontreecomp.ReferenceRules, error) {
	return s.sessionTree().ToolReferenceRules(ctx)
}

func (s *Service) referenceError(ctx context.Context, decision sessiontree.ReferenceDecision) error {
	return s.sessionTree().ReferenceError(ctx, decision)
}

func (s *Service) checkSessionReference(ctx context.Context, fromMachine, fromSession, toMachine, toSession string, action sessiontree.ReferenceAction) error {
	return s.sessionTree().CheckReference(ctx, fromMachine, fromSession, toMachine, toSession, action)
}

func (s *Service) checkToolSessionReference(ctx context.Context, toMachine, toSession string, action sessiontree.ReferenceAction) error {
	return s.sessionTree().CheckToolReference(ctx, toMachine, toSession, action)
}

func (s *Service) checkTreeReportParent(ctx context.Context, from, to sessiontree.NodeKey) error {
	return s.sessionTree().CheckTreeReportParent(ctx, from, to)
}

func (s *Service) requireUngovernedSession(ctx context.Context, machine, session string, decision sessiontree.ReferenceDecision) error {
	return s.sessionTree().RequireUngoverned(ctx, machine, session, decision)
}

func (s *Service) leadsProjectNode(ctx context.Context, caller sessiontree.NodeKey, node proto.SessionTreeNode) bool {
	return s.sessionTree().LeadsProjectNode(ctx, caller, node)
}

func (s *Service) recordUserSessionMentions(ctx context.Context, p assistantwire.SessionMentionSubmission) error {
	return s.sessionTree().RecordUserMentions(ctx, p)
}

func (s *Service) toolTreeSpawn(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	return s.sessionTree().ToolTreeSpawn(ctx, machine, session, args)
}

func (s *Service) toolTreeReport(ctx context.Context, machine, session string, args json.RawMessage, now time.Time) (string, error) {
	return s.sessionTree().ToolTreeReport(ctx, machine, session, args, now)
}

func (s *Service) toolTreeAllowSiblings(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	return s.sessionTree().ToolTreeAllowSiblings(ctx, machine, session, args)
}

// Root-local helpers bridging conversation relays and A2A quoted-session reads to reference governance.

func (s *Service) checkConversationRelayReference(ctx context.Context, machine, to string, message relayMsg) error {
	if message.Tool != "conversation_send" {
		return nil
	}
	fromMachine := message.FromMachine
	if fromMachine == "" {
		fromMachine = s.settings(ctx).MachineID
	}
	return s.checkSessionReference(ctx, fromMachine, message.From, machine, to, sessiontree.ReferenceMessage)
}

func (s *Service) userQuotedSession(ctx context.Context, cfg assistantwire.A2AConfig, machine, session string, rejectAssistant bool) (proto.Session, error) {
	if err := s.conversationAvailable(ctx, machine, session); err != nil {
		return proto.Session{}, err
	}
	_, guest, err := s.guestOf(ctx, machine, session)
	if err != nil || guest || !s.a2aMachineAllowed(ctx, cfg, machine) {
		return proto.Session{}, s.referenceError(ctx, sessiontree.ReferenceHidden)
	}
	row, found := s.session(ctx, machine, session)
	if !found {
		// History can still serve the transcript after the runtime row has gone away.
		row = proto.Session{MachineID: machine, SessionID: session}
	}
	if rejectAssistant && row.Assistant {
		return proto.Session{}, errA2AReadAssistant
	}
	return row, nil
}
