package projects

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type countingProjectGraph struct {
	nodegraph.Port
	lists, fullLists, gets int
	afterFullList          func(context.Context)
	incomplete             bool // report a capped listing, as a session-tree backing without the nodes index does
}

func (g *countingProjectGraph) CompleteNodeListing() bool {
	c, ok := g.Port.(interface{ CompleteNodeListing() bool })
	return ok && c.CompleteNodeListing() && !g.incomplete
}

func (g *countingProjectGraph) GetNode(ctx context.Context, id nodegraphwire.NodeID) (*nodegraphwire.Node, error) {
	g.gets++
	return g.Port.GetNode(ctx, id)
}

func (g *countingProjectGraph) ListNodes(ctx context.Context, filter nodegraphwire.NodeFilter) ([]nodegraphwire.Node, error) {
	nodes, err := g.Port.ListNodes(ctx, filter)
	g.lists++
	if filter.Kind == "" && filter.Scope == "" && len(filter.Labels) == 0 {
		g.fullLists++
		if err == nil && g.afterFullList != nil {
			g.afterFullList(ctx)
		}
	}
	return nodes, err
}

type countingProjectGraphHost struct {
	*memProjectHost
	counted *countingProjectGraph
}

func (h countingProjectGraphHost) Graph() nodegraph.Port { return h.counted }

func TestSortProjectBatchSharesHandleListing(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	h.reverseAliases["computer"] = []string{"former-computer", "older-computer"}
	g := &countingProjectGraph{Port: h.graph}
	c := New(countingProjectGraphHost{h, g})
	// Count sorter lookups separately from the in-memory filing store's graph reads.
	c.projects.graph = h.graph
	if _, err := c.projectStore().CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "work", Name: "Work", Status: "active",
	}}); err != nil {
		t.Fatal(err)
	}
	pending := make(map[projectSortKey]proto.Session)
	for i := range 96 {
		live := proto.Session{MachineID: "computer", SessionID: fmt.Sprintf("missing-%d", i), Title: "Unfiled work"}
		live.SetAliases([]string{fmt.Sprintf("missing-alias-%d", i)})
		h.fleetShown[live.MachineID] = append(h.fleetShown[live.MachineID], live)
		pending[projectSortKey{"session", runtimeListID(live.MachineID, live.SessionID)}] = live
	}
	g.fullLists, g.gets = 0, 0
	if err := c.sortProjectBatch(ctx, pending, false, false); err != nil {
		t.Fatal(err)
	}
	if g.fullLists != 1 || g.gets < 2*len(pending) {
		t.Fatalf("sort pass made %d full listings and %d exact reads for %d sessions", g.fullLists, g.gets, len(pending))
	}
}

type projectFoldSubscriber func(context.Context, nodegraphwire.NodeID)

func (projectFoldSubscriber) Name() string { return "test-fold-link" }

func (f projectFoldSubscriber) OnGraphEvent(ctx context.Context, event nodegraphwire.Event) {
	if event.Kind == nodegraphwire.FoldLinkSyncRequested {
		f(ctx, event.NodeID)
	}
}

