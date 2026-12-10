package projects

import (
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
	lists, gets int
}

func (g *countingProjectGraph) GetNode(ctx context.Context, id nodegraphwire.NodeID) (*nodegraphwire.Node, error) {
	g.gets++
	return g.Port.GetNode(ctx, id)
}

func (g *countingProjectGraph) ListNodes(ctx context.Context, filter nodegraphwire.NodeFilter) ([]nodegraphwire.Node, error) {
	g.lists++
	return g.Port.ListNodes(ctx, filter)
}

type countingProjectGraphHost struct {
	*memProjectHost
	counted *countingProjectGraph
}

func (h countingProjectGraphHost) Graph() nodegraph.Port { return h.counted }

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
	g.lists, g.gets = 0, 0
	id := nodegraphwire.SessionNodeID(node.MachineID, node.SessionID)
	badges, err := (projectNodeDecorator{comp: c}).DecorateNodes(ctx, []nodegraphwire.NodeID{id})
	if err != nil {
		t.Fatal(err)
	}
	var badge decoratedProjectBadge
	if err := json.Unmarshal(badges[id], &badge); err != nil {
		t.Fatal(err)
	}
	if want := (proto.SessionTreeProject{ID: "work", Name: "Work", Path: "own", NodeKey: p.NodeKey}); badge.SessionTreeProject != want {
		t.Fatalf("project badge = %+v, want %+v", badge.SessionTreeProject, want)
	}
	if g.lists != 1 {
		t.Fatalf("graph reads: %d ListNodes, want 1 (exact lookups use GetNode, handle lookups share one listing)", g.lists)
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
