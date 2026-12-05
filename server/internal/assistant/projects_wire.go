package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/agentevent"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// projectsHost adapts *Service to projects.Host, embedding *Service for platform.Base.
type projectsHost struct{ *Service }

var _ projects.Host = projectsHost{}

func settingsViewOf(cfg Settings) projects.SettingsView {
	return projects.NewSettingsView(
		cfg.MachineID,
		cfg.MainMachineID,
		cfg.mainRouteMachine(),
		cfg.Main,
		cfg.BackgroundSupervisor,
		cfg.Leaders,
	)
}

func (h projectsHost) HasHub() bool { return h.hub != nil }

func (h projectsHost) RunningContext() (context.Context, bool) {
	if p := h.running.Load(); p != nil {
		return *p, true
	}
	return nil, false
}

// --- Session tree ---

func (h projectsHost) FallbackTree() projects.FallbackTree {
	return sessionTreeFallback{b: &h.sessionTree}
}

func (h projectsHost) FallbackSessionTreeNodes() ([]proto.SessionTreeNode, bool) {
	tree, ok := h.sessionTreeStore().(*sessionTreeBook)
	if !ok {
		return nil, false
	}
	tree.mu.Lock()
	defer tree.mu.Unlock()
	return slices.Collect(maps.Values(tree.nodes)), true
}

func (h projectsHost) SessionTreeStore() projects.SessionTreeStore { return h.sessionTreeStore() }

func (h projectsHost) WithSessionTreeLifecycle(fn func() error) error {
	h.sessionTreeRT.lifecycle.Lock()
	defer h.sessionTreeRT.lifecycle.Unlock()
	return fn()
}

func (h projectsHost) BroadcastSessionTreeChanged(ctx context.Context) {
	h.broadcastSessionTreeChanged(ctx)
}

func (h projectsHost) RegisterSessionTreeRows(ctx context.Context, rows []proto.Session) error {
	return h.registerSessionTreeRows(ctx, rows)
}

func (h projectsHost) ResolveSessionTreeNode(ctx context.Context, session string, machines ...string) (*proto.SessionTreeNode, error) {
	return h.resolveSessionTreeNode(ctx, session, machines...)
}

func (h projectsHost) SessionTreeResume(ctx context.Context, req proto.SessionTreeResumeRequest) (proto.SessionTreeNode, error) {
	return h.Service.SessionTreeResume(ctx, req)
}

func (h projectsHost) SessionTreeRuntimeConfig(ctx context.Context) proto.SessionTreeRuntimeConfig {
	return h.sessionTreeRuntimeConfig(ctx)
}

func (h projectsHost) SessionTreeDevice(ctx context.Context, machine string) (assistantwire.Device, bool) {
	return h.sessionTreeDevice(ctx, machine)
}

func (h projectsHost) SessionTreeLiveSession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	return h.sessionTreeLiveSession(ctx, machine, sid)
}

func (h projectsHost) SyncSessionTreeFoldLink(node proto.SessionTreeNode) {
	h.syncSessionTreeFoldLink(node)
}

func (h projectsHost) RecordSessionTreeEvent(ctx context.Context, ev proto.SessionTreeEvent) proto.SessionTreeEvent {
	return h.recordSessionTreeEvent(ctx, ev)
}

func (h projectsHost) CheckToolSessionReference(ctx context.Context, toMachine, toSession string, action sessiontree.ReferenceAction) error {
	return h.checkToolSessionReference(ctx, toMachine, toSession, action)
}

func (h projectsHost) CheckTreeReportParent(ctx context.Context, from, to sessiontree.NodeKey) error {
	return h.checkTreeReportParent(ctx, from, to)
}

func (h projectsHost) ReferenceKey(machine, session string) sessiontree.NodeKey {
	return h.referenceKey(machine, session)
}

func (h projectsHost) LeadsProjectNode(ctx context.Context, caller sessiontree.NodeKey, node proto.SessionTreeNode) bool {
	return h.leadsProjectNode(ctx, caller, node)
}

func (h projectsHost) RecordUserSessionMentions(ctx context.Context, p assistantwire.SessionMentionSubmission) error {
	return h.recordUserSessionMentions(ctx, p)
}

// --- Settings, machines, fleet, and conversations ---

func (h projectsHost) Settings(ctx context.Context) projects.SettingsView {
	return settingsViewOf(h.settings(ctx))
}

func (h projectsHost) SettingsLastGood(ctx context.Context) (projects.SettingsView, error) {
	cfg, loaded := h.settingsLastGood(ctx)
	if !loaded {
		return settingsViewOf(cfg), errAssistantSettingsUnread
	}
	return settingsViewOf(cfg), nil
}

