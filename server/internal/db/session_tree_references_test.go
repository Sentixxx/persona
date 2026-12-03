package db

import (
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func TestSessionReferenceReportPatchRejectsChangedParent(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	const machine = "machine"
	for _, parent := range []string{"old", "new"} {
		if _, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: machine, SessionID: parent}); err != nil {
			t.Fatal(err)
		}
	}
	child, err := d.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{ParentMachineID: machine, ParentSessionID: "old", SessionID: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SessionTreeReparent(ctx, proto.SessionTreeReparentRequest{
		MachineID: machine, SessionID: child.SessionID, NewParentMachineID: machine, NewParentSessionID: "new",
	}); err != nil {
		t.Fatal(err)
	}
	state, summary := proto.SessionTreeStateInReview, "Finished the work"
	patch := proto.SessionTreeRuntimePatch{Machine: machine, Session: child.SessionID, ExpectedParent: child.ParentEntityRef(), State: &state, ArtifactSummary: &summary}
	if _, err := d.SessionTreePatchRuntime(ctx, patch, child.UpdatedAt); !errors.Is(err, sessiontree.ErrParentChanged) {
		t.Fatalf("report patch with stale parent returned %v", err)
	}
	current, err := d.SessionTreeGet(ctx, machine, child.SessionID)
	if err != nil || current == nil || current.State != child.State || current.ArtifactSummary != child.ArtifactSummary {
		t.Fatalf("stale report changed the stored child: %+v, %v", current, err)
	}
	patch.ExpectedParent = current.ParentEntityRef()
	updated, err := d.SessionTreePatchRuntime(ctx, patch, current.UpdatedAt)
	if err != nil || updated.State != state || updated.ArtifactSummary != summary {
		t.Fatalf("report for current parent did not update the child: %+v, %v", updated, err)
	}
}

