package sessiontree

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionReferencePolicy(t *testing.T) {
	root := NodeKey{"one", "root"}
	branch := NodeKey{"one", "branch"}
	sibling := NodeKey{"two", "sibling"}
	leaf := NodeKey{"two", "leaf"}
	cousin := NodeKey{"one", "cousin"}
	outside := NodeKey{"one", "outside"}
	resumed := NodeKey{"two", "resumed"}
	nodes := []proto.SessionTreeNode{
		{MachineID: root.MachineID, SessionID: root.SessionID},
		{MachineID: branch.MachineID, SessionID: branch.SessionID, ParentMachineID: root.MachineID, ParentSessionID: root.SessionID, Depth: 1},
		{MachineID: sibling.MachineID, SessionID: sibling.SessionID, ParentMachineID: root.MachineID, ParentSessionID: root.SessionID, Depth: 1},
		{MachineID: leaf.MachineID, SessionID: leaf.SessionID, ParentMachineID: branch.MachineID, ParentSessionID: branch.SessionID, ResumeHandle: resumed.SessionID, Depth: 2},
		{MachineID: cousin.MachineID, SessionID: cousin.SessionID, ParentMachineID: sibling.MachineID, ParentSessionID: sibling.SessionID, Depth: 2},
	}
	tree := NewReferenceTree(nodes)
	for _, tc := range []struct {
		name              string
		from, to          NodeKey
		action            ReferenceAction
		allowlist, grants []NodeKey
		want              ReferenceDecision
	}{
		{"read descendant", root, leaf, ReferenceRead, nil, nil, ReferenceAllowed},
		{"message resumed descendant", root, resumed, ReferenceMessage, nil, nil, ReferenceAllowed},
		{"spawn under descendant", root, leaf, ReferenceSpawn, nil, nil, ReferenceAllowed},
		{"read parent", leaf, branch, ReferenceRead, nil, nil, ReferenceAncestor},
		{"message parent", resumed, branch, ReferenceMessage, nil, nil, ReferenceAncestor},
		{"report to parent", leaf, branch, ReferenceReport, nil, nil, ReferenceAllowed},
		{"report to grandparent", leaf, root, ReferenceReport, nil, nil, ReferenceReportParent},
		{"read sibling by default", branch, sibling, ReferenceRead, nil, nil, ReferenceHidden},
		{"read cousin by default", leaf, cousin, ReferenceRead, nil, nil, ReferenceHidden},
		{"read allowed sibling", branch, sibling, ReferenceRead, []NodeKey{sibling}, nil, ReferenceAllowed},
		{"message allowed sibling", branch, sibling, ReferenceMessage, []NodeKey{sibling}, nil, ReferenceAllowed},
		{"spawn under allowed sibling", branch, sibling, ReferenceSpawn, []NodeKey{sibling}, nil, ReferenceSpawnDescendant},
		{"ignore stale cousin allowlist", leaf, cousin, ReferenceMessage, []NodeKey{cousin}, nil, ReferenceHidden},
		{"read user quote", leaf, outside, ReferenceRead, nil, []NodeKey{outside}, ReferenceAllowed},
		{"read sibling quote", branch, sibling, ReferenceRead, nil, []NodeKey{sibling}, ReferenceAllowed},
		{"message sibling quote", branch, sibling, ReferenceMessage, nil, []NodeKey{sibling}, ReferenceReadOnly},
		{"read cousin quote", leaf, cousin, ReferenceRead, nil, []NodeKey{cousin}, ReferenceAllowed},
		{"message cousin quote", leaf, cousin, ReferenceMessage, nil, []NodeKey{cousin}, ReferenceReadOnly},
		{"parent quote still denied", leaf, branch, ReferenceRead, nil, []NodeKey{branch}, ReferenceAncestor},
		{"grandparent quote still denied", resumed, root, ReferenceRead, nil, []NodeKey{root}, ReferenceAncestor},
		{"message user quote", leaf, outside, ReferenceMessage, nil, []NodeKey{outside}, ReferenceReadOnly},
		{"spawn under user quote", leaf, outside, ReferenceSpawn, nil, []NodeKey{outside}, ReferenceSpawnDescendant},
		{"outside tree unchanged", outside, leaf, ReferenceMessage, nil, nil, ReferenceAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CanReference(tree, tc.from, tc.to, tc.action, tc.allowlist, tc.grants); got != tc.want {
				t.Errorf("decision %v, want %v", got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name                 string
		actor, child, target NodeKey
		want                 ReferenceDecision
	}{
		{"parent", root, branch, sibling, ReferenceAllowed},
		{"user", NodeKey{}, branch, sibling, ReferenceAllowed},
		{"child cannot widen its own list", branch, branch, sibling, ReferenceAllowlistParent},
		{"child cannot gain a cousin", branch, leaf, cousin, ReferenceAllowlistSibling},
		{"user cannot give a cousin through the allowlist", NodeKey{}, leaf, cousin, ReferenceAllowlistSibling},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ValidateReferenceAllowlist(tree, tc.actor, tc.child, []NodeKey{tc.target}); got != tc.want {
				t.Errorf("decision %v, want %v", got, tc.want)
			}
		})
	}
}
