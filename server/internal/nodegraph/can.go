package nodegraph

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

const maxPolicyWalk = 64

type handleReader interface {
	GetNodeByHandle(ctx context.Context, machine, handle string) (*nodegraphwire.Node, error)
}

func unverifiedDecision(blocker nodegraphwire.NodeID) nodegraphwire.Decision {
	cp := blocker
	return nodegraphwire.Decision{
		Allowed: false,
		Reason:  "unverified",
		Blocker: &cp,
		Code:    "unverified",
	}
}

func lookupSessionNode(ctx context.Context, r Reader, id nodegraphwire.NodeID, allowHandleFallback bool) (*nodegraphwire.Node, error) {
	node, err := r.GetNode(ctx, id)
	if err != nil {
		return nil, err
	}
	if node == nil && id.Kind == nodegraphwire.KindSession && sessiontree.IsProjectSessionID(string(id.Entity)) && id.Scope != "assistant" {
		node, err = r.GetNode(ctx, nodegraphwire.SessionNodeID("assistant", string(id.Entity)))
		if err != nil {
			return nil, err
		}
	}
	if node == nil && allowHandleFallback && id.Kind == nodegraphwire.KindSession {
		node, err = lookupNodeByHandle(ctx, r, string(id.Scope), string(id.Entity))
		if err != nil {
			return nil, err
		}
	}
	return node, nil
}

func lookupNodeByHandle(ctx context.Context, r Reader, machine, handle string) (*nodegraphwire.Node, error) {
	if hr, ok := r.(handleReader); ok {
		return hr.GetNodeByHandle(ctx, machine, handle)
	}
	if handle == "" {
		return nil, nil
	}
	nodes, err := r.ListNodes(ctx, nodegraphwire.NodeFilter{})
	if err != nil {
		return nil, err
	}
	var best *nodegraphwire.Node
	var bestSession proto.SessionTreeNode
	for i := range nodes {
		gn := nodes[i]
		tn, ok := SessionTreeNodeFromGraphNode(gn)
		if !ok || tn.ResumeHandle != handle {
			continue
		}
		if machine != "" && tn.MachineID != machine && sessiontree.RuntimeMachine(tn) != machine &&
			!(tn.MachineID == "assistant" && tn.Kind == proto.SessionTreeKindProject && tn.RootMachineID == machine) {
			continue
		}
		if best == nil || tn.UpdatedAt.After(bestSession.UpdatedAt) || (tn.UpdatedAt.Equal(bestSession.UpdatedAt) && tn.SessionID < bestSession.SessionID) {
			cp := cloneNode(gn)
			best = &cp
			bestSession = tn
		}
	}
	return best, nil
}

func parentHopOf(ctx context.Context, r Reader, node nodegraphwire.Node) (parent nodegraphwire.NodeID, hasParent bool, invalidRef bool, err error) {
	conns, err := r.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &node.ID, Kind: nodegraphwire.ConnParent})
	if err != nil {
		return nodegraphwire.NodeID{}, false, false, err
	}
	if len(conns) > 0 {
		return conns[0].Dst, true, false, nil
	}
	if tn, ok := SessionTreeNodeFromGraphNode(node); ok {
		pm := strings.TrimSpace(tn.ParentMachineID)
		ps := strings.TrimSpace(tn.ParentSessionID)
		if pm == "" && ps == "" {
			return nodegraphwire.NodeID{}, false, false, nil
		}
		if pm == "" || ps == "" {
			return nodegraphwire.NodeID{}, true, true, nil
		}
		return nodegraphwire.SessionNodeID(pm, ps), true, false, nil
	}
	if rawParent := strings.TrimSpace(node.Labels["parent"]); rawParent != "" {
		pid, perr := nodegraphwire.ParseNodeID(rawParent)
		if perr != nil {
			return nodegraphwire.NodeID{}, true, true, nil
		}
		return pid, true, false, nil
	}
	return nodegraphwire.NodeID{}, false, false, nil
}

func nodeAllowsOutbound(node nodegraphwire.Node) bool {
	if tn, ok := SessionTreeNodeFromGraphNode(node); ok {
		return tn.Policy.AllowOutbound
	}
	return node.Labels["allow_outbound"] == "true"
}

