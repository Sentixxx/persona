package db

import (
	"encoding/json"
	"errors"
	"io/fs"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/outboundgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

func newDBNodeGraphAdapter(d *DB) *nodegraph.StoreAdapter {
	return nodegraph.NewStoreAdapter(nodegraph.NewDBBackingWithIndex(
		func() nodegraph.TreeBacking { return d },
		func() nodegraph.ProjectBacking { return d.Projects() },
		nil,
		func() nodegraph.GraphIndexBacking { return d.NodeGraph() },
	))
}

func TestNodeGraphBackfillParity(t *testing.T) {
	ctx := t.Context()
	url := freshDatabase(t)
	d, err := Open(ctx, url, AllSets)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate an existing database prior to 20261205232212_nodegraph_index.sql by
	// clearing nodes/connections, seeding domain tables directly, and re-running the
	// backfill section of the migration SQL.
	if _, err := d.pool.Exec(ctx, `
		TRUNCATE connections, nodes CASCADE;
		INSERT INTO todos (id, title) VALUES ('t-backfill', 'Backfill Task');
		INSERT INTO session_tree_nodes (
			machine_id, session_id, parent_machine, parent_session, root_machine, root_session,
			depth, kind, title, state, workspace_mode, workspace_path, workspace_base_cwd,
			max_depth, max_active_children, max_tree_active, allow_write, allow_outbound,
			resume_handle, reference_allowlist
		) VALUES
			('box', 'main', '', '', 'box', 'main', 0, 'session', 'Main', 'active', 'shared_ro', '/repo', '/repo', 4, 4, 12, true, true, '', '[]'::jsonb),
			('box', 'pn_1', 'box', 'main', 'box', 'main', 1, 'project', 'Proj 1', 'active', 'shared_ro', '/repo', '/repo', 4, 4, 12, true, false, 'lead-1', '[]'::jsonb),
			('box', 'w1', 'box', 'pn_1', 'box', 'main', 2, 'session', 'Worker 1', 'active', 'isolated_worktree', '/repo/.wt/w1', '/repo', 4, 4, 12, true, false, '', '[{"MachineID":"box","SessionID":"w2"}]'::jsonb),
			('box', 'w2', 'box', 'pn_1', 'box', 'main', 2, 'session', 'Worker 2', 'active', 'shared_ro', '/repo', '/repo', 4, 4, 12, false, false, '', '[]'::jsonb);
		INSERT INTO session_tree_project_root (singleton, node_machine, node_session) VALUES (true, 'box', 'main');
		INSERT INTO session_tree_projects (id, node_machine, node_session, definition, revision, created_at, updated_at, manager_direction_id)
			VALUES ('p1', 'box', 'pn_1', '{"id":"p1","name":"Proj 1","status":"active"}', 1, now(), now(), 'lead-1');
		INSERT INTO session_tree_attachments (subject_kind, subject_id, node_machine, node_session, project_id, state, source, locked, confidence, updated_at)
			VALUES
				('session', '["box","w1"]', 'box', 'w1', 'p1', 'assigned', 'user', true, 1, now()),
				('todo', 't-backfill', 'box', 'pn_1', 'p1', 'assigned', 'rule', false, 1, now());
		INSERT INTO session_tree_user_references (granted_to_machine, granted_to_session, target_machine, target_session, message_id)
			VALUES ('box', 'w2', 'box', 'w1', 'msg-1');
		INSERT INTO task_links (id, task_id, kind, external_ref, role, label, created_at, updated_at)
			VALUES
				('lnk-sess', 't-backfill', 'session_tree_node', 'box/w1', 'delivery', 'Worker', now(), now()),
				('lnk-gh', 't-backfill', 'github', 'org/repo#42', 'reference', 'PR', now(), now());
	`); err != nil {
		t.Fatal(err)
	}

	sqlBytes, err := fs.ReadFile(migrations, "migrations/manager/20261205232212_nodegraph_index.sql")
	if err != nil {
		t.Fatal(err)
	}
	// Strip the DDL CREATE TABLE/INDEX statements and run the backfill idempotently,
	// or simply drop tables and execute the entire migration SQL in a tx.
	if _, err := d.pool.Exec(ctx, `DROP TABLE connections, nodes;`+string(sqlBytes)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)

	g := newDBNodeGraphAdapter(d)
	assertConn := func(src, dst nodegraphwire.NodeID, kind nodegraphwire.ConnectionKind) {
		t.Helper()
		conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &src, Dst: &dst, Kind: kind})
		if err != nil || len(conns) != 1 {
			t.Fatalf("missing connection (%v -> %v, %s): got %+v, err=%v", src, dst, kind, conns, err)
		}
	}

	assertConn(nodegraphwire.SessionNodeID("box", "w1"), nodegraphwire.SessionNodeID("box", "pn_1"), nodegraphwire.ConnParent)
	assertConn(nodegraphwire.SessionNodeID("box", "w1"), nodegraphwire.WorktreeNodeID("box", "/repo/.wt/w1"), nodegraphwire.ConnWorkspace)
	assertConn(nodegraphwire.SessionNodeID("box", "w1"), nodegraphwire.SessionNodeID("box", "w2"), nodegraphwire.ConnSiblingShare)
	assertConn(nodegraphwire.SessionNodeID("box", "w2"), nodegraphwire.SessionNodeID("box", "w1"), nodegraphwire.ConnQuoteGrant)
	assertConn(nodegraphwire.SessionNodeID("box", "lead-1"), nodegraphwire.SessionNodeID("box", "pn_1"), nodegraphwire.ConnManages)
	assertConn(nodegraphwire.SessionNodeID("box", "w1"), nodegraphwire.SessionNodeID("box", "pn_1"), nodegraphwire.ConnBelongsTo)
	assertConn(nodegraphwire.TodoNodeID("t-backfill"), nodegraphwire.ProjectNodeID("p1"), nodegraphwire.ConnAttachedTo)
	assertConn(nodegraphwire.SessionNodeID("box", "w1"), nodegraphwire.TodoNodeID("t-backfill"), nodegraphwire.ConnWorksOn)
	assertConn(nodegraphwire.TodoNodeID("t-backfill"), nodegraphwire.ChannelNodeID("github", "org/repo#42"), nodegraphwire.ConnAttachedTo)

	roots, err := g.ListNodes(ctx, nodegraphwire.NodeFilter{Labels: map[string]string{"role": "project_root"}})
	if err != nil || len(roots) != 1 || roots[0].ID != nodegraphwire.SessionNodeID("box", "main") {
		t.Fatalf("project_root = %+v, err=%v", roots, err)
	}
}

