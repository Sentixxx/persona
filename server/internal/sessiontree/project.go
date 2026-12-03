package sessiontree

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// IsProjectSessionID identifies the namespace reserved for durable project nodes.
func IsProjectSessionID(id string) bool {
	return strings.HasPrefix(id, "pn_")
}

// NearestProject walks the same edges used to project or route sessions.
// A locked hold-out ends the walk before checking the node's ancestors.
func NearestProject(start NodeKey, parents map[NodeKey]NodeKey, projects, heldOut map[NodeKey]bool) (NodeKey, bool) {
	seen := make(map[NodeKey]bool)
	for key := start; key.SessionID != "" && !seen[key]; key = parents[key] {
		if heldOut[key] {
			return NodeKey{}, true
		}
		if projects[key] {
			return key, false
		}
		seen[key] = true
	}
	return NodeKey{}, false
}

// ResolveNode prefers a durable identity across known machine aliases before trying live handles.
func ResolveNode(keys []NodeKey, lookup func(NodeKey, bool) (*proto.SessionTreeNode, error)) (*proto.SessionTreeNode, error) {
	var observed *proto.SessionTreeNode
	for _, byHandle := range [...]bool{false, true} {
		for _, key := range keys {
			if key.MachineID == "" || key.SessionID == "" {
				continue
			}
			node, err := lookup(key, byHandle)
			if err != nil {
				return nil, err
			}
			if node != nil && !node.Observed {
				return node, nil
			}
			if observed == nil {
				observed = node
			}
		}
	}
	return observed, nil
}

// RuntimeMachine locates a node's process. A dormant project registered before
// Main was placed can use Main's computer while keeping its durable address.
func RuntimeMachine(node proto.SessionTreeNode) string {
	if node.RuntimeMachine != "" {
		return node.RuntimeMachine.String()
	}
	if IsProjectSessionID(node.SessionID) && node.MachineID == "assistant" {
		if node.RootMachineID == "assistant" {
			return ""
		}
		return node.RootMachineID
	}
	return node.MachineID
}