func (h projectsHost) SettingsChanged(ctx context.Context) { h.settingsChanged(ctx) }
func (h projectsHost) SnapshotStale()                      { h.snapshotStale() }
func (h projectsHost) Canonical(machine string) string     { return h.canonical(machine) }
func (h projectsHost) PhysicalSameMachine(a, b string) bool {
	return h.physicalSameMachine(a, b)
}
func (h projectsHost) ResolvePhysicalMachine(machine string) (string, []string) {
	return h.resolvePhysicalMachine(machine)
}
func (h projectsHost) MachineName(id string) string { return h.machineName(id) }

func (h projectsHost) HiddenAgentHome(ctx context.Context, machine string) string {
	if h.agentDirs == nil {
		return ""
	}
	_, home, _ := h.agentDirs.HiddenAgentDirs(ctx, machine)
	return home
}

func (h projectsHost) ExcludedByContextDirFilter(ctx context.Context, machine string, sess proto.Session) bool {
	return h.excludedByContextDirFilter(ctx, machine, sess)
}

func (h projectsHost) ExcludedByContextDirFilterOn(ctx context.Context, machine, hintHome, hintHomeReal string, sess proto.Session) bool {
	return h.excludedByContextDirFilterOn(ctx, machine, hintHome, hintHomeReal, sess)
}

func (h projectsHost) FleetShownSessions() map[string][]proto.Session {
	h.fleet.shownMu.Lock()
	defer h.fleet.shownMu.Unlock()
	return maps.Clone(h.fleet.shown)
}

func (h projectsHost) FleetMachines() []projects.FleetMachineView {
	list := h.fleetMachines()
	out := make([]projects.FleetMachineView, len(list))
	for i, m := range list {
		out[i] = projects.NewFleetMachineView(m.ID, m.Home, m.HomeReal)
	}
	return out
}

func (h projectsHost) FleetMachine(id string) (projects.FleetMachineView, bool) {
	m, ok := h.fleetMachine(id)
	if !ok {
		return projects.FleetMachineView{}, false
	}
	return projects.NewFleetMachineView(m.ID, m.Home, m.HomeReal), true
}

func (h projectsHost) IsFleetAssistantSession(machine string, sess proto.Session) bool {
	fm, ok := h.fleetMachine(machine)
	return ok && fm.isAssistant(sess)
}

func (h projectsHost) NodeSession(machine, id string) (proto.Session, bool) {
	return h.nodeSession(machine, id)
}

func (h projectsHost) NodeSessions(machine string) []proto.Session {
	return h.nodeSessions(machine)
}

func (h projectsHost) DecoratedSession(machine, sid string) (proto.Session, bool) {
	return h.decoratedSession(machine, sid)
}

func (h projectsHost) SessionsMuted(ctx context.Context, machine string) ([]proto.Session, map[string]bool, error) {
	return h.sessionsMuted(ctx, machine)
}

func (h projectsHost) FirstMessage(ctx context.Context, machine, id string) (string, bool) {
	return h.firstMessage(ctx, machine, id)
}

func (h projectsHost) ConversationTitles() map[string]string {
	titles, _ := h.conversationTitles()
	out := make(map[string]string, len(titles))
	for id, t := range titles {
		out[id] = t.title
	}
	return out
}

// --- Execution pools, models, and KB ---

func (h projectsHost) EffectiveExecutionPools(ctx context.Context) []proto.ExecutionPoolConfig {
	return h.effectiveExecutionPools(ctx)
}

func (h projectsHost) LookupEffectivePool(ctx context.Context, idOrAlias string) (proto.ExecutionPoolConfig, bool) {
	return h.lookupEffectivePool(ctx, idOrAlias)
}

func (h projectsHost) ResolveProjectPlacement(ctx context.Context, projectOrPath string) (*proto.ProjectRoute, []string) {
	return h.resolveProjectPlacement(ctx, projectOrPath)
}

func (h projectsHost) ResolveModel(ctx context.Context, id string) (assistantwire.ModelBinding, error) {
	return h.resolveModel(ctx, id)
}

func (h projectsHost) ModelUsable(ctx context.Context, b assistantwire.ModelBinding) bool {
	return h.modelUsable(ctx, b)
}

func (h projectsHost) APIPoolClient(ctx context.Context, poolID, purpose, operation string) (*ai.Client, ai.Config, string, bool) {
	return h.apiPoolClient(ctx, poolID, purpose, operation)
}

func (h projectsHost) PurposeModelFor(id, operation string) *ai.Client {
	return h.purposeModelFor(id, operation)
}

func (h projectsHost) KBGet(ctx context.Context) (*kb.Engine, error) {
	return h.kbGet(ctx)
}

// --- Leaders, directions, and legacy filings ---

