package sessiontree

import "strings"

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
