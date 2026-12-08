package projects

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (c *Component) boundProjectManagerLive(ctx context.Context, node proto.SessionTreeNode) bool {
	handle := node.ResumeHandle
	if handle == "" || !node.HibernatedAt.IsZero() {
		return false
	}
	live, found := c.sessionTreeLiveSession(ctx, sessiontree.RuntimeMachine(node), handle)
	return found && live.Assistant && !live.IsDeleted() && !live.Archived && live.Status != proto.StatusOffline && !stoppedAgent(live)
}

func (c *Component) projectManagerRecord(ctx context.Context, p assistantwire.ProjectRecord) assistantwire.ProjectRecord {
	if p.ManagerSettings == nil {
		p.ManagerSettings = &assistantwire.LeaderSettings{}
	}
	key := projectNodeKey(p.NodeKey)
	manager := &assistantwire.ProjectManager{DirectionID: p.MasterDirectionID, Name: p.Name, State: assistantwire.ProjectManagerNeedsDevice}
	p.Manager = manager
	node, err := getGraphTreeNode(ctx, c.host.Graph(), key.MachineID, key.SessionID)
	if err != nil || node == nil {
		return p
	}
	machine := c.projectManagerMachine(ctx, p, *node)
	if machine == "assistant" {
		machine = ""
	}
	if machine == "" {
		if retiredProject(p) {
			manager.State = assistantwire.ProjectManagerHibernated
		}
		return p
	}
	manager.MachineID = wireids.MachineID(machine)
	manager.SessionID = wireids.SessionID(node.ResumeHandle)
	switch {
	case retiredProject(p):
		manager.State = assistantwire.ProjectManagerHibernated
	case !c.projectManagerReachable(ctx, machine):
		manager.State = assistantwire.ProjectManagerOffline
	case node.ResumeHandle == "" || node.Hibernating:
		manager.State = assistantwire.ProjectManagerNotStarted
	case node.Hibernated && !c.boundProjectManagerLive(ctx, *node):
		manager.State = assistantwire.ProjectManagerHibernated
	case !node.Hibernated && !c.host.LeaderSessionBacked(ctx, machine, node.ResumeHandle):
		// The handle names no conversation on its computer (it failed to start, or it is gone): the next open starts
		// a new one (resumeProjectManager).
		manager.State, manager.SessionID, p.ManagerSessionID = assistantwire.ProjectManagerNotStarted, "", ""
	default:
		manager.State = assistantwire.ProjectManagerRunning
		p.ManagerSessionID = manager.SessionID
	}
	return p
}

func (c *Component) openProjectManager(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") == "unsorted" {
		c.host.OpenUnsortedLeader(w, r)
		return
	}
	ctx := r.Context()
	p, err := c.projectStore().GetProject(ctx, assistantwire.ProjectID(r.PathValue("id")))
	if err != nil {
		c.writeProjectStoreError(w, err)
		return
	}
	if p.Status != "active" {
		apierr.Write(w, http.StatusConflict, i18n.Err("project.conflict"))
		return
	}
	c.syncProjectRoles(ctx, p)
	p = c.projectManagerRecord(ctx, p)
	if p.Manager.State == assistantwire.ProjectManagerNeedsDevice {
		writeProjectManagerState(w, http.StatusConflict, p.Manager.State, i18n.Err("project.manager_needs_device"))
		return
	}
	n, err := c.activateProject(ctx, p)
	if err == nil && !c.host.LeaderSessionBacked(ctx, sessiontree.RuntimeMachine(n), n.ResumeHandle) {
		// Never answered as running without a conversation behind it (the guard of projectManagerRecord's).
		err = c.host.NewLeaderStartFailedErr(sessiontree.RuntimeMachine(n), n.ResumeHandle)
	}
	if err != nil {
		if c.writeLeaderOpenError(w, err) {
			return
		}
		if errors.Is(err, sessiontree.ErrInvalidState) {
			apierr.Write(w, http.StatusConflict, i18n.Err("project.conflict"))
		} else {
			c.writeProjectStoreError(w, err)
		}
		return
	}
	if current, err := c.activeProjectForNode(ctx, n); err == nil {
		p.Manager.DirectionID = current.MasterDirectionID
	}
	p.Manager.State = assistantwire.ProjectManagerRunning
	p.Manager.MachineID = wireids.MachineID(sessiontree.RuntimeMachine(n))
	p.Manager.SessionID = wireids.SessionID(n.ResumeHandle)
	apierr.WriteJSON(w, p.Manager)
}

