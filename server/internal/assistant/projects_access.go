package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func (s *Service) projectSendRefusal(ctx context.Context, machine, session string) error {
	return s.checkToolSessionReference(ctx, machine, session, sessiontree.ReferenceMessage)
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
