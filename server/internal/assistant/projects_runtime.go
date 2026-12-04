package assistant

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/agentevent"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (s *Service) boundProjectManagerLive(ctx context.Context, node proto.SessionTreeNode) bool {
	handle := node.ResumeHandle
	if handle == "" || !node.HibernatedAt.IsZero() {
		return false
	}
	live, found := s.sessionTreeLiveSession(ctx, sessiontree.RuntimeMachine(node), handle)
	return found && live.Assistant && !live.IsDeleted() && !live.Archived && live.Status != proto.StatusOffline && !stoppedAgent(live)
}

func (s *Service) projectManagerRecord(ctx context.Context, p assistantwire.ProjectRecord) assistantwire.ProjectRecord {
	if p.ManagerSettings == nil {
		p.ManagerSettings = &assistantwire.LeaderSettings{}
	}
	key := projectNodeKey(p.NodeKey)
	manager := &assistantwire.ProjectManager{DirectionID: p.MasterDirectionID, Name: p.Name, State: assistantwire.ProjectManagerNeedsDevice}
	p.Manager = manager
	node, err := s.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
	if err != nil || node == nil {
		return p
	}
	machine := s.projectManagerMachine(ctx, p, *node)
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
	case !s.projectManagerReachable(ctx, machine):
		manager.State = assistantwire.ProjectManagerOffline
	case node.ResumeHandle == "" || node.Hibernating:
		manager.State = assistantwire.ProjectManagerNotStarted
	case node.Hibernated && !s.boundProjectManagerLive(ctx, *node):
		manager.State = assistantwire.ProjectManagerHibernated
	case !node.Hibernated && !s.leaderSessionBacked(ctx, machine, node.ResumeHandle):
		// The handle names no conversation on its computer (it failed to start, or it is gone): the next open starts
		// a new one (resumeProjectManager).
		manager.State, manager.SessionID, p.ManagerSessionID = assistantwire.ProjectManagerNotStarted, "", ""
	default:
		manager.State = assistantwire.ProjectManagerRunning
		p.ManagerSessionID = manager.SessionID
	}
	return p
}

