package assistant

import (
	"cmp"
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

func (s *Service) legacyProjectManagerLive(ctx context.Context, node proto.SessionTreeNode, p assistantwire.ProjectRecord) bool {
	handle := p.MasterDirectionID.String()
	if handle == "" || handle == node.SessionID || handle != node.ResumeHandle || !node.HibernatedAt.IsZero() {
		return false
	}
	live, found := s.sessionTreeLiveSession(ctx, sessiontree.RuntimeMachine(node), handle)
	return found && !live.IsDeleted() && !live.Archived && live.Status != proto.StatusOffline && !stoppedAgent(live)
}

func (s *Service) projectManagerRecord(ctx context.Context, p assistantwire.ProjectRecord) assistantwire.ProjectRecord {
	key := projectNodeKey(p.NodeKey)
	manager := &assistantwire.ProjectManager{DirectionID: p.MasterDirectionID, Name: p.Name, State: assistantwire.ProjectManagerNeedsDevice}
	p.Manager = manager
	node, err := s.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
	if err != nil || node == nil {
		return p
	}
	machine := sessiontree.RuntimeMachine(*node)
	if machine == "" {
		return p
	}
	manager.MachineID = wireids.MachineID(machine)
	manager.SessionID = wireids.SessionID(node.ResumeHandle)
	switch {
	case retiredProject(p):
		manager.State = assistantwire.ProjectManagerHibernated
	case !s.projectManagerReachable(ctx, machine):
		manager.State = assistantwire.ProjectManagerOffline
	case node.ResumeHandle == "":
		manager.State = assistantwire.ProjectManagerNotStarted
	case node.Hibernated && !s.legacyProjectManagerLive(ctx, *node, p):
		manager.State = assistantwire.ProjectManagerHibernated
	default:
		manager.State = assistantwire.ProjectManagerRunning
		if ops, err := s.sessionTreeStore().SessionTreeLaunches(ctx, ""); err == nil {
			for _, op := range ops {
				if op.MachineID.String() == node.MachineID && op.SessionID.String() == node.SessionID {
					manager.State = assistantwire.ProjectManagerNotStarted
					manager.SessionID = ""
					return p
				}
			}
		}
		p.ManagerSessionID = manager.SessionID
	}
	return p
}

func (s *Service) openProjectManager(w http.ResponseWriter, r *http.Request) {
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
	if err != nil {
		if errors.Is(err, apierr.ErrOffline) {
			writeProjectManagerState(w, http.StatusServiceUnavailable, assistantwire.ProjectManagerOffline, i18n.Err("assistant-todos.machine_offline"))
		} else if errors.Is(err, sessiontree.ErrInvalidState) {
			apierr.Write(w, http.StatusConflict, i18n.Err("project.conflict"))
		} else {
			s.writeProjectStoreError(w, err)
		}
		return
	}
	p.Manager.State = assistantwire.ProjectManagerRunning
	p.Manager.MachineID = wireids.MachineID(sessiontree.RuntimeMachine(n))
	p.Manager.SessionID = wireids.SessionID(n.ResumeHandle)
	apierr.WriteJSON(w, p.Manager)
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

func (s *Service) requireActiveProjectNode(ctx context.Context, node proto.SessionTreeNode) error {
	projects, err := s.projectStore().ListProjects(ctx)
	if err != nil {
		return err
	}
	for _, p := range projects {
		if p.NodeKey == string(node.EntityRef()) && p.Status == "active" {
			return nil
		}
	}
	return sessiontree.ErrInvalidState
}

func (s *Service) projectManagerLaunchState(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	ops, err := s.sessionTreeStore().SessionTreeLaunches(ctx, "")
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	for _, op := range ops {
		if op.MachineID.String() == node.MachineID && op.SessionID.String() == node.SessionID {
			n, _, err := s.sessionTreeLaunchResult(ctx, op.OperationID)
			return n, err
		}
	}
	return node, nil
}

func (s *Service) projectManagerPool(ctx context.Context, machine Device, node proto.SessionTreeNode) (*proto.ExecutionPoolResolveResult, error) {
	st := s.sessionTreeStore()
	nodes, err := st.SessionTreeListByRoot(ctx, node.RootMachineID, node.RootSessionID)
	if err != nil {
		return nil, err
	}
	effectivePool := sessiontree.ResolveEffectivePool(nodes, sessiontree.KeyOf(node), node.DefaultPool)
	var pool *proto.ExecutionPoolResolveResult
	if effectivePool != "" {
		if _, found := s.lookupEffectivePool(ctx, effectivePool); found {
			res, err := s.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
				Pool: effectivePool, StickyMachine: machine.ID, AllowedMachines: []string{machine.ID},
			}, s.lang(ctx))
			if err != nil {
				return nil, err
			}
			if res.Kind == proto.ExecutionPoolNode {
				if res.Saturated || res.Verdict.Level == proto.CombinationBlocked || res.Machine != machine.ID {
					return nil, sessiontree.ErrConcurrencyExceeded
				}
				pool = &res
			}
		}
	}
	return pool, nil
}

