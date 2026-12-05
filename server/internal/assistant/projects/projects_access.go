package projects

import (
	"context"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func (c *Component) projectSendRefusal(ctx context.Context, machine, session string) error {
	return c.host.CheckToolSessionReference(ctx, machine, session, sessiontree.ReferenceMessage)
}

func (c *Component) projectToolRefusal(ctx context.Context, machine, session, tool string) error {
	switch tool {
	case "agent_start", "task_spawn", "task_plan", "conversation_new", "message_send":
	default:
		return nil
	}
	if machine == "" || session == "" {
		return nil
	}
	node, err := c.projectSessionNode(ctx, machine, session)
	if err != nil || node == nil || node.Depth == 0 {
		return err
	}
	if c.host.LeadsProjectNode(ctx, c.host.ReferenceKey(machine, session), *node) {
		return nil // a project's manager starts and sends as the Assistant does
	}
	key := sessiontree.KeyOf(*node)
	projects, err := c.effectiveSessionProjects(ctx, c.projectStore(), []sessiontree.NodeKey{key}, []proto.SessionTreeNode{*node}, nil, nil)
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
