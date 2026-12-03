package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// projectAgentScope returns the caller's subtree when it belongs to a project.
// The canonical node and current runtime handle both address the same session.
func (s *Service) projectAgentScope(ctx context.Context) (map[sessiontree.NodeKey]bool, error) {
	caller, _ := ctx.Value(toolCallerKey{}).(toolCaller)
	if caller.machine == "" || caller.conversation == "" {
		return nil, nil
	}
	node, err := s.projectSessionNode(ctx, caller.machine, caller.conversation)
	if err != nil || node == nil || node.Depth == 0 {
		return nil, err
	}
	store := s.projectStore()
	key := sessiontree.KeyOf(*node)
	membership, err := s.effectiveSessionProjects(ctx, store, []sessiontree.NodeKey{key}, []proto.SessionTreeNode{*node}, nil, nil)
	if err != nil || membership[key].ProjectID == "" {
		return nil, err
	}
	nodes, err := s.sessionTreeStore().SessionTreeListByRoot(ctx, node.RootMachineID, node.RootSessionID)
	if err != nil {
		return nil, err
	}
	keys, err := sessiontree.CollectSubtreeKeys(nodes, key)
	if err != nil {
		return nil, err
	}
	allowed := make(map[sessiontree.NodeKey]bool, len(keys))
	for _, k := range keys {
		k.MachineID = s.canonical(k.MachineID)
		allowed[k] = true
	}
	for _, n := range nodes {
		machine := s.canonical(n.MachineID)
		if n.ResumeHandle != "" && allowed[sessiontree.NodeKey{MachineID: machine, SessionID: n.SessionID}] {
			allowed[sessiontree.NodeKey{MachineID: s.canonical(sessiontree.RuntimeMachine(n)), SessionID: n.ResumeHandle}] = true
		}
	}
	return allowed, nil
}

func (s *Service) projectSendRefusal(ctx context.Context, machine, session string) error {
	scope, err := s.projectAgentScope(ctx)
	if err != nil {
		return err
	}
	if scope != nil && !scope[sessiontree.NodeKey{MachineID: s.canonical(machine), SessionID: session}] {
		return i18n.Err("project.outside_session_scope")
	}
	return nil
}

func (s *Service) projectToolRefusal(ctx context.Context, machine, session, tool string) error {
	switch tool {
	case "agent_start", "task_spawn", "task_plan", "conversation_new", "message_send":
	default:
		return nil
	}
	if machine == "" || session == "" {
		return nil
	}
	node, err := s.projectSessionNode(ctx, machine, session)
	if err != nil || node == nil || node.Depth == 0 {
		return err
	}
	if node.Kind == proto.SessionTreeKindProject && node.ResumeHandle == session && s.isLeader(ctx, session) && tool != "message_send" {
		return nil
	}
	key := sessiontree.KeyOf(*node)
	projects, err := s.effectiveSessionProjects(ctx, s.projectStore(), []sessiontree.NodeKey{key}, []proto.SessionTreeNode{*node}, nil, nil)
	if err != nil || projects[key].ProjectID == "" {
		return err
	}
	if tool == "message_send" {
		if !node.Policy.AllowOutbound {
			return i18n.Err("project.outside_session_scope")
		}
		return nil
	}
	return i18n.Err("project.use_tree_spawn")
}