func nodeAllowsWrite(node nodegraphwire.Node) (allowWrite, autoCommit bool) {
	if tn, ok := SessionTreeNodeFromGraphNode(node); ok {
		return tn.Policy.AllowWrite, tn.Workspace.AutoCommit
	}
	allowWrite = node.Labels["allow_write"] == "true"
	autoCommit = node.Labels["auto_commit"] == "true"
	return allowWrite, autoCommit
}

func evaluateOutboundWrite(ctx context.Context, r Reader, src, _ nodegraphwire.NodeID) (nodegraphwire.Decision, error) {
	if src.IsZero() || src.Kind != nodegraphwire.KindSession || src.Scope == "" || src.Entity == "" {
		return nodegraphwire.Decision{Allowed: true}, nil
	}
	cur := src
	node, err := lookupSessionNode(ctx, r, cur, true)
	if err != nil {
		return unverifiedDecision(cur), nil
	}
	if node == nil {
		// Outside any governed session tree: keep existing behavior.
		return nodegraphwire.Decision{Allowed: true}, nil
	}
	if !node.ID.IsZero() {
		cur = node.ID
	}

	allowed := true
	var blocker *nodegraphwire.NodeID
	seen := make(map[nodegraphwire.NodeID]bool)
	for range maxPolicyWalk {
		if seen[cur] {
			return unverifiedDecision(cur), nil
		}
		seen[cur] = true
		if !nodeAllowsOutbound(*node) && allowed {
			allowed = false
			cp := cur
			blocker = &cp
		}
		nextID, hasParent, invalidRef, err := parentHopOf(ctx, r, *node)
		if err != nil || invalidRef {
			return unverifiedDecision(cur), nil
		}
		if !hasParent {
			if !allowed {
				return nodegraphwire.Decision{
					Allowed: false,
					Reason:  "policy",
					Blocker: blocker,
					Code:    "outbound_policy",
				}, nil
			}
			return nodegraphwire.Decision{Allowed: true}, nil
		}
		cur = nextID
		nextNode, err := lookupSessionNode(ctx, r, nextID, false)
		if err != nil || nextNode == nil {
			return unverifiedDecision(cur), nil
		}
		node = nextNode
	}
	return unverifiedDecision(cur), nil
}