func TestSortProjectBatchSeesHandleAttachedDuringFiling(t *testing.T) {
	// An outside writer's change becomes visible once the snapshot is older than graphSnapshotMaxAge.
	now := time.Unix(1000, 0)
	restoreClock := graphSnapshotNow
	graphSnapshotNow = func() time.Time { return now }
	t.Cleanup(func() { graphSnapshotNow = restoreClock })
	ctx := t.Context()
	h := newMemProjectHost(t)
	g := &countingProjectGraph{Port: h.graph}
	c := New(countingProjectGraphHost{h, g})
	// Count sorter lookups separately from the in-memory filing store's graph reads.
	c.projects.graph = h.graph
	store := c.projectStore()
	if _, err := store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "work", Name: "Work", Status: "active",
	}}); err != nil {
		t.Fatal(err)
	}
	installRule(t, store, "work", "session", assistantwire.ProjectRuleConditions{Keywords: []string{"release"}})
	root, err := store.ProjectTreeRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	parent := proto.SessionTreeNode{
		MachineID: "computer", SessionID: "parent", ResumeHandle: "parent-live",
		RootMachineID: root.MachineID, RootSessionID: root.SessionID,
		ParentMachineID: root.MachineID, ParentSessionID: root.SessionID, Depth: 1, State: proto.SessionTreeStateActive,
	}
	container := proto.SessionTreeNode{
		MachineID: "computer", SessionID: "container", RootMachineID: "computer", RootSessionID: "container", State: proto.SessionTreeStateActive,
	}
	child := proto.SessionTreeNode{
		MachineID: "computer", SessionID: "child", RootMachineID: container.MachineID, RootSessionID: container.SessionID,
		ParentMachineID: container.MachineID, ParentSessionID: container.SessionID, Depth: 1, State: proto.SessionTreeStateActive,
	}
	for _, n := range []proto.SessionTreeNode{parent, container, child} {
		if _, err := h.graph.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, false)); err != nil {
			t.Fatal(err)
		}
	}
	attached := false
	h.graph.RegisterSubscriber(projectFoldSubscriber(func(ctx context.Context, id nodegraphwire.NodeID) {
		if id != nodegraphwire.SessionNodeID(parent.MachineID, parent.SessionID) {
			return
		}
		n, err := getGraphTreeNode(ctx, h.graph, child.MachineID, child.SessionID)
		if err != nil || n == nil {
			t.Fatalf("load child during filing: %v, %v", n, err)
		}
		n.ResumeHandle = "child-live"
		if _, err := h.graph.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(*n, false)); err != nil {
			t.Fatal(err)
		}
		attached = true
		now = now.Add(graphSnapshotMaxAge)
	}))
	parentID, childID := runtimeListID(parent.MachineID, parent.ResumeHandle), runtimeListID(child.MachineID, "child-live")
	pending := map[projectSortKey]proto.Session{
		{"session", parentID}: {MachineID: parent.MachineID, SessionID: parent.ResumeHandle, Title: "Release", UpdatedAt: time.Unix(2, 0)},
		{"session", childID}:  {MachineID: child.MachineID, SessionID: "child-live", Title: "Release", UpdatedAt: time.Unix(1, 0)},
	}
	if err := c.sortProjectBatch(ctx, pending, false, false); err != nil {
		t.Fatal(err)
	}
	// The parent's filing invalidates the snapshot, so the child's lookup reloads it; no forced pre-write reload.
	if !attached || g.fullLists != 2 {
		t.Fatalf("attached child handle: %v, sorter full listings: %d, want 2", attached, g.fullLists)
	}
	assignment, err := projectAssignmentOrEmpty(ctx, store, testProjectSubject(t, "session", childID))
	if err != nil || assignment.SubjectID != "" {
		t.Fatalf("child filed as a root: %+v, %v", assignment, err)
	}
}