func TestNodeGraphEndpointFKOrderingAndRevisionBump(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	ng := d.NodeGraph()

	// PutGraphConnection must upsert missing endpoint nodes before inserting the edge.
	src := nodegraphwire.SessionNodeID("box", "auto-src")
	dst := nodegraphwire.WorktreeNodeID("box", "/tmp/wt-auto")
	c1, err := ng.PutGraphConnection(ctx, nodegraphwire.Connection{
		Src:    src,
		Dst:    dst,
		Kind:   nodegraphwire.ConnWorkspace,
		Perms:  []nodegraphwire.Perm{nodegraphwire.PermRead, nodegraphwire.PermWrite},
		Source: nodegraphwire.SourceRuntime,
	})
	if err != nil {
		t.Fatal(err)
	}
	if c1.Revision != 1 {
		t.Fatalf("initial revision = %d, want 1", c1.Revision)
	}
	if n, err := ng.GetGraphNode(ctx, src); err != nil || n == nil {
		t.Fatalf("auto-materialized src node = (%+v, %v)", n, err)
	}
	if n, err := ng.GetGraphNode(ctx, dst); err != nil || n == nil {
		t.Fatalf("auto-materialized dst node = (%+v, %v)", n, err)
	}

	// Re-putting same (src, dst, kind) bumps revision cleanly via ON CONFLICT DO UPDATE.
	c2, err := ng.PutGraphConnection(ctx, nodegraphwire.Connection{
		Src:    src,
		Dst:    dst,
		Kind:   nodegraphwire.ConnWorkspace,
		Perms:  []nodegraphwire.Perm{nodegraphwire.PermRead},
		Source: nodegraphwire.SourceUser,
	})
	if err != nil {
		t.Fatal(err)
	}
	if c2.Revision != 2 || len(c2.Perms) != 1 || c2.Perms[0] != nodegraphwire.PermRead {
		t.Fatalf("updated connection = %+v, want revision=2 perms=[read]", c2)
	}

	// Deleting endpoint node cascades to connections via FK ON DELETE CASCADE.
	if _, err := d.pool.Exec(ctx, `DELETE FROM nodes WHERE node_id = $1`, dst.String()); err != nil {
		t.Fatal(err)
	}
	conns, err := ng.ListGraphConnections(ctx, nodegraphwire.ConnFilter{Src: &src, Kind: nodegraphwire.ConnWorkspace})
	if err != nil || len(conns) != 0 {
		t.Fatalf("cascade delete left connections: %+v, err=%v", conns, err)
	}
}