func (h projectsHost) DirectionSnapshot(ctx context.Context, id string) (projects.DirectionView, bool, error) {
	d, exists, loaded := h.directionSnapshot(ctx, id)
	if !loaded {
		return projects.DirectionView{}, false, errDirectionUnavailable
	}
	return projects.NewDirectionView(d.Name, d.MachineID, d.Outside != nil), exists, nil
}

func (h projectsHost) UniqueProjectLeaders(ctx context.Context, active map[string]bool) map[string]string {
	out := map[string]string{}
	h.directions.mu.Lock()
	defer h.directions.mu.Unlock()
	if !h.directionsLocked(ctx) {
		return out
	}
	counts := map[string]int{}
	byProject := map[string]string{}
	for id, d := range h.directions.m {
		if !active[id] || d == nil || d.Project == "" {
			continue
		}
		counts[d.Project]++
		byProject[d.Project] = id
	}
	for slug, lead := range byProject {
		if counts[slug] == 1 {
			out[slug] = lead
		}
	}
	return out
}

func (h projectsHost) LeaderDirections(ctx context.Context, ids []string) map[string]projects.LeaderDirectionView {
	titles, _ := h.conversationTitles()
	pnames, pok := h.projectNames(ctx)
	h.directions.mu.Lock()
	defer h.directions.mu.Unlock()
	loaded := h.directionsLocked(ctx)
	out := make(map[string]projects.LeaderDirectionView, len(ids))
	for _, id := range ids {
		var d *direction
		if loaded {
			d = h.directions.m[id]
		}
		name := directionName(nil, titles[id].title, "")
		if d != nil {
			out[id] = projects.NewLeaderDirectionView(
				nameOf(d, titles[id].title, pnames, pok),
				d.MachineID,
				d.Project,
				d.Notes,
				d.EndedAt != nil,
				true,
			)
		} else {
			out[id] = projects.NewLeaderDirectionView(name, "", "", "", false, false)
		}
	}
	return out
}

func (h projectsHost) RegisterLeaderWithStore(ctx context.Context, id, dropOld, name, machine string,
	persist func(ctx context.Context, st platform.Store, values map[string]any) error,
) error {
	save := func(ctx context.Context, st Store, cfg Settings) error {
		b := &h.directions
		b.mu.Lock()
		defer b.mu.Unlock()
		if !h.directionsLocked(ctx) {
			return errDirectionUnavailable
		}
		next := maps.Clone(b.m)
		if next[id] == nil {
			next[id] = newRoutingDirection(name, machine, time.Now().UTC())
		}
		values := map[string]any{settingsKey: cfg, directionsKey: next}
		err := persist(ctx, st, values)
		if err == nil {
			b.m = next
		}
		return err
	}
	withoutStore := h.store() == nil
	mutate := func(cfg *Settings) error {
		if dropOld != "" {
			cfg.Leaders = slices.DeleteFunc(slices.Clone(cfg.Leaders), func(cur string) bool { return cur == dropOld })
		}
		if !slices.Contains(cfg.Leaders, id) {
			cfg.Leaders = append(slices.Clone(cfg.Leaders), id)
		}
		if withoutStore {
			return save(ctx, nil, *cfg)
		}
		return nil
	}
	writer := save
	if withoutStore {
		writer = nil
	}
	_, err := h.updateSettingsSave(ctx, mutate, writer)
	return err
}

func (h projectsHost) DirectionSessionFilings(ctx context.Context) (map[[2]string]projects.DirectionFilingView, error) {
	records, err := h.directionSessionRecords(ctx)
	if err != nil {
		return nil, err
	}
	entries := h.directionEntries(records)
	out := make(map[[2]string]projects.DirectionFilingView, len(entries))
	for k, e := range entries {
		out[k] = projects.NewDirectionFilingView(e.Direction, e.live())
	}
	return out, nil
}

func (h projectsHost) WithLegacyDirectionFilingsLock(fn func() error) error {
	h.directionFilings.mu.Lock()
	defer h.directionFilings.mu.Unlock()
	return fn()
}

func (h projectsHost) ReadLegacyDirectionFilings(ctx context.Context) (map[string]projects.LegacyDirectionFiling, error) {
	st := h.store()
	if st == nil {
		return nil, nil
	}
	var legacy map[string]*directionFiling
	if _, err := st.Setting(ctx, directionSessionsKey, &legacy); err != nil {
		return nil, err
	}
	records := directionRecordsOf(legacy)
	out := make(map[string]projects.LegacyDirectionFiling, len(records))
	for key, r := range records {
		out[key] = projects.NewLegacyDirectionFiling(
			key,
			r.Direction,
			r.At,
			(directionEntry{directionFiling: r}).changedAt(),
			r.live(),
		)
	}
	return out, nil
}