func TestSortAllProjectsRechecksHandleMissBeforeFiling(t *testing.T) {
	// An outside writer's change becomes visible once the snapshot is older than graphSnapshotMaxAge.
	now := time.Unix(1000, 0)
	restoreClock := graphSnapshotNow
	graphSnapshotNow = func() time.Time { return now }
	t.Cleanup(func() { graphSnapshotNow = restoreClock })
	ctx := t.Context()
	h := newMemProjectHost(t)
	g := &countingProjectGraph{Port: h.graph}
	c := New(countingProjectGraphHost{h, g})
	c.projects.graph = h.graph
	store := c.projectStore()
	if _, err := store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "work", Name: "Work", Status: "active",
	}}); err != nil {
		t.Fatal(err)
	}
	installRule(t, store, "work", "session", assistantwire.ProjectRuleConditions{Keywords: []string{"release"}})
	parent := proto.SessionTreeNode{
		MachineID: "computer", SessionID: "parent", RootMachineID: "computer", RootSessionID: "parent", State: proto.SessionTreeStateActive,
	}
	child := proto.SessionTreeNode{
		MachineID: "computer", SessionID: "child", RootMachineID: parent.MachineID, RootSessionID: parent.SessionID,
		ParentMachineID: parent.MachineID, ParentSessionID: parent.SessionID, Depth: 1, State: proto.SessionTreeStateActive,
	}
	for _, node := range []proto.SessionTreeNode{parent, child} {
		if _, err := h.graph.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(node, false)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RecordProjectSessions(ctx, map[string]assistantwire.ProjectRuleAttributes{
		runtimeListID(child.MachineID, "child-live"): {Kind: "session", Machine: child.MachineID, Title: "Release"},
	}); err != nil {
		t.Fatal(err)
	}
	g.fullLists = 0
	g.afterFullList = func(ctx context.Context) {
		// The inventory and subject enumeration precede the first handle lookup.
		if g.fullLists == 3 {
			child.ResumeHandle = "child-live"
			if _, err := h.graph.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(child, false)); err != nil {
				t.Fatal(err)
			}
			now = now.Add(graphSnapshotMaxAge)
		}
	}
	result, err := c.sortAllProjects(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	got, err := getGraphTreeNode(ctx, h.graph, child.MachineID, child.SessionID)
	if err != nil || got == nil || got.ResumeHandle != "child-live" || got.ParentSessionID != parent.SessionID || result.Moved != 0 {
		t.Fatalf("sort result = %+v, child = %+v, error = %v", result, got, err)
	}
	if g.fullLists != 4 {
		t.Fatalf("full listings = %d, want inventory, enumeration, handle lookup and pre-write recheck", g.fullLists)
	}
}

func TestModelEligibilitySharesSortSnapshot(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	g := &countingProjectGraph{Port: h.graph}
	c := New(countingProjectGraphHost{h, g})
	pass, err := c.projectRulePass(ctx, c.projectStore())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 24 {
		id := runtimeListID("computer", fmt.Sprintf("missing-%d", i))
		record := projectAttributeRecord{subject: testProjectSubject(t, "session", id)}
		if ok, err := pass.modelEligible(ctx, record, assistantwire.ProjectAssignment{}); err != nil || !ok {
			t.Fatalf("model eligibility for %s = %v, %v", id, ok, err)
		}
	}
	if g.fullLists != 1 {
		t.Fatalf("model eligibility made %d full listings, want 1", g.fullLists)
	}
}

func TestDecorateNodesListsSessionGraphOnce(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	h.reverseAliases["computer"] = []string{"former-computer", "older-computer"}
	for i := range 24 {
		h.fleetShown["computer"] = append(h.fleetShown["computer"], proto.Session{
			SessionID: fmt.Sprintf("live-%d", i), ParentSessionID: fmt.Sprintf("missing-parent-%d", i),
		})
	}
	g := &countingProjectGraph{Port: h.graph}
	c := New(countingProjectGraphHost{h, g})
	p, err := c.projectStore().CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "work", Name: "Work", Status: "active",
	}})
	if err != nil {
		t.Fatal(err)
	}
	parent := projectNodeKey(p.NodeKey)
	node := proto.SessionTreeNode{
		MachineID: "computer", SessionID: "child", ParentMachineID: parent.MachineID, ParentSessionID: parent.SessionID,
	}
	if _, err := h.graph.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(node, false)); err != nil {
		t.Fatal(err)
	}
	id := nodegraphwire.SessionNodeID(node.MachineID, node.SessionID)
	decorate := func(ctx context.Context) []byte {
		t.Helper()
		g.lists, g.gets = 0, 0
		badges, err := (projectNodeDecorator{comp: c}).DecorateNodes(ctx, []nodegraphwire.NodeID{id})
		if err != nil {
			t.Fatal(err)
		}
		return badges[id]
	}
	shown := decorate(nodegraph.WithDisplayRead(ctx))
	var badge decoratedProjectBadge
	if err := json.Unmarshal(shown, &badge); err != nil {
		t.Fatal(err)
	}
	if want := (proto.SessionTreeProject{ID: "work", Name: "Work", Path: "own", NodeKey: p.NodeKey}); badge.SessionTreeProject != want {
		t.Fatalf("project badge = %+v, want %+v", badge.SessionTreeProject, want)
	}
	if g.lists != 1 || g.gets != 0 {
		t.Fatalf("display read: %d ListNodes and %d GetNode, want one listing answering every lookup", g.lists, g.gets)
	}
	// Reads acted on (no display mark, or report routing), and a listing that may be capped, keep point reads.
	for name, ctx := range map[string]context.Context{
		"unmarked":      ctx,
		"report route":  nodegraph.WithReportRouteCheck(nodegraph.WithDisplayRead(ctx)),
		"capped (mark)": nodegraph.WithDisplayRead(ctx),
	} {
		g.incomplete = name == "capped (mark)"
		if got := decorate(ctx); !bytes.Equal(got, shown) && name != "report route" {
			t.Fatalf("%s: badge = %s, want %s", name, got, shown)
		}
		if g.lists != 1 || g.gets == 0 {
			t.Fatalf("%s: %d ListNodes and %d GetNode, want exact lookups on GetNode", name, g.lists, g.gets)
		}
	}

}