func evaluateWorkspaceWrite(ctx context.Context, r Reader, src, dst nodegraphwire.NodeID) (nodegraphwire.Decision, error) {
	if src.IsZero() || src.Kind != nodegraphwire.KindSession || src.Scope == "" || src.Entity == "" {
		cp := src
		return nodegraphwire.Decision{
			Allowed: false,
			Reason:  sessiontree.ErrInvalidRef.Error(),
			Blocker: &cp,
			Code:    "invalid_ref",
		}, nil
	}
	srcNode, err := lookupSessionNode(ctx, r, src, true)
	if err != nil {
		return unverifiedDecision(src), nil
	}
	if srcNode == nil {
		cp := src
		return nodegraphwire.Decision{
			Allowed: false,
			Reason:  sessiontree.ErrNodeNotFound.Error(),
			Blocker: &cp,
			Code:    "node_not_found",
		}, nil
	}

	cur := srcNode.ID
	node := srcNode
	seen := make(map[nodegraphwire.NodeID]bool)
	for range maxPolicyWalk {
		if seen[cur] {
			return unverifiedDecision(cur), nil
		}
		seen[cur] = true
		allowWrite, autoCommit := nodeAllowsWrite(*node)
		if autoCommit {
			cp := cur
			return nodegraphwire.Decision{
				Allowed: false,
				Reason:  sessiontree.ErrAutoCommitForbidden.Error(),
				Blocker: &cp,
				Code:    "auto_commit_forbidden",
			}, nil
		}
		if !allowWrite {
			cp := cur
			return nodegraphwire.Decision{
				Allowed: false,
				Reason:  sessiontree.ErrPolicyEscalation.Error(),
				Blocker: &cp,
				Code:    "write_not_allowed",
			}, nil
		}
		nextID, hasParent, invalidRef, err := parentHopOf(ctx, r, *node)
		if err != nil || invalidRef {
			return unverifiedDecision(cur), nil
		}
		if !hasParent {
			break
		}
		cur = nextID
		nextNode, err := lookupSessionNode(ctx, r, nextID, false)
		if err != nil || nextNode == nil {
			return unverifiedDecision(cur), nil
		}
		node = nextNode
		if len(seen) >= maxPolicyWalk {
			return unverifiedDecision(cur), nil
		}
	}

	srcTN, hasTN := SessionTreeNodeFromGraphNode(*srcNode)
	isChild := false
	if hasTN {
		isChild = srcTN.Depth > 0
	} else {
		_, hasParent, _, _ := parentHopOf(ctx, r, *srcNode)
		isChild = hasParent
	}

	wsConns, err := r.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &srcNode.ID, Kind: nodegraphwire.ConnWorkspace})
	if err != nil {
		return unverifiedDecision(srcNode.ID), nil
	}
	targetSpecified := !dst.IsZero() && dst.Entity != ""
	if targetSpecified && dst.Kind != nodegraphwire.KindWorktree {
		cp := srcNode.ID
		return nodegraphwire.Decision{
			Allowed: false,
			Reason:  sessiontree.ErrWorkspaceViolation.Error(),
			Blocker: &cp,
			Code:    "workspace_violation",
		}, nil
	}
	matchedWriteConn := false
	for _, conn := range wsConns {
		if targetSpecified && conn.Dst != dst {
			continue
		}
		if ws, ok := UnmarshalWorkspaceMeta(conn.Meta); ok && ws.AutoCommit {
			cp := srcNode.ID
			return nodegraphwire.Decision{
				Allowed: false,
				Reason:  sessiontree.ErrAutoCommitForbidden.Error(),
				Blocker: &cp,
				Code:    "auto_commit_forbidden",
			}, nil
		}
		if len(conn.Perms) > 0 && !slices.Contains(conn.Perms, nodegraphwire.PermWrite) {
			cp := srcNode.ID
			return nodegraphwire.Decision{
				Allowed: false,
				Reason:  sessiontree.ErrWorkspaceViolation.Error(),
				Blocker: &cp,
				Code:    "workspace_violation",
			}, nil
		}
		if isChild {
			if ws, ok := UnmarshalWorkspaceMeta(conn.Meta); ok && ws.Mode != "" && ws.Mode != proto.WorkspaceModeIsolatedWorktree {
				cp := srcNode.ID
				return nodegraphwire.Decision{
					Allowed: false,
					Reason:  sessiontree.ErrWorkspaceViolation.Error(),
					Blocker: &cp,
					Code:    "workspace_violation",
				}, nil
			}
		}
		if targetSpecified && conn.Dst == dst && slices.Contains(conn.Perms, nodegraphwire.PermWrite) {
			matchedWriteConn = true
		}
	}
	if targetSpecified && !matchedWriteConn {
		cp := srcNode.ID
		return nodegraphwire.Decision{
			Allowed: false,
			Reason:  sessiontree.ErrWorkspaceViolation.Error(),
			Blocker: &cp,
			Code:    "workspace_violation",
		}, nil
	}

	if !dst.IsZero() && dst.Kind == nodegraphwire.KindWorktree && dst.Entity != "" {
		wtNode, err := r.GetNode(ctx, dst)
		if err != nil {
			return unverifiedDecision(srcNode.ID), nil
		}
		if wtNode != nil {
			if wtNode.Labels["auto_commit"] == "true" {
				cp := srcNode.ID
				return nodegraphwire.Decision{
					Allowed: false,
					Reason:  sessiontree.ErrAutoCommitForbidden.Error(),
					Blocker: &cp,
					Code:    "auto_commit_forbidden",
				}, nil
			}
			if isChild && wtNode.Labels["mode"] != "" && wtNode.Labels["mode"] != string(proto.WorkspaceModeIsolatedWorktree) {
				cp := srcNode.ID
				return nodegraphwire.Decision{
					Allowed: false,
					Reason:  sessiontree.ErrWorkspaceViolation.Error(),
					Blocker: &cp,
					Code:    "workspace_violation",
				}, nil
			}
		}
	}

	if isChild {
		mode := proto.WorkspaceMode(srcNode.Labels["workspace_mode"])
		var baseCWD string
		if hasTN {
			mode = srcTN.Workspace.Mode
			baseCWD = strings.TrimSpace(srcTN.Workspace.BaseCWD)
		}
		if mode != proto.WorkspaceModeIsolatedWorktree {
			cp := srcNode.ID
			return nodegraphwire.Decision{
				Allowed: false,
				Reason:  sessiontree.ErrWorkspaceViolation.Error(),
				Blocker: &cp,
				Code:    "workspace_violation",
			}, nil
		}
		if !dst.IsZero() && dst.Kind == nodegraphwire.KindWorktree && dst.Entity != "" {
			wtPath := cmp.Or(strings.TrimSpace(string(dst.Entity)), strings.TrimSpace(srcTN.Workspace.Path))
			if baseCWD != "" && wtPath != "" && proto.NodeClean(wtPath) == proto.NodeClean(baseCWD) {
				cp := srcNode.ID
				return nodegraphwire.Decision{
					Allowed: false,
					Reason:  sessiontree.ErrWorkspaceViolation.Error(),
					Blocker: &cp,
					Code:    "workspace_violation",
				}, nil
			}
		}
	}

	return nodegraphwire.Decision{Allowed: true}, nil
}

