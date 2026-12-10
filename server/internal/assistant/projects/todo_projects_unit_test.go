package projects_test

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/proto"
)

type governedProjectStore struct {
	*platformtest.MemStore
	bound   []proto.SessionTreeNode
	failure error
}

func (s governedProjectStore) SessionTreeListByTodo(context.Context, string) ([]proto.SessionTreeNode, error) {
	return s.bound, s.failure
}

func TestTodoProjectReadsGovernedBindingAndLegacyFilter(t *testing.T) {
	ctx := t.Context()
	base := platformtest.NewBase(t)
	g := nodegraph.NewMemGraph()
	c := projects.New(&stubHost{FakeBase: base, graph: g})
	p, err := c.Store().CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Name: "Work", Status: "active", MasterDirectionID: "lead0001"}})
	if err != nil {
		t.Fatal(err)
	}
	parent := projects.ProjectNodeKey(p.NodeKey)
	worker := proto.SessionTreeNode{MachineID: "box", SessionID: "worker0001", ParentMachineID: parent.MachineID, ParentSessionID: parent.SessionID, TodoID: "stale-task"}
	if err := platformtest.PutTreeNode(ctx, g, worker, false); err != nil {
		t.Fatal(err)
	}
	base.SetStore(governedProjectStore{MemStore: base.MemStore(), bound: []proto.SessionTreeNode{worker}})
	got, err := projects.TodoProjects(ctx, c, []string{"task"}, func(id string) (string, string, string) { return id, "stored", "" })
	if err != nil || got["task"] != "work" {
		t.Fatalf("governed project=%v, %v", got, err)
	}
	for _, name := range []string{"work", "lead0001"} {
		id, err := c.TodoProjectFilter(ctx, name, got, func(context.Context, string) (string, error) { t.Fatal("catalog filter used KB"); return "", nil })
		if err != nil || id != "work" {
			t.Fatalf("filter %q=%q,%v", name, id, err)
		}
	}
	got["legacy"] = "old-direction"
	id, err := c.TodoProjectFilter(ctx, "old-direction", got, func(context.Context, string) (string, error) {
		t.Fatal("existing effective ID used KB")
		return "", nil
	})
	if err != nil || id != "old-direction" {
		t.Fatalf("legacy direction=%q,%v", id, err)
	}
	id, err = c.TodoProjectFilter(ctx, "KB alias", got, func(_ context.Context, name string) (string, error) {
		if name != "KB alias" {
			t.Fatal(name)
		}
		return "kb-slug", nil
	})
	if err != nil || id != "kb-slug" {
		t.Fatalf("KB alias=%q,%v", id, err)
	}
}