func TestSessionTreeProjectsResolvesPartialListing(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	h.aliases["former-computer"] = "computer"
	g := &countingProjectGraph{Port: h.graph}
	c := New(countingProjectGraphHost{h, g})
	createProject := func(id assistantwire.ProjectID, name string) assistantwire.ProjectRecord {
		t.Helper()
		p, err := c.projectStore().CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
			ID: id, Name: name, Status: "active",
		}})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	work := createProject("work", "Work")
	other := createProject("other", "Other")
	workKey, otherKey := projectNodeKey(work.NodeKey), projectNodeKey(other.NodeKey)
	for _, n := range []proto.SessionTreeNode{
		{MachineID: "former-computer", SessionID: "durable", ResumeHandle: "handle",
			ParentMachineID: workKey.MachineID, ParentSessionID: workKey.SessionID},
		{MachineID: "former-computer", SessionID: "alias", ParentMachineID: workKey.MachineID, ParentSessionID: workKey.SessionID},
		{MachineID: "computer", SessionID: "observed", Observed: true, ParentMachineID: otherKey.MachineID, ParentSessionID: otherKey.SessionID},
		{MachineID: "former-computer", SessionID: "observed", ParentMachineID: workKey.MachineID, ParentSessionID: workKey.SessionID},
	} {
		if _, err := h.graph.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, false)); err != nil {
			t.Fatal(err)
		}
	}
	partial := []proto.SessionTreeNode{{MachineID: "computer", SessionID: "child", ParentMachineID: "computer", ParentSessionID: "alias"}}
	// The last live key is resolved first and loads the snapshot for the other lookups.
	live := []proto.Session{
		{MachineID: "computer", SessionID: "handle"},
		{MachineID: "computer", SessionID: "alias"},
		{MachineID: "computer", SessionID: "observed"},
		{MachineID: "computer", SessionID: "missing"},
	}
	g.lists, g.gets = 0, 0
	got := c.SessionTreeProjects(ctx, partial, live)
	for session, path := range map[string]string{"child": "ancestor", "handle": "ancestor", "alias": "own", "observed": "own"} {
		key := sessiontree.NodeKey{MachineID: "computer", SessionID: session}
		want := proto.SessionTreeProject{ID: "work", Name: "Work", Path: path, NodeKey: work.NodeKey}
		if got[key] != want {
			t.Errorf("membership for %s = %+v, want %+v", session, got[key], want)
		}
	}
	if len(got) != 4 {
		t.Fatalf("got %d memberships, want 4", len(got))
	}
	if g.lists != 1 || g.gets == 0 {
		t.Fatalf("graph reads: %d ListNodes, %d GetNode, want one lazy listing after exact lookups", g.lists, g.gets)
	}
}