func (s *Service) openProjectManager(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") == "unsorted" {
		s.openUnsortedLeader(w, r)
		return
	}
	ctx := r.Context()
	p, err := s.projectStore().GetProject(ctx, assistantwire.ProjectID(r.PathValue("id")))
	if err != nil {
		s.writeProjectStoreError(w, err)
		return
	}
	if p.Status != "active" {
		apierr.Write(w, http.StatusConflict, i18n.Err("project.conflict"))
		return
	}
	p = s.projectManagerRecord(ctx, p)
	if p.Manager.State == assistantwire.ProjectManagerNeedsDevice {
		writeProjectManagerState(w, http.StatusConflict, p.Manager.State, i18n.Err("project.manager_needs_device"))
		return
	}
	n, err := s.activateProject(ctx, p)
	if err == nil && !s.leaderSessionBacked(ctx, sessiontree.RuntimeMachine(n), n.ResumeHandle) {
		// Never answered as running without a conversation behind it (the guard of projectManagerRecord's).
		err = leaderStartFailedErr{Machine: sessiontree.RuntimeMachine(n), Session: n.ResumeHandle}
	}
	if err != nil {
		if s.writeLeaderOpenError(w, err) {
			return
		}
		if errors.Is(err, sessiontree.ErrInvalidState) {
			apierr.Write(w, http.StatusConflict, i18n.Err("project.conflict"))
		} else {
			s.writeProjectStoreError(w, err)
		}
		return
	}
	if current, err := s.activeProjectForNode(ctx, n); err == nil {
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
func (s *Service) writeLeaderOpenError(w http.ResponseWriter, err error) bool {
	var unavailable leaderUnavailableErr
	var failed leaderStartFailedErr
	switch {
	case errors.Is(err, apierr.ErrOffline):
		writeProjectManagerState(w, http.StatusServiceUnavailable, assistantwire.ProjectManagerOffline, i18n.Err("assistant-todos.machine_offline"))
	case errors.As(err, &unavailable):
		writeProjectManagerState(w, http.StatusConflict, assistantwire.ProjectManagerNeedsDevice,
			i18n.Err("project.manager_launcher_unavailable", i18n.Args{"launcher": unavailable.Launcher, "machine": s.machineName(unavailable.Machine)}))
	case errors.As(err, &failed):
		writeProjectManagerState(w, http.StatusServiceUnavailable, assistantwire.ProjectManagerNotStarted,
			i18n.Err("project.manager_start_failed", i18n.Args{"machine": s.machineName(failed.Machine)}))
	default:
		return false
	}
	return true
}

func writeProjectManagerState(w http.ResponseWriter, status int, state assistantwire.ProjectManagerState, err error) {
	body := apierr.CodeBody(w, status, string(state), err)
	body["state"] = state
	apierr.WriteBody(w, status, body)
}

func (s *Service) projectManagerReachable(ctx context.Context, machine string) bool {
	d, ok := s.sessionTreeDevice(ctx, machine)
	return ok && d.Reachable
}

func retiredProject(p assistantwire.ProjectRecord) bool {
	return p.Status == "archived" || p.Status == "merged"
}

func (s *Service) projectManagerHandback(ctx context.Context, p assistantwire.ProjectRecord, cfg Settings) string {
	if p.ParentID != "" {
		if parent, err := s.projectStore().GetProject(ctx, p.ParentID); err == nil && parent.Status == "active" {
			return parent.MasterDirectionID.String()
		}
	}
	if general, err := s.projectStore().UnsortedProjectManager(ctx); err == nil && slices.Contains(cfg.Leaders, general) {
		return general
	}
	return cfg.Main
}

// A retired direction keeps its address and history. Only its open
// supervision assignments and live routing role are handed back.
func (s *Service) retireProjectManager(ctx context.Context, p assistantwire.ProjectRecord) {
	if s.hub == nil && s.store() == nil {
		return
	}
	cfg := s.settings(ctx)
	target := s.projectManagerHandback(ctx, p, cfg)
	ids := []string{p.MasterDirectionID.String()}
	key := projectNodeKey(p.NodeKey)
	node, err := s.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
	if err == nil && node != nil && node.ResumeHandle != ids[0] {
		ids = append(ids, node.ResumeHandle)
	}
	changed := false
	for _, id := range ids {
		if id == "" || id == cfg.Main {
			continue
		}
		if ended, err := s.unpinDirection(ctx, id); err != nil {
			s.logf("project %s manager retirement: %v", p.ID, err)
		} else {
			changed = changed || ended
		}
		s.handBackSupervision(ctx, id, target)
	}
	if changed {
		s.settingsChanged(ctx)
		s.directionsSoon()
	}
}

func (s *Service) reconcileRetiredProjectManagers(ctx context.Context) {
	projects, err := s.projectStore().ListProjects(ctx)
	if err != nil {
		s.logf("assistant: reconcile retired project managers: %v", err)
		return
	}
	for _, p := range projects {
		if retiredProject(p) {
			s.retireProjectManager(ctx, p)
		}
	}
}

func (s *Service) projectManagerBinding(ctx context.Context, id string) (assistantwire.ProjectRecord, error) {
	projects, err := s.projectStore().ListProjects(ctx)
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
		node, err := s.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
		if err != nil {
			return assistantwire.ProjectRecord{}, err
		}
		if node != nil && node.ResumeHandle == id {
			return p, nil
		}
	}
	return assistantwire.ProjectRecord{}, nil
}

func (s *Service) refuseBoundProjectManager(ctx context.Context, id string) error {
	p, err := s.projectManagerBinding(ctx, id)
	if err != nil {
		return err
	}
	if p.ID != "" {
		return i18n.Err("project.manager_bound")
	}
	return nil
}

func (s *Service) activateProject(ctx context.Context, p assistantwire.ProjectRecord) (proto.SessionTreeNode, error) {
	if p.Status != "active" {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	key := projectNodeKey(p.NodeKey)
	return s.SessionTreeResume(ctx, proto.SessionTreeResumeRequest{Machine: key.MachineID, Session: key.SessionID})
}

// startNewProjectManager starts a new project's leader right away so the
// project has a conversation to open. A failure (for example an offline
// machine) leaves the leader dormant; the next open, message or report starts it.
// It runs only while the service runs (not before Run, as in tests) and stops with it.
func (s *Service) startNewProjectManager(p assistantwire.ProjectRecord) {
	running := s.running.Load()
	if running == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(*running, 2*time.Minute)
		defer cancel()
		if _, err := s.activateProject(ctx, p); err != nil {
			s.logf("assistant: start manager for project %s: %v", p.ID, err)
			return
		}
		s.broadcastSessionTreeChanged(ctx)
	}()
}