func (h projectsHost) DirectionOriginRecords(ctx context.Context) (map[string]projects.OriginRecord, error) {
	records, err := h.directionOriginRecords(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]projects.OriginRecord, len(records))
	for sid, rec := range records {
		out[sid] = projects.NewOriginRecord(
			rec.Origin,
			rec.MachineID,
			rec.Ref,
			rec.Origin == OriginTask,
			rec.Origin == OriginInbox || rec.Origin == OriginSpawned || rec.Origin == OriginExtension || rec.Origin == OriginLarkAgent,
			rec.Origin == OriginSpawned,
		)
	}
	return out, nil
}

func (h projectsHost) SessionInboxOrigin(ctx context.Context, machine, session string, aliases []string) (string, error) {
	h.origins.mu.Lock()
	defer h.origins.mu.Unlock()
	if !h.originsLocked(ctx) {
		return "", errors.New("conversation origins could not be read")
	}
	if origin := h.origins.m[session]; origin != nil && origin.Origin == OriginInbox &&
		(origin.MachineID == "" || origin.MachineID == machine || slices.Contains(aliases, origin.MachineID)) {
		return origin.Ref, nil
	}
	return "", nil
}

func (h projectsHost) DirectionsSoon() { h.directionsSoon() }

func (h projectsHost) LeaderNames(ctx context.Context, ids []string) map[string]string {
	return h.leaderNames(ctx, ids)
}

func (h projectsHost) LeaderPoolMachine(ctx context.Context, settings assistantwire.LeaderSettings) string {
	return h.leaderPoolMachine(ctx, settings)
}

func (h projectsHost) LeaderSessionBacked(ctx context.Context, machine, handle string) bool {
	return h.leaderSessionBacked(ctx, machine, handle)
}

func (h projectsHost) LeaderSessionGone(ctx context.Context, machine, sid string) bool {
	return h.leaderSessionGone(ctx, machine, sid)
}

func (h projectsHost) ConfirmLeaderStart(ctx context.Context, machine, sid string) error {
	return h.confirmLeaderStart(ctx, machine, sid)
}

func (h projectsHost) StartLeaderConversation(ctx context.Context, lead string, settings assistantwire.LeaderSettings, machine, cwd, startID, resumeID, text string) (proto.Session, any, error) {
	sess, pin, err := h.startLeaderConversation(ctx, lead, settings, machine, cwd, startID, resumeID, text)
	return sess, pin, err
}

func (h projectsHost) RecordLeaderSession(ctx context.Context, id string, sess proto.Session, pin any) error {
	typed, _ := pin.(*leaderLaunchPin)
	return h.recordLeaderSession(ctx, id, sess, typed)
}

func (h projectsHost) MakeDirection(ctx context.Context, id, project, newProject, title string) (any, string, string, error) {
	v, err := h.makeDirection(ctx, id, project, newProject, title)
	if err != nil || v == nil {
		return nil, "", "", err
	}
	return v, v.Name, v.Title, nil
}

func (h projectsHost) SetCurrentDirectionNotes(ctx context.Context, id, notes string) error {
	_, _, err := h.setCurrentDirectionNotes(ctx, id, notes, nil)
	return err
}

func (h projectsHost) SetDirectionName(ctx context.Context, id, name string) error {
	return h.setDirectionName(ctx, id, name, directionByUser)
}

func (h projectsHost) SaveLeaderSettings(ctx context.Context, id string, settings *assistantwire.LeaderSettings) error {
	return h.saveLeaderSettings(ctx, id, settings)
}

func (h projectsHost) UnpinDirection(ctx context.Context, id string) (bool, error) {
	return h.unpinDirection(ctx, id)
}

func (h projectsHost) HandBackSupervision(ctx context.Context, id, target string) int {
	return h.handBackSupervision(ctx, id, target)
}

func (h projectsHost) UnsortedLeader(ctx context.Context) (*assistantwire.ProjectManager, *assistantwire.LeaderSettings, error) {
	return h.unsortedLeader(ctx)
}

func (h projectsHost) UpdateUnsortedLeader(w http.ResponseWriter, r *http.Request, settings *assistantwire.LeaderSettings) {
	h.updateUnsortedLeader(w, r, settings)
}

func (h projectsHost) OpenUnsortedLeader(w http.ResponseWriter, r *http.Request) {
	h.openUnsortedLeader(w, r)
}

func (h projectsHost) NewLeaderStartFailedErr(machine, session string) error {
	return leaderStartFailedErr{Machine: machine, Session: session}
}