// writeLeaderOpenError answers an open of a project manager or the General Master that err stopped, when it is one an
// open reports as the manager's state: its computer offline, nothing there to run it on (needs_device), or a start
// that did not come up (not_started). false: err is none of those.
func (c *Component) writeLeaderOpenError(w http.ResponseWriter, err error) bool {
	if status, state, outErr, ok := c.host.ClassifyLeaderOpenError(err); ok {
		writeProjectManagerState(w, status, state, outErr)
		return true
	}
	return false
}

func writeProjectManagerState(w http.ResponseWriter, status int, state assistantwire.ProjectManagerState, err error) {
	body := apierr.CodeBody(w, status, string(state), err)
	body["state"] = state
	apierr.WriteBody(w, status, body)
}

func (c *Component) projectManagerReachable(ctx context.Context, machine string) bool {
	d, ok := c.sessionTreeDevice(ctx, machine)
	return ok && d.Reachable
}

func retiredProject(p assistantwire.ProjectRecord) bool {
	return p.Status == "archived" || p.Status == "merged"
}

func (c *Component) projectManagerHandback(ctx context.Context, p assistantwire.ProjectRecord, cfg SettingsView) string {
	if p.ParentID != "" {
		if parent, err := c.projectStore().GetProject(ctx, p.ParentID); err == nil && parent.Status == "active" {
			return parent.MasterDirectionID.String()
		}
	}
	if general, err := c.projectStore().UnsortedProjectManager(ctx); err == nil && slices.Contains(cfg.leaders, general) {
		return general
	}
	return cfg.main
}

// A retired direction keeps its address and history. Only its open
// supervision assignments and live routing role are handed back.
func (c *Component) retireProjectManager(ctx context.Context, p assistantwire.ProjectRecord) {
	c.syncProjectRoles(ctx, p)
	if !c.host.HasHub() && c.host.Store() == nil {
		return
	}
	cfg := c.host.Settings(ctx)
	target := c.projectManagerHandback(ctx, p, cfg)
	ids := []string{p.MasterDirectionID.String()}
	key := projectNodeKey(p.NodeKey)
	node, err := getGraphTreeNode(ctx, c.host.Graph(), key.MachineID, key.SessionID)
	if err == nil && node != nil && node.ResumeHandle != ids[0] {
		ids = append(ids, node.ResumeHandle)
	}
	changed := false
	for _, id := range ids {
		if id == "" || id == cfg.main {
			continue
		}
		if ended, err := c.host.UnpinDirection(ctx, id); err != nil {
			c.host.Logf("project %s manager retirement: %v", p.ID, err)
		} else {
			changed = changed || ended
		}
		c.host.HandBackSupervision(ctx, id, target)
	}
	if changed {
		c.host.SettingsChanged(ctx)
		c.host.DirectionsSoon()
	}
}

func (c *Component) reconcileRetiredProjectManagers(ctx context.Context) {
	projects, err := c.projectStore().ListProjects(ctx)
	if err != nil {
		c.host.Logf("assistant: reconcile retired project managers: %v", err)
		return
	}
	for _, p := range projects {
		if retiredProject(p) {
			c.retireProjectManager(ctx, p)
		}
	}
}

func (c *Component) projectManagerBinding(ctx context.Context, id string) (assistantwire.ProjectRecord, error) {
	projects, err := c.projectStore().ListProjects(ctx)
	if err != nil {
		return assistantwire.ProjectRecord{}, err
	}
	for _, p := range projects {
		if p.MasterDirectionID.String() == id {
			return p, nil
		}
	}
	for _, p := range projects {
		key := projectNodeKey(p.NodeKey)
		node, err := getGraphTreeNode(ctx, c.host.Graph(), key.MachineID, key.SessionID)
		if err != nil {
			return assistantwire.ProjectRecord{}, err
		}
		if node != nil && node.ResumeHandle == id {
			return p, nil
		}
	}
	return assistantwire.ProjectRecord{}, nil
}