// Verify follows the grants in order against one graph snapshot and clock reading.
func (g *MemGraph) Verify(ctx context.Context, auth Authority) (Decision, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return Decision{}, err
	}
	return verifyGrantChain(auth, g.st.conns, g.graphNow())
}

func verifyGrantChain(auth Authority, edges map[ConnectionID]Connection, now time.Time) (Decision, error) {
	if auth.ExpiresAt != nil && !now.Before(*auth.ExpiresAt) {
		return Decision{Code: "expired", Reason: "grant expired"}, ErrExpired
	}
	if auth.Principal.IsZero() || auth.Target.IsZero() || len(auth.Chain) == 0 {
		return Decision{Code: "invalid_chain"}, nil
	}
	current := auth.Principal
	var bound []Perm
	for i, hop := range auth.Chain {
		edge, ok := edges[hop.Edge]
		if !ok {
			return Decision{Code: "revoked", Reason: "grant edge was removed"}, ErrNotFound
		}
		if edge.Src != current {
			return Decision{Code: "invalid_chain"}, nil
		}
		if Epoch(edge.Epoch) != hop.Epoch {
			return Decision{Code: "fenced", Reason: "grant epoch changed"}, ErrFenced
		}
		if !connAlive(edge, now) {
			return Decision{Code: "expired", Reason: "grant expired"}, ErrExpired
		}
		if i > 0 && !permissionsContain(bound, edge.Perms) {
			return Decision{Code: "permission_escalation"}, nil
		}
		current, bound = edge.Dst, edge.Perms
	}
	if current != auth.Target {
		return Decision{Code: "invalid_chain"}, nil
	}
	if !permissionsContain(bound, auth.Perms) {
		return Decision{Code: "permission_escalation"}, nil
	}
	required := permissionForAction(auth.Action)
	if required == "" || !slices.Contains(auth.Perms, required) {
		return Decision{Code: "permission_denied"}, nil
	}
	return Decision{Allowed: true, Authority: new(cloneAuthority(auth))}, nil
}

func cloneAuthority(a Authority) Authority {
	a.Chain = slices.Clone(a.Chain)
	a.Perms = slices.Clone(a.Perms)
	a.ExpiresAt = copyTime(a.ExpiresAt)
	return a
}

func permissionsContain(bound, requested []Perm) bool {
	for _, p := range requested {
		if !slices.Contains(bound, p) {
			return false
		}
	}
	return true
}

func permissionForAction(action Action) Perm {
	switch action {
	case nodegraphwire.ActionRead:
		return nodegraphwire.PermRead
	case nodegraphwire.ActionMessage, nodegraphwire.ActionReport:
		return nodegraphwire.PermMessage
	case nodegraphwire.ActionWorkspaceWrite:
		return nodegraphwire.PermWrite
	case nodegraphwire.ActionOutboundWrite:
		return nodegraphwire.PermOutbound
	case nodegraphwire.ActionManage, nodegraphwire.ActionSpawn:
		return nodegraphwire.PermManage
	}
	return ""
}