func (h projectsHost) ClassifyLeaderOpenError(err error) (int, assistantwire.ProjectManagerState, error, bool) {
	var unavailable leaderUnavailableErr
	var failed leaderStartFailedErr
	switch {
	case errors.Is(err, apierr.ErrOffline):
		return http.StatusServiceUnavailable, assistantwire.ProjectManagerOffline, i18n.Err("assistant-todos.machine_offline"), true
	case errors.As(err, &unavailable):
		return http.StatusConflict, assistantwire.ProjectManagerNeedsDevice,
			i18n.Err("project.manager_launcher_unavailable", i18n.Args{"launcher": unavailable.Launcher, "machine": h.machineName(unavailable.Machine)}), true
	case errors.As(err, &failed):
		return http.StatusServiceUnavailable, assistantwire.ProjectManagerNotStarted,
			i18n.Err("project.manager_start_failed", i18n.Args{"machine": h.machineName(failed.Machine)}), true
	default:
		return 0, "", nil, false
	}
}

func (h projectsHost) StartTimeout() time.Duration       { return agentStartTimeout }
func (h projectsHost) StartResultUnknown(err error) bool { return startResultUnknown(err) }
func (h projectsHost) SendUnknown(err error) bool        { return sendUnknown(err) }

// --- Todos, tasks, inbox, and delivery ---

func (h projectsHost) TodosLoaded() bool { return h.todosLoaded() }

func (h projectsHost) ProjectSessionTodos(ctx context.Context, candidates map[[2]string][]string) (map[sessiontree.NodeKey]string, error) {
	out := make(map[sessiontree.NodeKey]string)
	if store, ok := h.store().(interface {
		ProjectSessionTodos(context.Context, map[[2]string][]string) (map[[2]string]string, error)
	}); ok {
		keys := slices.Collect(maps.Keys(candidates))
		for batch := range slices.Chunk(keys, 512) {
			query := make(map[[2]string][]string, len(batch))
			for _, id := range batch {
				query[id] = candidates[id]
			}
			rows, err := store.ProjectSessionTodos(ctx, query)
			if err != nil {
				return nil, err
			}
			for key, todo := range rows {
				out[sessiontree.NodeKey{MachineID: key[0], SessionID: key[1]}] = todo
			}
		}
		return out, nil
	}
	if _, err := h.loadTodoInventory(ctx); err != nil {
		return nil, err
	}
	h.todos.mu.RLock()
	defer h.todos.mu.RUnlock()
	for key, aliases := range candidates {
		for _, machine := range aliases {
			id := h.todos.activeBySession[[2]string{machine, key[1]}]
			if todo := h.todos.todos[id]; todo != nil && todo.DoneAt == nil {
				out[sessiontree.NodeKey{MachineID: key[0], SessionID: key[1]}] = id
				break
			}
		}
	}
	return out, nil
}

func (h projectsHost) ProjectInboxTodo(ctx context.Context, itemID, connectorURL string) (string, error) {
	if st, ok := h.store().(interface {
		ProjectInboxTodo(context.Context, string, string) (string, error)
	}); ok {
		return st.ProjectInboxTodo(ctx, itemID, connectorURL)
	}
	if _, err := h.loadTodoInventory(ctx); err != nil {
		return "", err
	}
	h.todos.mu.RLock()
	defer h.todos.mu.RUnlock()
	var first string
	for id, t := range h.todos.todos {
		if t.InboxItem == itemID && (first == "" || id < first) {
			first = id
		}
	}
	return first, nil
}

func (h projectsHost) TodoSummary(ctx context.Context, id string, preferDB bool) (projects.TodoView, bool, error) {
	if preferDB {
		if st := h.todoDB(); st != nil {
			todo, err := st.GetTodo(ctx, id)
			if errors.Is(err, db.ErrTodoNotFound) {
				return projects.TodoView{}, false, nil
			}
			if err != nil {
				return projects.TodoView{}, false, err
			}
			return projects.NewTodoView(todo.ID, todo.Title, todo.Notes, todo.InboxItem, todo.UpdatedAt), true, nil
		}
	}
	todo, ok := h.todoNow(id)
	if !ok {
		return projects.TodoView{}, false, nil
	}
	return projects.NewTodoView(todo.ID, todo.Title, todo.Notes, todo.InboxItem, todo.UpdatedAt), true, nil
}

func (h projectsHost) MemoryTodoTexts() map[string][2]string {
	h.todos.mu.RLock()
	defer h.todos.mu.RUnlock()
	out := make(map[string][2]string, len(h.todos.todos))
	for id, todo := range h.todos.todos {
		out[id] = [2]string{todo.Title, todo.Notes}
	}
	return out
}

func (h projectsHost) OpenSupervisedSessionTodo(ctx context.Context, machine, sid string) (string, string, bool) {
	if !h.todosLoaded() {
		return "", "", false
	}
	t, found := h.todoOfSession(ctx, machine, sid)
	if !found || t.Supervision == nil {
		return "", "", false
	}
	switch t.Supervision.state(t) {
	case reviewAccepted, reviewCancelled:
		return "", "", false
	default:
		return t.ID, h.effectiveSupervisor(ctx, h.settings(ctx), t), true
	}
}

