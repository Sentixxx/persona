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

func TestSessionReferenceProjectTreeAndMainRoot(t *testing.T) {
	main := NodeKey{"box", "main"}
	projA := NodeKey{"assistant", "pn_alpha"}
	mgrA := NodeKey{"box", "mgr-alpha"}
	projB := NodeKey{"assistant", "pn_beta"}
	mgrB := NodeKey{"box", "mgr-beta"}
	subProj := NodeKey{"assistant", "pn_sub"}
	mgrSub := NodeKey{"box", "mgr-sub"}
	workerA1 := NodeKey{"box", "worker-a1"}
	workerA2 := NodeKey{"box", "worker-a2"}
	workerB := NodeKey{"box", "worker-b"}
	unfiled := NodeKey{"other", "unfiled"}

	nodes := []proto.SessionTreeNode{
		{MachineID: main.MachineID, SessionID: main.SessionID, RootMachineID: main.MachineID, RootSessionID: main.SessionID, Depth: 0},
		{MachineID: projA.MachineID, SessionID: projA.SessionID, ParentMachineID: main.MachineID, ParentSessionID: main.SessionID, RootMachineID: main.MachineID, RootSessionID: main.SessionID, Kind: proto.SessionTreeKindProject, RuntimeMachine: "box", ResumeHandle: mgrA.SessionID, Depth: 1},
		{MachineID: projB.MachineID, SessionID: projB.SessionID, ParentMachineID: main.MachineID, ParentSessionID: main.SessionID, RootMachineID: main.MachineID, RootSessionID: main.SessionID, Kind: proto.SessionTreeKindProject, RuntimeMachine: "box", ResumeHandle: mgrB.SessionID, Depth: 1},
		{MachineID: subProj.MachineID, SessionID: subProj.SessionID, ParentMachineID: projA.MachineID, ParentSessionID: projA.SessionID, RootMachineID: main.MachineID, RootSessionID: main.SessionID, Kind: proto.SessionTreeKindProject, RuntimeMachine: "box", ResumeHandle: mgrSub.SessionID, Depth: 2},
		{MachineID: workerA1.MachineID, SessionID: workerA1.SessionID, ParentMachineID: projA.MachineID, ParentSessionID: projA.SessionID, RootMachineID: main.MachineID, RootSessionID: main.SessionID, Depth: 2},
		{MachineID: workerA2.MachineID, SessionID: workerA2.SessionID, ParentMachineID: projA.MachineID, ParentSessionID: projA.SessionID, RootMachineID: main.MachineID, RootSessionID: main.SessionID, Depth: 2},
		{MachineID: workerB.MachineID, SessionID: workerB.SessionID, ParentMachineID: projB.MachineID, ParentSessionID: projB.SessionID, RootMachineID: main.MachineID, RootSessionID: main.SessionID, Depth: 2},
	}
	tree := NewReferenceTree(nodes).WithMainRoot(main)

	for _, tc := range []struct {
		name              string
		from, to          NodeKey
		action            ReferenceAction
		allowlist, grants []NodeKey
		want              ReferenceDecision
	}{
		{"main reads project manager handle", main, mgrA, ReferenceRead, nil, nil, ReferenceAllowed},
		{"main messages worker", main, workerB, ReferenceMessage, nil, nil, ReferenceAllowed},
		{"main spawns under project", main, mgrA, ReferenceSpawn, nil, nil, ReferenceAllowed},
		{"main reads unfiled session", main, unfiled, ReferenceRead, nil, nil, ReferenceAllowed},
		{"main messages unfiled session", main, unfiled, ReferenceMessage, nil, nil, ReferenceAllowed},
		{"main has no parent to report to", main, projA, ReferenceReport, nil, nil, ReferenceReportParent},
		{"project manager reads worker", mgrA, workerA1, ReferenceRead, nil, nil, ReferenceAllowed},
		{"project manager messages worker", mgrA, workerA1, ReferenceMessage, nil, nil, ReferenceAllowed},
		{"project manager spawns under sub-project handle", mgrA, mgrSub, ReferenceSpawn, nil, nil, ReferenceAllowed},
		{"project manager reports to main", mgrA, main, ReferenceReport, nil, nil, ReferenceAllowed},
		{"project manager cannot read main even with grant", mgrA, main, ReferenceRead, nil, []NodeKey{main}, ReferenceAncestor},
		{"project manager cannot see sibling project", mgrA, mgrB, ReferenceRead, nil, nil, ReferenceHidden},
		{"project manager cannot see unfiled session", mgrA, unfiled, ReferenceRead, nil, nil, ReferenceHidden},
		{"project manager reads quoted unfiled session", mgrA, unfiled, ReferenceRead, nil, []NodeKey{unfiled}, ReferenceAllowed},
		{"project manager cannot message quoted unfiled session", mgrA, unfiled, ReferenceMessage, nil, []NodeKey{unfiled}, ReferenceReadOnly},
		{"worker reports to project durable key", workerA1, projA, ReferenceReport, nil, nil, ReferenceAllowed},
		{"worker reports to project manager live handle", workerA1, mgrA, ReferenceReport, nil, nil, ReferenceAllowed},
		{"worker cannot read project durable key", workerA1, projA, ReferenceRead, nil, []NodeKey{projA}, ReferenceAncestor},
		{"worker cannot read project manager live handle", workerA1, mgrA, ReferenceRead, nil, []NodeKey{mgrA}, ReferenceAncestor},
		{"worker cannot message sibling by default", workerA1, workerA2, ReferenceMessage, nil, nil, ReferenceHidden},
		{"worker messages allowlisted sibling", workerA1, workerA2, ReferenceMessage, []NodeKey{workerA2}, nil, ReferenceAllowed},
		{"sub-project manager reports to parent project", mgrSub, mgrA, ReferenceReport, nil, nil, ReferenceAllowed},
		{"sub-project manager cannot read parent project", mgrSub, mgrA, ReferenceRead, nil, nil, ReferenceAncestor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CanReference(tree, tc.from, tc.to, tc.action, tc.allowlist, tc.grants); got != tc.want {
				t.Errorf("decision %v, want %v", got, tc.want)
			}
		})
	}
	if got := ValidateReferenceAllowlist(tree, mgrA, workerA1, []NodeKey{workerA2}); got != ReferenceAllowed {
		t.Fatalf("project manager handle allowlisting its direct children: got %v, want allowed", got)
	}
	if got := ValidateReferenceAllowlist(tree, main, mgrA, []NodeKey{mgrB}); got != ReferenceAllowed {
		t.Fatalf("main allowlisting top-level project handles: got %v, want allowed", got)
	}
	if got := ValidateReferenceAllowlist(tree, mgrB, workerA1, []NodeKey{workerA2}); got != ReferenceAllowlistParent {
		t.Fatalf("other project manager allowlisting another project's worker: got %v, want allowlist_parent", got)
	}
}
