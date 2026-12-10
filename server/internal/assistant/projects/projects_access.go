package projects

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func (c *Component) leadsProjectNode(ctx context.Context, caller sessiontree.NodeKey, node proto.SessionTreeNode) bool {
	if node.Kind != proto.SessionTreeKindProject || node.ResumeHandle == "" || node.ResumeHandle != caller.SessionID {
		return false
	}
	if !c.host.PhysicalSameMachine(caller.MachineID, node.MachineID) && !c.host.PhysicalSameMachine(caller.MachineID, sessiontree.RuntimeMachine(node)) {
		return false
	}
	g := c.host.Graph()
	if g == nil {
		return false
	}
	dst := nodegraphwire.SessionNodeID(node.MachineID, node.SessionID)
	conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Dst: &dst, Kind: nodegraphwire.ConnManages})
	if err != nil {
		return false
	}
	for _, conn := range conns {
		if conn.Src.Kind == nodegraphwire.KindSession && string(conn.Src.Entity) == caller.SessionID {
			return true
		}
	}
	return false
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
	caller := sessiontree.NodeKey{
		MachineID: c.host.Canonical(strings.TrimSpace(machine)),
		SessionID: strings.TrimSpace(session),
	}
	if c.leadsProjectNode(ctx, caller, *node) {
		return nil // a project's manager starts and sends as the Assistant does
	}
	key := sessiontree.KeyOf(*node)
	projects, err := c.effectiveSessionProjects(ctx, c.projectStore(), []sessiontree.NodeKey{key}, []proto.SessionTreeNode{*node}, false, nil, nil)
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