func (s *Service) launchDormantProject(ctx context.Context, machine Device, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	pool, err := s.projectManagerPool(ctx, machine, node)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	st := s.sessionTreeStore()
	target := newStartSessionID()
	res := assistantwire.SessionTreeLaunchReservation{
		OperationID: sessionTreeOperationID(node.MachineID, node.SessionID, target),
		Target:      wireids.SessionID(target), Brief: node.Description,
	}
	claimed, err := st.SessionTreeClaimResume(ctx, node, s.sessionTreeRuntimeConfig(ctx).MaxLiveChildrenPerMachine, res)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	planned := claimed
	planned.Workspace.Path = cmp.Or(planned.Workspace.Path, machine.Home)
	op := assistantwire.SessionTreeLaunchOperation{
		OperationID: res.OperationID, MachineID: wireids.MachineID(node.MachineID), SessionID: wireids.SessionID(node.SessionID),
		Target: res.Target, Phase: assistantwire.SessionTreeLaunchReserved,
	}
	started, err := s.dispatchReservedSessionTreeLaunch(ctx, machine, claimed, planned, proto.SessionTreeSpawnRequest{}, pool, op)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	s.syncSessionTreeFoldLink(started)
	s.broadcastSessionTreeChanged(ctx)
	return started, nil
}

// deliverProjectReport sends a recorded report to the closest project manager.
func (s *Service) deliverProjectReport(ctx context.Context, child proto.SessionTreeNode, ev proto.SessionTreeEvent, text string) bool {
	if ev.Kind != proto.SessionTreeEventReport && ev.Kind != proto.SessionTreeEventErrorFinal {
		return false
	}
	project, err := s.projectReportDestination(ctx, child)
	if err != nil {
		s.logf("project report route: %v", err)
		return true
	}
	if project.ProjectID == "" {
		return false
	}
	s.sendProjectReport(ctx, child, project, ev, text)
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
		_, err = s.deliverAgentEvent(ctx, agentEvent{
			Machine: parentKey.MachineID, Session: parentKey.SessionID, Source: agentevent.SourceChildReport,
			Key: ev.EventKey, Body: text,
		})
	} else {
		p, loadErr := s.projectStore().GetProject(ctx, project.ProjectID)
		err = loadErr
		if err == nil {
			var manager proto.SessionTreeNode
			manager, err = s.activateProject(ctx, p)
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
		err = s.call(ctx, sessiontree.RuntimeMachine(node), DeviceSessionSendOnce, map[string]any{
			"session_id": node.ResumeHandle, "text": prompts.ProtectUserMessage(in.Text), "client_msg_id": in.ClientMessageID,
		}, nil)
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
		if n.Hibernated && n.ResumeHandle == "" {
			if live, found := s.nodeSession(key.MachineID, key.SessionID); found && readyRegisteredSession(live) {
				if err := s.sessionTreeStore().SessionTreeObserveRegisteredSessions(ctx, key.MachineID, []string{key.SessionID}); err != nil {
					s.logf("observe filed tree session: %v", err)
				}
			}
		}
	}
}