func TestNodeGraphDualWriteCascadeAndCanAccuracy(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	g := newDBNodeGraphAdapter(d)

	if _, err := d.pool.Exec(ctx, `INSERT INTO todos (id, title) VALUES ('todo-1', 'T1')`); err != nil {
		t.Fatal(err)
	}

	root, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "box",
		SessionID: "root",
		Title:     "Root",
		TodoID:    "todo-1",
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/repo", BaseCWD: "/repo"},
		Policy:    &proto.SessionTreePolicy{MaxDepth: 4, MaxActiveChildren: 4, MaxTreeActive: 12, AllowWrite: true, AllowOutbound: true},
	})
	if err != nil {
		t.Fatal(err)
	}

	mid, err := d.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: root.MachineID,
		ParentSessionID: root.SessionID,
		MachineID:       "box",
		SessionID:       "mid",
		Title:           "Mid",
		Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Path: "/repo/.wt/mid", BaseCWD: "/repo"},
		Policy:          &proto.SessionTreePolicy{AllowWrite: true, AllowOutbound: false},
	})
	if err != nil {
		t.Fatal(err)
	}

	leaf, err := d.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: mid.MachineID,
		ParentSessionID: mid.SessionID,
		MachineID:       "box",
		SessionID:       "leaf",
		Title:           "Leaf",
		Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Path: "/repo/.wt/leaf", BaseCWD: "/repo"},
		Policy:          &proto.SessionTreePolicy{AllowWrite: true, AllowOutbound: false},
	}, assistantwire.SessionTreeLaunchReservation{
		OperationID: "op-leaf",
		Target:      wireids.SessionID("leaf-runtime"),
		MachineCap:  8,
		Brief:       "run",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify TaskLinks dual-write (Create, Update, Delete).
	lnk, err := d.TaskLinks().CreateLink(ctx, TaskLinkRow{
		ID:          "lnk-1",
		TaskID:      "todo-1",
		Kind:        "github",
		ExternalRef: "org/repo#1",
		TaskLinkAttributes: TaskLinkAttributes{
			Role:  TaskLinkReference(),
			Label: "Issue 1",
		},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnAttachedTo}); err != nil || len(conns) != 1 {
		t.Fatalf("ConnAttachedTo after CreateLink = %+v, err=%v", conns, err)
	}
	if _, err := d.TaskLinks().UpdateLink(ctx, "todo-1", lnk.ID, TaskLinkAttributes{Role: TaskLinkContext(), Label: "Updated"}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := d.TaskLinks().DeleteLink(ctx, "todo-1", lnk.ID); err != nil {
		t.Fatal(err)
	}
	if conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnAttachedTo}); err != nil || len(conns) != 0 {
		t.Fatalf("ConnAttachedTo after DeleteLink = %+v, err=%v", conns, err)
	}

	// Verify Can(ActionOutboundWrite) & outboundgate.NewGraphGate over Postgres index.
	gate := outboundgate.NewGraphGate(g, nil)
	if err := gate.CheckPolicy(ctx, outboundgate.NewCaller("box", "root"), "send"); err != nil {
		t.Fatalf("root outbound CheckPolicy = %v", err)
	}
	dLeaf, ok := outboundgate.AsDenial(gate.CheckPolicy(ctx, outboundgate.NewCaller("box", "leaf-runtime"), "send"))
	if !ok || !dLeaf.ByPolicy() || dLeaf.Blocker() != outboundgate.NewCaller("box", "leaf") {
		t.Fatalf("leaf-runtime outbound denial = (%+v, %v), want blocker box/leaf", dLeaf, ok)
	}

	// Verify Can(ActionWorkspaceWrite) over Postgres index.
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "leaf"), nodegraphwire.WorktreeNodeID("box", "/repo/.wt/leaf"), nodegraphwire.ActionWorkspaceWrite); err != nil || !dec.Allowed {
		t.Fatalf("leaf ActionWorkspaceWrite = (%+v, %v), want Allowed=true", dec, err)
	}

	// Verify failed transaction rolls back atomically (neither domain row nor nodes/connections persist).
	_, err = d.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: mid.MachineID,
		ParentSessionID: mid.SessionID,
		MachineID:       "box",
		SessionID:       "bad-escalate",
		Policy:          &proto.SessionTreePolicy{AllowOutbound: true},
	})
	if !errors.Is(err, sessiontree.ErrPolicyEscalation) {
		t.Fatalf("expected ErrPolicyEscalation, got %v", err)
	}
	if gn, err := g.GetNode(ctx, nodegraphwire.SessionNodeID("box", "bad-escalate")); err != nil || gn != nil {
		t.Fatalf("rolled-back node leaked into nodes table: (%+v, %v)", gn, err)
	}

	// Verify sibling allowlist + reparent clearing + attenuation cascade.
	sib, err := d.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: mid.MachineID,
		ParentSessionID: mid.SessionID,
		MachineID:       "box",
		SessionID:       "sib",
	})
	if err != nil {
		t.Fatal(err)
	}
	if dec, err := d.SessionTreeSetReferenceAllowlist(ctx, sessiontree.KeyOf(mid), sessiontree.KeyOf(leaf), []sessiontree.NodeKey{sessiontree.KeyOf(sib)}); err != nil || dec != sessiontree.ReferenceAllowed {
		t.Fatalf("SetReferenceAllowlist = (%v, %v)", dec, err)
	}
	if conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnSiblingShare}); err != nil || len(conns) != 1 {
		t.Fatalf("ConnSiblingShare = %+v, err=%v", conns, err)
	}

	// Reparent leaf under a read-only root -> attenuates AllowWrite, updates ConnParent & ConnWorkspace(ro), clears ConnSiblingShare.
	roRoot, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "box",
		SessionID: "ro-root",
		Policy:    &proto.SessionTreePolicy{MaxDepth: 4, MaxActiveChildren: 4, MaxTreeActive: 12, AllowWrite: false, AllowOutbound: false},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SessionTreeReparent(ctx, proto.SessionTreeReparentRequest{
		MachineID: leaf.MachineID, SessionID: leaf.SessionID,
		NewParentMachineID: roRoot.MachineID, NewParentSessionID: roRoot.SessionID,
	}); err != nil {
		t.Fatal(err)
	}
	if conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnSiblingShare}); err != nil || len(conns) != 0 {
		t.Fatalf("reparent should clear ConnSiblingShare, got %+v, err=%v", conns, err)
	}
	leafID := nodegraphwire.SessionNodeID("box", "leaf")
	parents, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &leafID, Kind: nodegraphwire.ConnParent})
	if err != nil || len(parents) != 1 || parents[0].Dst != nodegraphwire.SessionNodeID("box", "ro-root") {
		t.Fatalf("reparent ConnParent = %+v, err=%v", parents, err)
	}
	if dec, err := g.Can(ctx, leafID, nodegraphwire.WorktreeNodeID("box", "/repo/.wt/leaf"), nodegraphwire.ActionWorkspaceWrite); err != nil || dec.Allowed || dec.Code != "write_not_allowed" {
		t.Fatalf("reparented leaf ActionWorkspaceWrite = (%+v, %v), want write_not_allowed", dec, err)
	}

	// Verify Project creation & filing dual-writes ConnManages & ConnBelongsTo.
	ps := d.Projects()
	if err := ps.InitializeProjectTree(ctx, "box", "root"); err != nil {
		t.Fatal(err)
	}
	proj, err := ps.CreateProject(ctx, assistantwire.ProjectRecord{
		ProjectSpec: assistantwire.ProjectSpec{
			ID:                "proj-db",
			Name:              "DB Project",
			Status:            "active",
			MasterDirectionID: "dir-db-1",
		},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	manages, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnManages})
	if err != nil || len(manages) == 0 {
		t.Fatalf("ConnManages after CreateProject = %+v, err=%v", manages, err)
	}
	var mMeta struct {
		ProjectID string `json:"project_id"`
	}
	_ = json.Unmarshal(manages[0].Meta, &mMeta)
	if mMeta.ProjectID != string(proj.ID) {
		t.Fatalf("ConnManages meta = %s, want project_id=%s", string(manages[0].Meta), proj.ID)
	}

	// Verify closed DB fails closed (Unverified) in outboundgate.NewGraphGate.
	d.Close()
	dUnv, ok := outboundgate.AsDenial(gate.CheckPolicy(ctx, outboundgate.NewCaller("box", "root"), "send"))
	if !ok || !dUnv.Unverified() {
		t.Fatalf("closed DB gate denial = (%+v, %v), want Unverified", dUnv, ok)
	}
}