func TestSessionReferencePersistence(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	parent := sessiontree.NodeKey{MachineID: "machine", SessionID: "parent"}
	child := sessiontree.NodeKey{MachineID: "machine", SessionID: "child"}
	sibling := sessiontree.NodeKey{MachineID: "other-machine", SessionID: "sibling"}
	target := sessiontree.NodeKey{MachineID: "other-machine", SessionID: "quoted"}
	if _, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: parent.MachineID, SessionID: parent.SessionID,
	}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []sessiontree.NodeKey{child, sibling} {
		if _, err := d.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
			ParentMachineID: parent.MachineID, ParentSessionID: parent.SessionID,
			MachineID: key.MachineID, SessionID: key.SessionID,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := d.SessionTreeSetReferenceAllowlist(ctx, parent, child, []sessiontree.NodeKey{sibling}); err != nil || got != sessiontree.ReferenceAllowed {
		t.Fatalf("updating the allowlist: %v, %v", got, err)
	}
	for range 2 {
		if err := d.SessionTreeRecordUserReferences(ctx, child, "message", []sessiontree.NodeKey{target}); err != nil {
			t.Fatal(err)
		}
	}
	d = connectTestDB(t)
	nodes, allowlist, grants, err := d.SessionTreeReferenceRules(ctx, child)
	if err != nil || len(nodes) != 3 || !slices.Equal(allowlist, []sessiontree.NodeKey{sibling}) || !slices.Equal(grants, []sessiontree.NodeKey{target}) {
		t.Fatalf("restored state: %d nodes, %v allowlist, %v grants, %v", len(nodes), allowlist, grants, err)
	}
	alias := sessiontree.NodeKey{MachineID: "merged-machine", SessionID: child.SessionID}
	aliasTarget := sessiontree.NodeKey{MachineID: "other-machine", SessionID: "another-quote"}
	if err := d.SessionTreeRecordUserReferences(ctx, alias, "new-message", []sessiontree.NodeKey{aliasTarget}); err != nil {
		t.Fatal(err)
	}
	nodes, allowlist, grants, err = d.SessionTreeReferenceRules(ctx, alias, alias.MachineID, child.MachineID)
	if err != nil || len(nodes) != 3 || !slices.Equal(allowlist, []sessiontree.NodeKey{sibling}) ||
		len(grants) != 2 || !slices.Contains(grants, target) || !slices.Contains(grants, aliasTarget) {
		t.Fatalf("merged machine state: %d nodes, %v allowlist, %v grants, %v", len(nodes), allowlist, grants, err)
	}
	var count int
	var author string
	if err := d.pool.QueryRow(ctx, `SELECT count(*), min(granted_by) FROM session_tree_user_references
		WHERE granted_to_machine=$1 AND granted_to_session=$2 AND granted_at IS NOT NULL`, child.MachineID, child.SessionID).Scan(&count, &author); err != nil {
		t.Fatal(err)
	}
	if count != 1 || author != "user" {
		t.Fatalf("recorded %d grants by %q, want one grant attributed to the user", count, author)
	}
	current, err := d.SessionTreeGet(ctx, child.MachineID, child.SessionID)
	if err != nil || current == nil {
		t.Fatalf("lookup before handover: %+v, %v", current, err)
	}
	yes := true
	hibernated, err := d.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: child.MachineID, Session: child.SessionID, Hibernated: &yes, HandoverPending: &yes,
	}, current.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	continued, err := d.SessionTreeContinueNode(ctx, child.MachineID, child.SessionID, hibernated.UpdatedAt,
		assistantwire.SessionTreeLaunchReservation{OperationID: "handover", Target: "successor", Brief: "Continue the work", MachineCap: 4}, alias.MachineID)
	if err != nil {
		t.Fatal(err)
	}
	var copied bool
	if err := d.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM session_tree_user_references AS predecessor
		JOIN session_tree_user_references AS successor USING (target_machine, target_session, message_id, granted_by, granted_at)
		WHERE predecessor.granted_to_machine=$1 AND predecessor.granted_to_session=$2 AND predecessor.message_id='new-message'
		AND successor.granted_to_machine=$3 AND successor.granted_to_session=$4)`,
		alias.MachineID, alias.SessionID, continued.MachineID, continued.SessionID).Scan(&copied); err != nil || !copied {
		t.Fatalf("continuation did not preserve the original alias grant record: %v, %v", copied, err)
	}
}

func TestSessionReferenceReparentPersistence(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	const machine = "machine"
	for _, root := range []string{"old", "new"} {
		if _, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: machine, SessionID: root}); err != nil {
			t.Fatal(err)
		}
	}
	a, b := sessiontree.NodeKey{MachineID: machine, SessionID: "a"}, sessiontree.NodeKey{MachineID: machine, SessionID: "b"}
	for _, child := range []sessiontree.NodeKey{a, b} {
		if _, err := d.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
			ParentMachineID: machine, ParentSessionID: "old", SessionID: child.SessionID,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, pair := range [][2]sessiontree.NodeKey{{a, b}, {b, a}} {
		decision, err := d.SessionTreeSetReferenceAllowlist(ctx, sessiontree.NodeKey{}, pair[0], []sessiontree.NodeKey{pair[1]})
		if err != nil || decision != sessiontree.ReferenceAllowed {
			t.Fatalf("allowing %v: %v, %v", pair, decision, err)
		}
	}
	move := func(child sessiontree.NodeKey) {
		t.Helper()
		if _, err := d.SessionTreeReparent(ctx, proto.SessionTreeReparentRequest{
			MachineID: machine, SessionID: child.SessionID, NewParentMachineID: machine, NewParentSessionID: "new",
		}); err != nil {
			t.Fatal(err)
		}
	}
	move(a)
	if _, list, _, err := d.SessionTreeReferenceRules(ctx, b); err != nil || len(list) != 0 {
		t.Fatalf("old sibling retained an entry pointing to the moved session: %v, %v", list, err)
	}
	move(b)
	for _, pair := range [][2]sessiontree.NodeKey{{a, b}, {b, a}} {
		nodes, list, grants, err := d.SessionTreeReferenceRules(ctx, pair[0])
		if err != nil || sessiontree.CanReference(sessiontree.NewReferenceTree(nodes), pair[0], pair[1], sessiontree.ReferenceMessage, list, grants) != sessiontree.ReferenceHidden {
			t.Fatalf("old allowlist revived under the new parent: %v, %v", list, err)
		}
	}
}