func TestGraphSessionSnapshotMatchesDirectResolution(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	h.reverseAliases["computer"] = []string{"former-computer"}
	h.aliases["former-computer"] = "computer"
	live := proto.Session{MachineID: "former-computer", SessionID: "live-id"}
	live.SetAliases([]string{"", "missing-handle", "first-handle", "second-handle"})
	h.fleetShown[live.MachineID] = []proto.Session{live}
	g := &countingProjectGraph{Port: h.graph}
	c := New(countingProjectGraphHost{h, g})
	updated := time.Unix(1, 0).UTC()
	for _, n := range []proto.SessionTreeNode{
		{MachineID: "former-computer", SessionID: "exact"},
		{MachineID: "computer", SessionID: "handle-for-exact", ResumeHandle: "exact"},
		{MachineID: "computer", SessionID: "a-older", ResumeHandle: "latest", UpdatedAt: updated},
		{MachineID: "computer", SessionID: "b-latest", ResumeHandle: "latest", UpdatedAt: updated.Add(time.Second)},
		{MachineID: "computer", SessionID: "c-latest", ResumeHandle: "latest", UpdatedAt: updated.Add(time.Second)},
		{MachineID: "computer", SessionID: "observed-exact", Observed: true},
		{MachineID: "computer", SessionID: "a-observed", ResumeHandle: "observed-exact", Observed: true, UpdatedAt: updated},
		{MachineID: "computer", SessionID: "z-session", ResumeHandle: "observed-exact", UpdatedAt: updated},
		{MachineID: "former-computer", SessionID: "durable-alias", ResumeHandle: "observed-exact"},
		{MachineID: "former-computer", SessionID: "live-first", ResumeHandle: "first-handle", Observed: true},
		{MachineID: "former-computer", SessionID: "live-second", ResumeHandle: "second-handle"},
		{MachineID: "assistant", SessionID: "pn_project", RootMachineID: "computer", ResumeHandle: "project-handle"},
		{MachineID: "computer", SessionID: "pn_project", ResumeHandle: "project-handle"},
		{MachineID: "computer", SessionID: "only-observed", Observed: true},
	} {
		if _, err := h.graph.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, false)); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := graphSessionSnapshot{graph: g}
	lookup := func(key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
		return snapshot.lookup(ctx, key, byHandle)
	}
	for _, tt := range []struct {
		session, machine, resolved string
		observed                   bool
	}{
		{session: " exact ", machine: "former-computer", resolved: "exact"},
		{session: "latest", machine: "computer", resolved: "b-latest"},
		{session: "observed-exact", machine: "former-computer", resolved: "durable-alias"},
		{session: "live-id", machine: "former-computer", resolved: "live-first", observed: true},
		{session: "project-handle", machine: "assistant", resolved: "pn_project"},
		{session: "only-observed", machine: "computer", resolved: "only-observed", observed: true},
	} {
		t.Run(tt.session, func(t *testing.T) {
			want, err := c.resolveGraphSessionNode(ctx, " former-computer ", tt.session)
			key := sessiontree.NodeKey{MachineID: tt.machine, SessionID: tt.resolved}
			if err != nil || want == nil || sessiontree.KeyOf(*want) != key || want.Observed != tt.observed {
				t.Fatalf("direct lookup = %+v, %v, want %+v (observed: %v)", want, err, key, tt.observed)
			}
			lists, gets := g.lists, g.gets
			got, err := c.resolveGraphSessionNodeWithLookup(ctx, " former-computer ", tt.session, lookup)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("snapshot lookup = %+v, %v, want %+v", got, err, want)
			}
			switch tt.session {
			case " exact ":
				if g.lists != lists || g.gets == gets {
					t.Fatal("an exact lookup should use GetNode before loading the snapshot")
				}
			case "latest":
				if g.lists != lists+1 {
					t.Fatalf("first handle lookup made %d listings, want 1", g.lists-lists)
				}
			default:
				if g.lists != lists {
					t.Fatal("a loaded snapshot should serve every handle lookup without listing again")
				}
			}
		})
	}
}