func (s *Service) activeProjectForNode(ctx context.Context, node proto.SessionTreeNode) (assistantwire.ProjectRecord, error) {
	projects, err := s.projectStore().ListProjects(ctx)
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
func (s *Service) deliverProjectReport(ctx context.Context, child proto.SessionTreeNode, ev proto.SessionTreeEvent, text string) bool {
	if ev.Kind != proto.SessionTreeEventReport && ev.Kind != proto.SessionTreeEventErrorFinal {
		return false
	}
	target, err := s.resolveTargetSession(ctx, deliverySubject{Kind: deliveryReport,
		Source: SessionRef{MachineID: child.MachineID, SessionID: child.SessionID}, Tree: &child}, false)
	if err != nil {
		s.logf("project report route: %v", err)
		return true
	}
	if target.Project.ProjectID == "" {
		if (target.Routed || ev.Kind == proto.SessionTreeEventReport) && target.SessionID != "" && child.TodoID == "" {
			target, err = s.resolveTargetSession(ctx, deliverySubject{Kind: deliveryReport,
				Source: SessionRef{MachineID: child.MachineID, SessionID: child.SessionID}, Tree: &child}, true)
			if err == nil {
				err = s.sendAgentEventText(ctx, target.MachineID, target.SessionID, "tree-report:"+ev.EventKey, text)
			}
			if err != nil {
				s.logf("tree report delivery %s: %v", child.EntityRef(), err)
			}
			return true
		}
		return false
	}
	if ev.Kind == proto.SessionTreeEventReport && proto.EntityRef(target.Project.NodeKey) != child.ParentEntityRef() {
		return false
	}
	s.sendProjectReport(ctx, child, target.Project, ev, text)
	return true
}

func (s *Service) projectReportDestination(ctx context.Context, child proto.SessionTreeNode) (assistantwire.ProjectEffective, error) {
	key := sessiontree.KeyOf(child)
	projects, err := s.effectiveSessionProjects(ctx, s.projectStore(), []sessiontree.NodeKey{key}, []proto.SessionTreeNode{child}, nil, nil)
	if err != nil {
		return assistantwire.ProjectEffective{}, err
	}
	project := projects[key]
	if project.NodeKey == string(child.EntityRef()) {
		parent, err := s.sessionTreeStore().SessionTreeGet(ctx, child.ParentMachineID, child.ParentSessionID)
		if err != nil {
			return assistantwire.ProjectEffective{}, err
		}
		if parent == nil || parent.Kind != proto.SessionTreeKindProject {
			return assistantwire.ProjectEffective{}, nil
		}
		parentKey := sessiontree.KeyOf(*parent)
		resolved, err := s.effectiveSessionProjects(ctx, s.projectStore(), []sessiontree.NodeKey{parentKey}, []proto.SessionTreeNode{*parent}, nil, nil)
		if err != nil {
			return assistantwire.ProjectEffective{}, err
		}
		project = resolved[parentKey]
	}
	return project, nil
}

func (s *Service) recordProjectSupervisorReport(ctx context.Context, node proto.SessionTreeNode, project assistantwire.ProjectEffective,
	kind, text string, evidence []string, now time.Time,
) (proto.SessionTreeEvent, error) {
	ev := makeSessionTreeEvent(proto.SessionTreeEvent{
		Kind: proto.SessionTreeEventReport, RootRef: node.RootEntityRef(), ParentRef: proto.EntityRef(project.NodeKey),
		NodeRef: node.EntityRef(), ReportKind: kind, Text: text, Evidence: evidence, CreatedAt: now.UTC(),
	})
	if err := s.sessionTreeStore().SessionTreeAddEvent(ctx, ev); err != nil {
		return ev, err
	}
	s.sendProjectReport(ctx, node, project, ev, text)
	return ev, nil
}

func (s *Service) sendProjectReport(ctx context.Context, child proto.SessionTreeNode, project assistantwire.ProjectEffective, ev proto.SessionTreeEvent, text string) {
	var err error
	parentKey := projectNodeKey(project.NodeKey)
	if ev.ParentRef != proto.EntityRef(project.NodeKey) {
		ev.ParentRef = proto.EntityRef(project.NodeKey)
		ev.EventKey += ":project"
		s.recordSessionTreeEvent(ctx, ev)
	}
	_, durable := s.agentEventStore()
	if durable {
		idemKey := ev.EventKey
		if ev.Kind == proto.SessionTreeEventReport {
			idemKey = projectChildReportIdemKey(ev.EventKey, child.MachineID, child.SessionID)
		}
		_, err = s.deliverAgentEvent(ctx, agentEvent{
			Machine: parentKey.MachineID, Session: parentKey.SessionID, Source: agentevent.SourceChildReport,
			Key: idemKey, Body: text,
		})
	} else {
		p, loadErr := s.projectStore().GetProject(ctx, project.ProjectID)
		err = loadErr
		if err == nil {
			var manager proto.SessionTreeNode
			manager, err = s.activateProject(ctx, p)
			if err == nil && ev.Kind == proto.SessionTreeEventReport {
				err = s.checkTreeReportParent(ctx, s.referenceKey(child.MachineID, child.SessionID), s.referenceKey(parentKey.MachineID, parentKey.SessionID))
			}
			if err == nil {
				err = s.sendAgentEventText(ctx, sessiontree.RuntimeMachine(manager), manager.ResumeHandle, "tree-report:"+ev.EventKey, text)
			}
		}
	}
	if err != nil {
		s.logf("project report delivery %s: %v", project.NodeKey, err)
	}
}

func (s *Service) sendProjectMessage(w http.ResponseWriter, r *http.Request) {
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
	p, err := s.projectStore().GetProject(ctx, assistantwire.ProjectID(r.PathValue("id")))
	if err != nil {
		s.writeProjectStoreError(w, err)
		return
	}
	node, err := s.activateProject(ctx, p)
	if err == nil {
		if err = s.recordUserSessionMentions(ctx, assistantwire.SessionMentionSubmission{
			SessionRef: assistantwire.SessionRef{MachineID: node.MachineID, SessionID: node.SessionID},
			MessageID:  wireids.ClientMsgID(in.ClientMessageID),
			Text:       in.Text,
		}); err == nil {
			err = s.call(ctx, sessiontree.RuntimeMachine(node), DeviceSessionSendOnce, map[string]any{
				"session_id": node.ResumeHandle, "text": prompts.ProtectUserMessage(in.Text), "client_msg_id": in.ClientMessageID,
			}, nil)
		}
	}
	if err != nil {
		if errors.Is(err, sessiontree.ErrInvalidState) {
			apierr.Write(w, http.StatusConflict, i18n.Err("project.conflict"))
		} else {
			s.writeProjectStoreError(w, err)
		}
		return
	}
	apierr.WriteJSON(w, map[string]string{"node_key": p.NodeKey, "manager_session_id": node.ResumeHandle})
}

func (s *Service) projectEventRuntime(ctx context.Context, machine, session string) (string, string, error) {
	if !sessiontree.IsProjectSessionID(session) {
		return machine, session, nil
	}
	projects, err := s.projectStore().ListProjects(ctx)
	if err != nil {
		return "", "", err
	}
	ref := string(proto.SessionEntityRef(machine, session))
	for _, p := range projects {
		if p.NodeKey == ref {
			n, err := s.activateProject(ctx, p)
			return sessiontree.RuntimeMachine(n), n.ResumeHandle, err
		}
	}
	return "", "", sessiontree.ErrNodeNotFound
}

func (s *Service) syncProjectFiling(ctx context.Context, a assistantwire.ProjectAssignment) {
	key := projectNodeKey(a.NodeKey)
	n, err := s.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
	if err == nil && n != nil {
		s.syncSessionTreeFoldLink(*n)
		s.recheckRoutedQuestions(ctx, time.Now())
		if n.Hibernated && n.ResumeHandle == "" {
			if live, found := s.nodeSession(key.MachineID, key.SessionID); found && readyRegisteredSession(live) {
				if err := s.sessionTreeStore().SessionTreeObserveRegisteredSessions(ctx, key.MachineID, []string{key.SessionID}); err != nil {
					s.logf("observe filed tree session: %v", err)
				}
			}
		}
	}
}