func (c *Component) refuseBoundProjectManager(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	p, err := c.projectManagerBinding(ctx, id)
	if err != nil {
		return err
	}
	if p.ID != "" {
		return i18n.Err("project.manager_bound")
	}
	if genID := strings.TrimSpace(c.newSessionRoutingSnapshot(ctx).cfg.GeneralMasterID); genID != "" && genID == id {
		return i18n.Err("project.manager_bound")
	}
	return nil
}

func (c *Component) activateProject(ctx context.Context, p assistantwire.ProjectRecord) (proto.SessionTreeNode, error) {
	if p.Status != "active" {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	key := projectNodeKey(p.NodeKey)
	node, err := getGraphTreeNode(ctx, c.host.Graph(), key.MachineID, key.SessionID)
	if err != nil || node == nil {
		return proto.SessionTreeNode{}, cmp.Or(err, sessiontree.ErrNodeNotFound)
	}
	return c.resumeProjectManager(ctx, *node)
}

// startNewProjectManager starts a new project's leader right away so the
// project has a conversation to open. A failure (for example an offline
// machine) leaves the leader dormant; the next open, message or report starts it.
// It runs only while the service runs (not before Run, as in tests) and stops with it.
func (c *Component) startNewProjectManager(p assistantwire.ProjectRecord) {
	running, ok := c.host.RunningContext()
	if !ok {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(running, 2*time.Minute)
		defer cancel()
		if _, err := c.activateProject(ctx, p); err != nil {
			c.host.Logf("assistant: start manager for project %s: %v", p.ID, err)
			return
		}
		c.broadcastTreeChanged(ctx)
	}()
}

func (c *Component) activeProjectForNode(ctx context.Context, node proto.SessionTreeNode) (assistantwire.ProjectRecord, error) {
	projects, err := c.projectStore().ListProjects(ctx)
	if err != nil {
		return assistantwire.ProjectRecord{}, err
	}
	for _, p := range projects {
		if p.NodeKey == string(node.EntityRef()) && p.Status == "active" {
			return p, nil
		}
	}
	return assistantwire.ProjectRecord{}, sessiontree.ErrInvalidState
}

// deliverProjectReport sends a recorded report to the closest project manager.
func (c *Component) deliverProjectReport(ctx context.Context, child proto.SessionTreeNode, ev proto.SessionTreeEvent, text string) bool {
	if ev.Kind != proto.SessionTreeEventReport && ev.Kind != proto.SessionTreeEventErrorFinal {
		return false
	}
	target, err := c.host.ResolveReportTarget(ctx, child, false)
	if err != nil {
		c.host.Logf("project report route: %v", err)
		return true
	}
	if target.project.ProjectID == "" {
		if (target.routed || ev.Kind == proto.SessionTreeEventReport) && target.sessionID != "" && child.TodoID == "" {
			target, err = c.host.ResolveReportTarget(ctx, child, true)
			if err == nil {
				err = c.host.SendAgentEventText(ctx, target.machineID, target.sessionID, "tree-report:"+ev.EventKey, text)
			}
			if err != nil {
				c.host.Logf("tree report delivery %s: %v", child.EntityRef(), err)
			}
			return true
		}
		return false
	}
	if ev.Kind == proto.SessionTreeEventReport && proto.EntityRef(target.project.NodeKey) != child.ParentEntityRef() {
		return false
	}
	c.sendProjectReport(ctx, child, target.project, ev, text)
	return true
}

func (c *Component) projectReportDestination(ctx context.Context, child proto.SessionTreeNode) (assistantwire.ProjectEffective, error) {
	key := sessiontree.KeyOf(child)
	projects, err := c.effectiveSessionProjects(ctx, c.projectStore(), []sessiontree.NodeKey{key}, []proto.SessionTreeNode{child}, nil, nil)
	if err != nil {
		return assistantwire.ProjectEffective{}, err
	}
	project := projects[key]
	if project.NodeKey == string(child.EntityRef()) {
		parent, err := getGraphTreeNode(ctx, c.host.Graph(), child.ParentMachineID, child.ParentSessionID)
		if err != nil {
			return assistantwire.ProjectEffective{}, err
		}
		if parent == nil || parent.Kind != proto.SessionTreeKindProject {
			return assistantwire.ProjectEffective{}, nil
		}
		parentKey := sessiontree.KeyOf(*parent)
		resolved, err := c.effectiveSessionProjects(ctx, c.projectStore(), []sessiontree.NodeKey{parentKey}, []proto.SessionTreeNode{*parent}, nil, nil)
		if err != nil {
			return assistantwire.ProjectEffective{}, err
		}
		project = resolved[parentKey]
	}
	return project, nil
}

func (c *Component) recordProjectSupervisorReport(ctx context.Context, node proto.SessionTreeNode, project assistantwire.ProjectEffective,
	kind, text string, evidence []string, now time.Time,
) (proto.SessionTreeEvent, error) {
	ev := makeSessionTreeEvent(proto.SessionTreeEvent{
		Kind: proto.SessionTreeEventReport, RootRef: node.RootEntityRef(), ParentRef: proto.EntityRef(project.NodeKey),
		NodeRef: node.EntityRef(), ReportKind: kind, Text: text, Evidence: evidence, CreatedAt: now.UTC(),
	})
	c.host.Graph().Emit(ctx, nodegraphwire.Event{
		Kind:    nodegraphwire.TreeEventRecorded,
		NodeID:  nodegraphwire.SessionNodeID(node.MachineID, node.SessionID),
		Payload: nodegraph.MarshalSessionTreeEventPayload(ev),
	})
	c.sendProjectReport(ctx, node, project, ev, text)
	return ev, nil
}

func (c *Component) sendProjectReport(ctx context.Context, child proto.SessionTreeNode, project assistantwire.ProjectEffective, ev proto.SessionTreeEvent, text string) {
	var err error
	parentKey := projectNodeKey(project.NodeKey)
	if ev.ParentRef != proto.EntityRef(project.NodeKey) {
		ev.ParentRef = proto.EntityRef(project.NodeKey)
		ev.EventKey += ":project"
		c.host.Graph().Emit(ctx, nodegraphwire.Event{
			Kind:    nodegraphwire.TreeEventRecorded,
			NodeID:  nodegraphwire.SessionNodeID(child.MachineID, child.SessionID),
			Payload: nodegraph.MarshalSessionTreeEventPayload(ev),
		})
	}
	durable, err := c.host.DeliverChildReportEvent(ctx, parentKey, child, ev.Kind, ev.EventKey, text)
	if !durable {
		p, loadErr := c.projectStore().GetProject(ctx, project.ProjectID)
		err = loadErr
		if err == nil {
			var manager proto.SessionTreeNode
			manager, err = c.activateProject(ctx, p)
			if err == nil && ev.Kind == proto.SessionTreeEventReport {
				d, cerr := c.host.Graph().Can(ctx,
					nodegraphwire.SessionNodeID(child.MachineID, child.SessionID),
					nodegraphwire.SessionNodeID(parentKey.MachineID, parentKey.SessionID),
					nodegraphwire.ActionReport)
				if cerr != nil {
					err = cerr
				} else if !d.Allowed {
					err = errors.New(d.Reason)
				}
			}
			if err == nil {
				err = c.host.SendAgentEventText(ctx, sessiontree.RuntimeMachine(manager), manager.ResumeHandle, "tree-report:"+ev.EventKey, text)
			}
		}
	}
	if err != nil {
		c.host.Logf("project report delivery %s: %v", project.NodeKey, err)
	}
}

func (c *Component) sendProjectMessage(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text            string `json:"text"`
		ClientMessageID string `json:"client_msg_id"`
	}
	if err := decodeOptionalBody(w, r, &in, 256<<10); err != nil {
		writeProjectBodyError(w, err)
		return
	}
	if strings.TrimSpace(in.Text) == "" || strings.TrimSpace(in.ClientMessageID) == "" {
		writeProjectInputError(w, "project.invalid_input")
		return
	}
	ctx := r.Context()
	p, err := c.projectStore().GetProject(ctx, assistantwire.ProjectID(r.PathValue("id")))
	if err != nil {
		c.writeProjectStoreError(w, err)
		return
	}
	node, err := c.activateProject(ctx, p)
	if err == nil {
		c.host.Graph().Emit(ctx, nodegraphwire.Event{
			Kind:   nodegraphwire.UserMentionsSubmitted,
			NodeID: nodegraphwire.SessionNodeID(node.MachineID, node.SessionID),
			Payload: nodegraph.MarshalSessionMentionsPayload(assistantwire.SessionMentionSubmission{
				SessionRef: assistantwire.SessionRef{MachineID: node.MachineID, SessionID: node.SessionID},
				MessageID:  wireids.ClientMsgID(in.ClientMessageID),
				Text:       in.Text,
			}),
		})
		err = c.host.Call(ctx, sessiontree.RuntimeMachine(node), assistantwire.DeviceSessionSendOnce, map[string]any{
			"session_id": node.ResumeHandle, "text": prompts.ProtectUserMessage(in.Text), "client_msg_id": in.ClientMessageID,
		}, nil)
	}
	if err != nil {
		if errors.Is(err, sessiontree.ErrInvalidState) {
			apierr.Write(w, http.StatusConflict, i18n.Err("project.conflict"))
		} else {
			c.writeProjectStoreError(w, err)
		}
		return
	}
	apierr.WriteJSON(w, map[string]string{"node_key": p.NodeKey, "manager_session_id": node.ResumeHandle})
}

