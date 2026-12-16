package projects

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func (c *Component) isActiveProjectLeader(ctx context.Context, caller sessiontree.NodeKey) bool {
	_, ok := c.activeLeaderProject(ctx, caller)
	return ok
}

// activeLeaderProject is the id of the active project caller manages, and whether it manages one. The id is "" when
// the manages edge names a project session no stored project anchors.
func (c *Component) activeLeaderProject(ctx context.Context, caller sessiontree.NodeKey) (string, bool) {
	if caller.SessionID == "" {
		return "", false
	}
	leaderDir := strings.TrimSpace(c.host.LeaderDirectionID(ctx, caller.SessionID))
	retiredNodes := map[string]bool{}
	projectOfNode := map[string]string{}
	projects, err := c.projectStore().ListProjects(ctx)
	if err == nil {
		for _, p := range projects {
			pn := projectNodeKey(p.NodeKey)
			if retiredProject(p) {
				if pn.SessionID != "" {
					retiredNodes[pn.SessionID] = true
				}
				continue
			}
			if pn.SessionID != "" {
				projectOfNode[pn.SessionID] = string(p.ID)
			}
			dirID := strings.TrimSpace(p.MasterDirectionID.String())
			if dirID == "" || dirID == pn.SessionID {
				continue
			}
			if caller.SessionID == dirID || (leaderDir != "" && leaderDir == dirID) {
				return string(p.ID), true
			}
			if d, exists, derr := c.host.DirectionSnapshot(ctx, dirID); derr == nil && exists && !d.outside &&
				d.sessionID != "" && d.sessionID == caller.SessionID {
				return string(p.ID), true
			}
		}
	}
	g := c.host.Graph()
	if g == nil {
		return "", false
	}
	conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnManages})
	if err != nil {
		return "", false
	}
	for _, conn := range conns {
		if conn.Dst.Kind != nodegraphwire.KindSession {
			continue
		}
		dstSession := string(conn.Dst.Entity)
		if retiredNodes[dstSession] {
			continue
		}
		if conn.Src.Kind == nodegraphwire.KindSession && string(conn.Src.Entity) == caller.SessionID && caller.SessionID != dstSession {
			return projectOfNode[dstSession], true
		}
		if _, dirID, ok := nodegraph.UnmarshalManagesMeta(conn.Meta); ok && dirID != "" && dirID != dstSession &&
			(dirID == caller.SessionID || (leaderDir != "" && leaderDir == dirID)) {
			return projectOfNode[dstSession], true
		}
	}
	return "", false
}

func (c *Component) leadsProjectNode(ctx context.Context, caller sessiontree.NodeKey, node proto.SessionTreeNode) bool {
	if node.Kind != proto.SessionTreeKindProject {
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
	leaderDir := strings.TrimSpace(c.host.LeaderDirectionID(ctx, caller.SessionID))
	for _, conn := range conns {
		if conn.Src.Kind == nodegraphwire.KindSession && string(conn.Src.Entity) == caller.SessionID && caller.SessionID != node.SessionID {
			if node.ResumeHandle == "" || node.ResumeHandle == caller.SessionID ||
				c.host.PhysicalSameMachine(caller.MachineID, node.MachineID) ||
				c.host.PhysicalSameMachine(caller.MachineID, sessiontree.RuntimeMachine(node)) ||
				string(conn.Src.Scope) == "" || string(conn.Src.Scope) == "assistant" ||
				c.host.PhysicalSameMachine(caller.MachineID, string(conn.Src.Scope)) {
				return true
			}
		}
		if _, dirID, ok := nodegraph.UnmarshalManagesMeta(conn.Meta); ok && dirID != "" && dirID != node.SessionID &&
			(dirID == caller.SessionID || (leaderDir != "" && leaderDir == dirID)) {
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
	caller := sessiontree.NodeKey{
		MachineID: c.host.Canonical(strings.TrimSpace(machine)),
		SessionID: strings.TrimSpace(session),
	}
	if c.isActiveProjectLeader(ctx, caller) {
		return nil // a project's manager starts and sends as the Assistant does
	}
	node, err := c.projectSessionNode(ctx, machine, session)
	if err != nil || node == nil || node.Depth == 0 {
		return err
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