func (h projectsHost) TaskLinkStore() (db.TaskLinkStore, bool) { return h.taskLinkStore() }

func (h projectsHost) RoutedTasks(ctx context.Context) []projects.TaskView {
	tasks := h.tasksView(ctx, nil)
	out := make([]projects.TaskView, len(tasks))
	for i, t := range tasks {
		var sched string
		switch t.Repeat {
		case repeatDaily:
			if t.Time != "" {
				sched = "daily " + t.Time
			} else {
				sched = "daily"
			}
		case repeatInterval:
			if t.EveryMinutes > 0 {
				sched = fmt.Sprintf("every %dm", t.EveryMinutes)
			} else {
				sched = "interval"
			}
		case repeatCron:
			sched = cmp.Or(t.CronText, t.Cron, "cron")
		default:
			sched = "once"
		}
		out[i] = projects.NewTaskView(
			t.ID,
			t.label(),
			t.MachineID,
			t.ExecutionMachineID,
			t.SessionID,
			t.RunSessionID,
			t.LastSessionID,
			t.Cwd,
			sched,
			t.Enabled,
			t.LastStatus,
			t.LastRun,
		)
	}
	return out
}

func (h projectsHost) ProjectInboxIDs() []string { return h.projectInboxIDs() }

func (h projectsHost) ProjectInboxItem(ctx context.Context, id string) (*projects.InboxItemView, error) {
	item, err := h.projectInboxItem(ctx, id)
	if err != nil || item == nil {
		return nil, err
	}
	var mailFromEmail, conversationID, connectorThread, connectorURL, parentKind, parentID string
	if item.Mail != nil {
		mailFromEmail = item.Mail.From.Email
	}
	if ref := conversationOf(item); ref != nil {
		conversationID = ref.ID
	}
	if item.Connector != nil {
		connectorThread = item.Connector.Thread
		connectorURL = item.Connector.URL
	}
	if item.Parent != nil {
		parentKind = item.Parent.Kind
		parentID = item.Parent.ID
	}
	return projects.NewInboxItemView(
		item.ID,
		item.Title,
		item.Summary,
		item.Source,
		item.Sender,
		item.Preview,
		mailFromEmail,
		conversationID,
		connectorThread,
		connectorURL,
		item.ExternalPath,
		item.UpdatedAt,
		parentKind,
		parentID,
	), nil
}

func (h projectsHost) ResolveReportTarget(ctx context.Context, child proto.SessionTreeNode, wake bool) (projects.ReportTargetView, error) {
	target, err := h.resolveTargetSession(ctx, deliverySubject{
		Kind:   deliveryReport,
		Source: SessionRef{MachineID: child.MachineID, SessionID: child.SessionID},
		Tree:   &child,
	}, wake)
	if err != nil {
		return projects.ReportTargetView{}, err
	}
	return projects.NewReportTargetView(target.MachineID, target.SessionID, target.Routed, target.Project), nil
}

func (h projectsHost) DeliverChildReportEvent(ctx context.Context, parent sessiontree.NodeKey, child proto.SessionTreeNode, eventKind proto.SessionTreeEventKind, eventKey, text string) (bool, error) {
	_, durable := h.agentEventStore()
	if !durable {
		return false, nil
	}
	idemKey := eventKey
	if eventKind == proto.SessionTreeEventReport {
		idemKey = projectChildReportIdemKey(eventKey, child.MachineID, child.SessionID)
	}
	_, err := h.deliverAgentEvent(ctx, agentEvent{
		Machine: parent.MachineID, Session: parent.SessionID, Source: agentevent.SourceChildReport,
		Key: idemKey, Body: text,
	})
	return true, err
}

func (h projectsHost) SendAgentEventText(ctx context.Context, machine, session, onceID, text string) error {
	return h.sendAgentEventText(ctx, machine, session, onceID, text)
}

func (h projectsHost) RecheckRoutedQuestions(ctx context.Context, now time.Time) {
	h.recheckRoutedQuestions(ctx, now)
}

// --- FallbackTree adapter over *sessionTreeBook ---

type sessionTreeFallback struct{ b *sessionTreeBook }

func (f sessionTreeFallback) WithLock(fn func(tx projects.FallbackTreeTx) error) error {
	f.b.mu.Lock()
	defer f.b.mu.Unlock()
	return fn(sessionTreeFallbackTx{b: f.b})
}

type sessionTreeFallbackTx struct{ b *sessionTreeBook }

func (x sessionTreeFallbackTx) Nodes() map[sessiontree.NodeKey]proto.SessionTreeNode {
	return x.b.nodes
}

func (x sessionTreeFallbackTx) SetNodes(nodes map[sessiontree.NodeKey]proto.SessionTreeNode) {
	x.b.nodes = nodes
}

