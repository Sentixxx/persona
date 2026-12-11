package projects

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type versionedProjectStore struct {
	ProjectStore
	version    string
	moveOnRead int // the read with this number (counted from the next) sees a new version, as after a write
}

func (s *versionedProjectStore) DisplayVersion(context.Context) (string, error) {
	if s.moveOnRead > 0 {
		s.moveOnRead--
		if s.moveOnRead == 0 {
			s.version += "+"
		}
	}
	return s.version, nil
}

func TestDisplaySessionTreeProjectsReusesWhileInputsUnchanged(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	c := New(h)
	store := &versionedProjectStore{ProjectStore: c.projectStore(), version: "v1"}
	savedStore, savedNow := displayProjectsStore, displayProjectsNow
	displayProjectsStore = func(*Component) ProjectStore { return store }
	now := time.Unix(1000, 0)
	displayProjectsNow = func() time.Time { return now }
	t.Cleanup(func() { displayProjectsStore, displayProjectsNow = savedStore, savedNow })

	p, err := c.projectStore().CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Name: "Work", Status: "active"}})
	if err != nil {
		t.Fatal(err)
	}
	parent := projectNodeKey(p.NodeKey)
	node := proto.SessionTreeNode{MachineID: "box", SessionID: "child", ParentMachineID: parent.MachineID, ParentSessionID: parent.SessionID}
	if _, err := h.graph.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(node, false)); err != nil {
		t.Fatal(err)
	}
	live := []proto.Session{{MachineID: "box", SessionID: "live", Status: proto.StatusIdle, LastText: "done"}}
	get := func() map[string]any {
		t.Helper()
		m, err := c.displaySessionTreeProjects(ctx, live)
		if err != nil || m == nil {
			t.Fatalf("display memberships: %v, %v", m, err)
		}
		return map[string]any{"ptr": reflect.ValueOf(m).Pointer(), "m": m}
	}
	same := func(a, b map[string]any) bool { return a["ptr"] == b["ptr"] }
	first := get()
	if got := first["m"].(map[sessiontree.NodeKey]proto.SessionTreeProject); got[sessiontree.NodeKey{MachineID: "box", SessionID: "child"}].ID != "work" {
		t.Fatalf("memberships = %+v", got)
	}
	if !same(first, get()) {
		t.Fatal("unchanged inputs recomputed")
	}
	live[0].Status, live[0].LastText = proto.StatusWorking, "thinking" // fields that change on every push
	if !same(first, get()) {
		t.Fatal("a live status change recomputed")
	}
	// The same rows in another order (the live list is built from a map) key the same.
	live = append(live, proto.Session{MachineID: "a-box", SessionID: "other", LastText: "x"})
	before := get()
	live[0], live[1] = live[1], live[0]
	if !same(before, get()) {
		t.Fatal("reordered live rows recomputed")
	}
	step := func(name string, change func()) {
		t.Helper()
		before := get()
		change()
		if same(before, get()) {
			t.Fatalf("%s: memberships reused", name)
		}
	}
	step("graph node", func() {
		node.Title = "Renamed"
		if _, err := h.graph.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(node, false)); err != nil {
			t.Fatal(err)
		}
	})
	step("live parent", func() { live[0].ParentSessionID = "child" })
	step("live text present", func() { live[0].LastText = "" })
	step("project record", func() {
		p.Name = "Work 2"
		if _, err := c.projectStore().UpdateProject(ctx, p); err != nil {
			t.Fatal(err)
		}
	})
	step("store fingerprint", func() { store.version = "v2" })
	// A filing inserted while the memberships are computed and deleted before the next read leaves the
	// fingerprint where it was: what was computed in between must not be reused under it.
	store.version, store.moveOnRead = "v3", 2
	moved := get()
	store.version = "v3"
	if same(moved, get()) {
		t.Fatal("memberships computed while the tables moved were reused")
	}
	step("max age", func() { now = now.Add(displayProjectsMaxAge) })

	// Without a fingerprint nothing is reused.
	displayProjectsStore = func(c *Component) ProjectStore { return c.projectStore() }
	a, b := get(), get()
	if same(a, b) {
		t.Fatal("a store without a fingerprint was cached")
	}
}

// Only a display read uses the cache; the decorator answers other reads from scratch.
func TestDecorateNodesCachesDisplayReadsOnly(t *testing.T) {
	ctx := t.Context()
	h := newMemProjectHost(t)
	c := New(h)
	store := &versionedProjectStore{ProjectStore: c.projectStore(), version: "v1"}
	saved := displayProjectsStore
	displayProjectsStore = func(*Component) ProjectStore { return store }
	t.Cleanup(func() { displayProjectsStore = saved })
	id := nodegraphwire.SessionNodeID("box", "x")
	if _, err := (projectNodeDecorator{comp: c}).DecorateNodes(ctx, []nodegraphwire.NodeID{id}); err != nil {
		t.Fatal(err)
	}
	if c.displayProjects.memberships != nil {
		t.Fatal("an unmarked read filled the display cache")
	}
	if _, err := (projectNodeDecorator{comp: c}).DecorateNodes(nodegraph.WithDisplayRead(ctx), []nodegraphwire.NodeID{id}); err != nil {
		t.Fatal(err)
	}
	if c.displayProjects.memberships == nil {
		t.Fatal("a display read did not fill the cache")
	}
}
