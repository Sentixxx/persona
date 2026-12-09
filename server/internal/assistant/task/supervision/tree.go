package supervision

import (
	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Node is a durable tree identity, its parent, and its supervision eligibility.
// The zero Node is invalid; NewNode never returns it and NewTree refuses it.
type Node struct {
	ref          agentref.Ref
	parent       opt.Option[agentref.Ref]
	role         Role
	availability Availability
}

// NewNode restores a node's topology without consulting any stored supervisor.
func NewNode(ref agentref.Ref, parent opt.Option[agentref.Ref], role Role, availability Availability) (out outcome.Of[Node, Fail]) {
	var noRef agentref.Ref
	if ref == noRef || role == (Role{}) || availability == (Availability{}) {
		return out.Err(invalid{newInvalids("supervision.node.invalid", "node")})
	}
	valid := true
	parent.Match(func(p agentref.Ref) { valid = p != noRef }, func() {})
	if !valid {
		return out.Err(invalid{newInvalids("supervision.parent.invalid", "parent")})
	}
	return out.Ok(Node{ref: ref, parent: parent, role: role, availability: availability})
}

// Tree is an immutable index of durable identities. The zero Tree is an empty tree.
// A missing parent or cycle is reported as broken topology by TreeSupervisor.
type Tree struct{ tree map[agentref.Ref]Node }

// NewTree copies nodes, refusing duplicate identities and invalid node values.
func NewTree(nodes []Node) (out outcome.Of[Tree, Fail]) {
	var noRef agentref.Ref
	index := make(map[agentref.Ref]Node, len(nodes))
	for _, n := range nodes {
		if n.ref == noRef {
			return out.Err(invalid{newInvalids("supervision.node.invalid", "node")})
		}
		if _, exists := index[n.ref]; exists {
			return out.Err(invalid{newInvalids("supervision.node.duplicate", "node")})
		}
		index[n.ref] = n
	}
	return out.Ok(Tree{tree: index})
}

// BoundNodes is the set of current delivery identities. The zero BoundNodes is unbound.
type BoundNodes struct{ boundNodes []agentref.Ref }

// NewBoundNodes copies execution bindings; order and duplicate bindings cannot
// affect the selected common ancestor.
func NewBoundNodes(refs []agentref.Ref) (out outcome.Of[BoundNodes, Fail]) {
	var noRef agentref.Ref
	copy := make([]agentref.Ref, 0, len(refs))
	seen := map[agentref.Ref]bool{}
	for _, ref := range refs {
		if ref == noRef {
			return out.Err(invalid{newInvalids("supervision.binding.invalid", "binding")})
		}
		if !seen[ref] {
			copy = append(copy, ref)
			seen[ref] = true
		}
	}
	return out.Ok(BoundNodes{boundNodes: copy})
}

// Resolution is the default supervisor or a reason none can be derived.
// The zero Resolution is invalid; TreeSupervisor constructs one and Accept refuses zero.
type Resolution struct {
	result     Result
	supervisor opt.Option[agentref.Ref]
}

// ResolutionVisitor receives the outcome and the optional durable identity.
type ResolutionVisitor interface {
	VisitResolution(Result, opt.Option[agentref.Ref])
}

// Accept visits the derivation without exposing mutable tree state.
func (r Resolution) Accept(v ResolutionVisitor) {
	if r.result == (Result{}) {
		defect.Raise("supervision.Resolution.Accept", "the zero Resolution")
	}
	v.VisitResolution(r.result, r.supervisor)
}

// TreeSupervisor chooses the nearest eligible assistant STRICTLY above every
// bound node. For several bindings this is their nearest common assistant
// ancestor, never an arbitrary binding's owner. Hibernation does not remove an
// identity; archived assistants are skipped while their ancestry is traversed.
// No Main fallback is invented for unbound, disjoint, or incomplete topology.
func TreeSupervisor(bound BoundNodes, tree Tree) (out outcome.Of[Resolution, Fail]) {
	if len(bound.boundNodes) == 0 {
		return out.Ok(Resolution{result: ResultUnbound()})
	}
	var common []agentref.Ref
	for i, ref := range bound.boundNodes {
		path, complete := ancestors(ref, tree)
		if !complete {
			return out.Ok(Resolution{result: ResultBrokenTree()})
		}
		if i == 0 {
			common = path
			continue
		}
		kept := make([]agentref.Ref, 0, len(common))
		for _, candidate := range common {
			for _, ancestor := range path {
				if candidate.IsSame(ancestor) {
					kept = append(kept, candidate)
					break
				}
			}
		}
		common = kept
	}
	if len(common) > 0 {
		return out.Ok(Resolution{result: ResultChosen(), supervisor: opt.Some(common[0])})
	}
	if len(bound.boundNodes) == 1 {
		return out.Ok(Resolution{result: ResultNoAncestor()})
	}
	return out.Ok(Resolution{result: ResultNoCommonAncestor()})
}

func ancestors(ref agentref.Ref, tree Tree) ([]agentref.Ref, bool) {
	seen := map[agentref.Ref]bool{}
	var path []agentref.Ref
	first := true
	for {
		if seen[ref] {
			return nil, false
		}
		seen[ref] = true
		n, exists := tree.tree[ref]
		if !exists {
			return nil, false
		}
		if !first && n.role == RoleAssistant() && n.availability != AvailabilityArchived() {
			path = append(path, ref)
		}
		first = false
		if n.parent.IsNone() {
			return path, true
		}
		n.parent.Match(func(p agentref.Ref) { ref = p }, func() {})
	}
}