func (c *Component) projectEventRuntime(ctx context.Context, machine, session string) (string, string, error) {
	if !sessiontree.IsProjectSessionID(session) {
		return machine, session, nil
	}
	projects, err := c.projectStore().ListProjects(ctx)
	if err != nil {
		return "", "", err
	}
	ref := string(proto.SessionEntityRef(machine, session))
	for _, p := range projects {
		if p.NodeKey == ref {
			if n, gerr := getGraphTreeNode(ctx, c.host.Graph(), machine, session); gerr == nil && n != nil &&
				!n.Hibernated && !n.Hibernating && n.ResumeHandle != "" &&
				!c.host.LeaderSessionGone(ctx, sessiontree.RuntimeMachine(*n), n.ResumeHandle) {
				return sessiontree.RuntimeMachine(*n), n.ResumeHandle, nil
			}
			n, err := c.activateProject(ctx, p)
			return sessiontree.RuntimeMachine(n), n.ResumeHandle, err
		}
	}
	return "", "", sessiontree.ErrNodeNotFound
}

func (c *Component) syncProjectFiling(ctx context.Context, a assistantwire.ProjectAssignment) {
	key := projectNodeKey(a.NodeKey)
	g := c.host.Graph()
	if c.managesAssignedProject(ctx, key, a.ProjectID) {
		// A project's manager is the project node's conversation, never an observed child filed under it.
		return
	}
	n, err := getGraphTreeNode(ctx, g, key.MachineID, key.SessionID)
	if err == nil && n != nil {
		g.Emit(ctx, nodegraphwire.Event{
			Kind:   nodegraphwire.FoldLinkSyncRequested,
			NodeID: nodegraphwire.SessionNodeID(n.MachineID, n.SessionID),
		})
		c.host.RecheckRoutedQuestions(ctx, time.Now())
		if n.Hibernated && n.ResumeHandle == "" {
			if live, found := c.host.NodeSession(key.MachineID, key.SessionID); found && readyRegisteredSession(live) {
				g.Emit(ctx, nodegraphwire.Event{
					Kind:    nodegraphwire.ObservedDiscoveryRequested,
					NodeID:  nodegraphwire.SessionNodeID(key.MachineID, key.SessionID),
					Payload: nodegraph.MarshalSessionRowsPayload([]proto.Session{live}),
				})
			}
		}
	}
}

// managesAssignedProject reports whether the session at key holds the manages edge to the node of the project it
// is being filed into.
func (c *Component) managesAssignedProject(ctx context.Context, key sessiontree.NodeKey, project assistantwire.ProjectID) bool {
	if project == "" || key.SessionID == "" {
		return false
	}
	p, err := c.projectStore().GetProject(ctx, project)
	if err != nil || p.NodeKey == "" {
		return false
	}
	pk := projectNodeKey(p.NodeKey)
	pn, err := getGraphTreeNode(ctx, c.host.Graph(), pk.MachineID, pk.SessionID)
	if err != nil || pn == nil {
		return false
	}
	return c.managesProjectNode(ctx, key, *pn)
}
