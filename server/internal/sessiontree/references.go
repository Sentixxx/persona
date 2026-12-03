package sessiontree

import (
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

type ReferenceAction = proto.SessionReferenceAction

const (
	ReferenceRead ReferenceAction = iota + 1
	ReferenceMessage
	ReferenceSpawn
	ReferenceReport
)

type ReferenceDecision = proto.SessionReferenceDecision

const (
	ReferenceAllowed ReferenceDecision = iota
	ReferenceHidden
	ReferenceAncestor
	ReferenceReportParent
	ReferenceSpawnDescendant
	ReferenceReadOnly
	ReferenceAllowlistParent
	ReferenceAllowlistSibling
)

func parentKey(node proto.SessionTreeNode) NodeKey {
	return NodeKey{node.ParentMachineID, node.ParentSessionID}
}

// ReferenceTree indexes the canonical and resumed addresses of a single tree.
type ReferenceTree struct {
	nodes    map[NodeKey]proto.SessionTreeNode
	aliases  map[NodeKey]NodeKey
	mainRoot NodeKey
}

func NewReferenceTree(nodes []proto.SessionTreeNode) ReferenceTree {
	tree := ReferenceTree{nodes: make(map[NodeKey]proto.SessionTreeNode, len(nodes)), aliases: make(map[NodeKey]NodeKey)}
	addAlias := func(alias, key NodeKey, node proto.SessionTreeNode) {
		if alias.MachineID == "" || alias.SessionID == "" || alias == key {
			return
		}
		if old, exists := tree.aliases[alias]; !exists || node.SuccessorRef == "" && tree.nodes[old].SuccessorRef != "" {
			tree.aliases[alias] = key
		}
	}
	for _, node := range nodes {
		key := KeyOf(node)
		tree.nodes[key] = node
		if node.ResumeHandle != "" {
			addAlias(NodeKey{key.MachineID, node.ResumeHandle}, key, node)
			if rm := RuntimeMachine(node); rm != "" && rm != key.MachineID {
				addAlias(NodeKey{rm, node.ResumeHandle}, key, node)
			}
		}
	}
	return tree
}

// WithMainRoot marks root as the Main Assistant project-tree root: Main can reference every
// descendant and unfiled session while still having no parent to report to, and children below
// Main still treat Main as a restricted ancestor.
func (tree ReferenceTree) WithMainRoot(root NodeKey) ReferenceTree {
	root = tree.canonical(root)
	if _, exists := tree.nodes[root]; exists {
		tree.mainRoot = root
	}
	return tree
}

// Canonical returns the durable node key for key (resolving live resume/runtime handles).
func (tree ReferenceTree) Canonical(key NodeKey) NodeKey {
	return tree.canonical(key)
}

func (tree ReferenceTree) canonical(key NodeKey) NodeKey {
	if _, exists := tree.nodes[key]; !exists {
		if canonical, ok := tree.aliases[key]; ok {
			return canonical
		}
	}
	return key
}

func (tree ReferenceTree) descendsFrom(key, ancestor NodeKey) bool {
	node, exists := tree.nodes[key]
	for range HardMaxDepth {
		if !exists || node.Depth == 0 {
			break
		}
		parent, ok := tree.nodes[parentKey(node)]
		if !ok || parent.Depth != node.Depth-1 {
			break
		}
		if KeyOf(parent) == ancestor {
			return true
		}
		node = parent
	}
	return false
}

// CanReference is the Session-to-Session gate. The spawn target is the node under which
// the new session would be created. An empty tree leaves callers outside a tree unrestricted.
func CanReference(tree ReferenceTree, from, to NodeKey, action ReferenceAction, allowlist, userGrants []NodeKey) ReferenceDecision {
	from, to = tree.canonical(from), tree.canonical(to)
	caller, inTree := tree.nodes[from]
	if !inTree {
		return ReferenceAllowed
	}
	if tree.mainRoot != (NodeKey{}) && from == tree.mainRoot {
		if action == ReferenceReport {
			return ReferenceReportParent
		}
		return ReferenceAllowed
	}

	switch action {
	case ReferenceReport:
		if _, exists := tree.nodes[to]; exists && caller.Depth > 0 && parentKey(caller) == to {
			return ReferenceAllowed
		}
		return ReferenceReportParent
	case ReferenceSpawn:
		if from == to || tree.descendsFrom(to, from) {
			return ReferenceAllowed
		}
		return ReferenceSpawnDescendant
	case ReferenceRead, ReferenceMessage:
		if from == to || tree.descendsFrom(to, from) {
			return ReferenceAllowed
		}
		if tree.descendsFrom(from, to) {
			return ReferenceAncestor
		}
		granted := slices.ContainsFunc(userGrants, func(key NodeKey) bool { return tree.canonical(key) == to })
		if action == ReferenceRead && granted {
			return ReferenceAllowed
		}
		if target, exists := tree.nodes[to]; exists && caller.Depth > 0 && parentKey(caller) == parentKey(target) &&
			slices.ContainsFunc(allowlist, func(key NodeKey) bool { return tree.canonical(key) == to }) &&
			tree.ancestorsCanReference(caller, to) {
			return ReferenceAllowed
		}
		if granted {
			return ReferenceReadOnly
		}
	}
	return ReferenceHidden
}

// ancestorsCanReference checks the entire current parent chain.
func (tree ReferenceTree) ancestorsCanReference(node proto.SessionTreeNode, target NodeKey) bool {
	for node.Depth > 0 {
		parent, exists := tree.nodes[parentKey(node)]
		if !exists || parent.Depth != node.Depth-1 || !tree.descendsFrom(target, KeyOf(parent)) {
			return false
		}
		node = parent
	}
	return true
}

// ValidateReferenceAllowlist authorizes a whole-list replacement against the current tree.
// An empty actor is reserved for the authenticated user at the API boundary.
func ValidateReferenceAllowlist(tree ReferenceTree, actor, child NodeKey, targets []NodeKey) ReferenceDecision {
	child = tree.canonical(child)
	node, exists := tree.nodes[child]
	if !exists || node.Depth == 0 || actor != (NodeKey{}) && tree.canonical(actor) != parentKey(node) {
		return ReferenceAllowlistParent
	}
	for _, target := range targets {
		target = tree.canonical(target)
		sibling, exists := tree.nodes[target]
		if !exists || target == child || parentKey(sibling) != parentKey(node) || !tree.ancestorsCanReference(node, target) {
			return ReferenceAllowlistSibling
		}
	}
	return ReferenceAllowed
}