func (x sessionTreeFallbackTx) SetProjectRoot(root sessiontree.NodeKey) {
	x.b.projectRoot = root
}

func (x sessionTreeFallbackTx) Ensure() { x.b.ensureLocked() }

func (x sessionTreeFallbackTx) RegisterFilingNode(key sessiontree.NodeKey, dormant bool) proto.SessionTreeNode {
	if n, ok := x.b.nodes[key]; ok {
		return n
	}
	pol := sessiontree.DefaultRootPolicy()
	pol.AllowWrite = false
	node, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{
		MachineID: key.MachineID, SessionID: key.SessionID, Policy: &pol,
	}, time.Now())
	node.Hibernated = dormant
	x.b.nodes[key] = node
	return node
}

func (x sessionTreeFallbackTx) Reparent(key, parent sessiontree.NodeKey) (proto.SessionTreeNode, error) {
	return x.b.reparentLocked(key, parent)
}

func (x sessionTreeFallbackTx) NodeByHandle(machine, handle string) *proto.SessionTreeNode {
	return x.b.nodeByHandleLocked(machine, handle)
}

func (x sessionTreeFallbackTx) Below(key, parent sessiontree.NodeKey) bool {
	for key.SessionID != "" {
		n := x.b.nodes[key]
		key = sessiontree.NodeKey{MachineID: n.ParentMachineID, SessionID: n.ParentSessionID}
		if key == parent {
			return true
		}
	}
	return false
}

func (x sessionTreeFallbackTx) AppendEvent(ev proto.SessionTreeEvent) {
	x.b.events = append(x.b.events, ev)
}

func (x sessionTreeFallbackTx) FailPendingLaunches(key sessiontree.NodeKey) {
	for id, op := range x.b.launches {
		if op.MachineID.String() == key.MachineID && op.SessionID.String() == key.SessionID &&
			(op.Phase == assistantwire.SessionTreeLaunchReserved || op.Phase == assistantwire.SessionTreeLaunchDispatched) {
			op.Phase = assistantwire.SessionTreeLaunchFailed
			x.b.launches[id] = op
		}
	}
}

func (x sessionTreeFallbackTx) NewStaged(nodes map[sessiontree.NodeKey]proto.SessionTreeNode) projects.FallbackTree {
	return sessionTreeFallback{b: &sessionTreeBook{nodes: nodes}}
}

// --- Thin outward methods on *Service delegating to s.projects() ---

// projects returns the initialized projects component, lazily constructing one if a test
// built a bare &Service{} struct literal without calling New.
func (s *Service) projects() *projects.Component {
	if c := s.projectsComp.Load(); c != nil {
		return c
	}
	c := projects.New(projectsHost{s})
	if s.projectsComp.CompareAndSwap(nil, c) {
		return c
	}
	return s.projectsComp.Load()
}

func (s *Service) projectStore() projects.ProjectStore { return s.projects().Store() }

func (s *Service) sessionRoutingConfig(ctx context.Context) projects.SessionRoutingConfig {
	return s.projects().RoutingConfig(ctx)
}

func (s *Service) ResolveSessionRoute(ctx context.Context, machine string, sess proto.Session) projects.SessionRouteResolution {
	return s.projects().ResolveSessionRoute(ctx, machine, sess)
}

func (s *Service) SetSessionRoutingConfig(ctx context.Context, in projects.SessionRoutingConfig) (projects.SessionRoutingConfig, error) {
	return s.projects().SetSessionRoutingConfig(ctx, in)
}

func (s *Service) resolveSessionRouteWith(ctx context.Context, snap *projects.SessionRoutingSnapshot, machine, hintHome, hintHomeReal string, sess proto.Session) projects.SessionRouteResolution {
	return s.projects().ResolveSessionRouteWith(ctx, snap, machine, hintHome, hintHomeReal, sess)
}

func (s *Service) newSessionRoutingSnapshot(ctx context.Context) *projects.SessionRoutingSnapshot {
	return s.projects().NewSessionRoutingSnapshot(ctx)
}

func (s *Service) sessionRoutingInventory(ctx context.Context, snap *projects.SessionRoutingSnapshot, devices []Device) []projects.RoutingDeviceSessions {
	return s.projects().SessionRoutingInventory(ctx, snap, devices)
}

func (s *Service) invalidateSessionRouting() { s.projects().InvalidateSessionRouting() }

func (s *Service) routedPoolForWork(ctx context.Context, machine, cwd, explicitPool string) string {
	return s.projects().RoutedPoolForWork(ctx, machine, cwd, explicitPool)
}

func (s *Service) scheduleSessionRoutingTriage(machine string, sess proto.Session) {
	s.projects().ScheduleSessionRoutingTriage(machine, sess)
}

