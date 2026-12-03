package assistant

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/agentevent"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (s *Service) activateProject(ctx context.Context, p assistantwire.ProjectRecord) (proto.SessionTreeNode, error) {
	if p.Status != "active" {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	key := projectNodeKey(p.NodeKey)
	return s.SessionTreeResume(ctx, proto.SessionTreeResumeRequest{Machine: key.MachineID, Session: key.SessionID})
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

func (s *Service) launchDormantProject(ctx context.Context, machine Device, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	st := s.sessionTreeStore()
	nodes, err := st.SessionTreeListByRoot(ctx, node.RootMachineID, node.RootSessionID)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	effectivePool := sessiontree.ResolveEffectivePool(nodes, sessiontree.KeyOf(node), node.DefaultPool)
	var pool *proto.ExecutionPoolResolveResult
	if effectivePool != "" {
		if _, found := s.lookupEffectivePool(ctx, effectivePool); found {
			res, err := s.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
				Pool: effectivePool, StickyMachine: machine.ID, AllowedMachines: []string{machine.ID},
			}, s.lang(ctx))
			if err != nil {
				return proto.SessionTreeNode{}, err
			}
			if res.Kind == proto.ExecutionPoolNode {
				if res.Saturated || res.Verdict.Level == proto.CombinationBlocked || res.Machine != machine.ID {
					return proto.SessionTreeNode{}, sessiontree.ErrConcurrencyExceeded
				}
				pool = &res
			}
		}
	}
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
	key := sessiontree.KeyOf(child)
	projects, err := s.effectiveSessionProjects(ctx, s.projectStore(), []sessiontree.NodeKey{key}, []proto.SessionTreeNode{child}, nil, nil)
	if err != nil {
		s.logf("project report route: %v", err)
		return true
	}
	project := projects[key]
	if project.NodeKey == string(child.EntityRef()) {
		parent, err := s.sessionTreeStore().SessionTreeGet(ctx, child.ParentMachineID, child.ParentSessionID)
		if err != nil {
			s.logf("parent project report route: %v", err)
			return true
		}
		if parent == nil || parent.Kind != proto.SessionTreeKindProject {
			return false
		}
		parentKey := sessiontree.KeyOf(*parent)
		resolved, err := s.effectiveSessionProjects(ctx, s.projectStore(), []sessiontree.NodeKey{parentKey}, []proto.SessionTreeNode{*parent}, nil, nil)
		if err != nil {
			s.logf("parent project report route: %v", err)
			return true
		}
		project = resolved[parentKey]
	}
	if project.ProjectID == "" {
		return false
	}
	parentKey := projectNodeKey(project.NodeKey)
	if child.ParentEntityRef() != proto.EntityRef(project.NodeKey) {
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
				err = s.sendAgentEventText(ctx, manager.MachineID, manager.ResumeHandle, "tree-report:"+ev.EventKey, text)
			}
		}
	}
	if err != nil {
		s.logf("project report delivery %s: %v", project.NodeKey, err)
	}
	return true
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
		err = s.call(ctx, node.MachineID, DeviceSessionSendOnce, map[string]any{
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

func (s *Service) projectEventRuntime(ctx context.Context, machine, session string) (string, error) {
	if !sessiontree.IsProjectSessionID(session) {
		return session, nil
	}
	projects, err := s.projectStore().ListProjects(ctx)
	if err != nil {
		return "", err
	}
	ref := string(proto.SessionEntityRef(machine, session))
	for _, p := range projects {
		if p.NodeKey == ref {
			n, err := s.activateProject(ctx, p)
			return n.ResumeHandle, err
		}
	}
	return "", sessiontree.ErrNodeNotFound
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