func (s *Service) initializeProjectTree(ctx context.Context) error {
	return s.projects().InitializeProjectTree(ctx)
}

func (s *Service) activateProject(ctx context.Context, p assistantwire.ProjectRecord) (proto.SessionTreeNode, error) {
	return s.projects().ActivateProject(ctx, p)
}

func (s *Service) deliverProjectReport(ctx context.Context, child proto.SessionTreeNode, ev proto.SessionTreeEvent, text string) bool {
	return s.projects().DeliverProjectReport(ctx, child, ev, text)
}

func (s *Service) effectiveProject(ctx context.Context, store projects.ProjectStore, subject db.ProjectSubject, own assistantwire.ProjectAssignment) (*assistantwire.ProjectEffective, error) {
	return s.projects().EffectiveProject(ctx, store, subject, own)
}

func (s *Service) importProjects(ctx context.Context) error {
	return s.projects().ImportProjects(ctx)
}

func (s *Service) projectEventRuntime(ctx context.Context, machine, session string) (string, string, error) {
	return s.projects().ProjectEventRuntime(ctx, machine, session)
}

func (s *Service) projectLiveSessions(sessions []proto.Session, complete bool) []proto.Session {
	return s.projects().ProjectLiveSessions(sessions, complete)
}

func (s *Service) projectManagerBinding(ctx context.Context, id string) (assistantwire.ProjectRecord, error) {
	return s.projects().ProjectManagerBinding(ctx, id)
}

func (s *Service) projectManagerHandback(ctx context.Context, p assistantwire.ProjectRecord, cfg Settings) string {
	return s.projects().ProjectManagerHandback(ctx, p, settingsViewOf(cfg))
}

func (s *Service) projectManagerReachable(ctx context.Context, machine string) bool {
	return s.projects().ProjectManagerReachable(ctx, machine)
}

func (s *Service) projectManagerRecord(ctx context.Context, p assistantwire.ProjectRecord) assistantwire.ProjectRecord {
	return s.projects().ProjectManagerRecord(ctx, p)
}

func (s *Service) projectReportDestination(ctx context.Context, child proto.SessionTreeNode) (assistantwire.ProjectEffective, error) {
	return s.projects().ProjectReportDestination(ctx, child)
}

func (s *Service) projectSendRefusal(ctx context.Context, machine, session string) error {
	return s.projects().ProjectSendRefusal(ctx, machine, session)
}

func (s *Service) projectSessionNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	return s.projects().ProjectSessionNode(ctx, machine, session)
}

func (s *Service) projectSubject(kind, id string) (db.ProjectSubject, error) {
	return s.projects().ProjectSubject(kind, id)
}

func (s *Service) projectToolRefusal(ctx context.Context, machine, session, tool string) error {
	return s.projects().ProjectToolRefusal(ctx, machine, session, tool)
}

func (s *Service) queueProjectSessions(d DeviceSessions) { s.projects().QueueProjectSessions(d) }

func (s *Service) queueProjectSort(subjects map[projects.ProjectSortKey]proto.Session, projs, rules bool) {
	s.projects().QueueProjectSort(subjects, projs, rules)
}

func (s *Service) queueProjectTodo(id string) { s.projects().QueueProjectTodo(id) }

func (s *Service) reconcileProjectManagers(ctx context.Context) error {
	return s.projects().ReconcileProjectManagers(ctx)
}

func (s *Service) reconcileRetiredProjectManagers(ctx context.Context) {
	s.projects().ReconcileRetiredProjectManagers(ctx)
}

func (s *Service) recordProjectSupervisorReport(ctx context.Context, node proto.SessionTreeNode, project assistantwire.ProjectEffective,
	kind, text string, evidence []string, now time.Time,
) (proto.SessionTreeEvent, error) {
	return s.projects().RecordProjectSupervisorReport(ctx, node, project, kind, text, evidence, now)
}

func (s *Service) refuseBoundProjectManager(ctx context.Context, id string) error {
	return s.projects().RefuseBoundProjectManager(ctx, id)
}

func (s *Service) repairProjectRouting(ctx context.Context) error {
	return s.projects().RepairProjectRouting(ctx)
}

func (s *Service) resumeProjectManager(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	return s.projects().ResumeProjectManager(ctx, node)
}

func (s *Service) sessionTreeProjects(ctx context.Context, nodes []proto.SessionTreeNode, live []proto.Session) map[sessiontree.NodeKey]proto.SessionTreeProject {
	return s.projects().SessionTreeProjects(ctx, nodes, live)
}

func (s *Service) writeLeaderOpenError(w http.ResponseWriter, err error) bool {
	return s.projects().WriteLeaderOpenError(w, err)
}

func (s *Service) writeProjectStoreError(w http.ResponseWriter, err error) {
	s.projects().WriteProjectStoreError(w, err)
}
