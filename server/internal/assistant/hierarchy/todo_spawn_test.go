package hierarchy_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/hierarchy"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type todoSpawnHost struct {
	*stubHost
	bound []proto.SessionTreeNode
}

func (*todoSpawnHost) HasRuntime() bool { return true }
func (h *todoSpawnHost) BindNodeTodo(_ context.Context, n proto.SessionTreeNode) {
	h.bound = append(h.bound, n)
}

// Pin the existing optional MCP field and its path through SpawnChild and the
// host's governed-binding/cache adapter; the DB writer's transaction is covered
// by db.TestSessionTreeTodoBindingUsesTaskLinks.
func TestTreeSpawnOptionalTodoBinding(t *testing.T) {
	ctx := t.Context()
	base := platformtest.NewBase(t)
	base.SetDevices(assistantwire.Device{ID: "box", Reachable: true})
	base.SetSessions("box", proto.Session{MachineID: "box", SessionID: "parent", Status: proto.StatusIdle, Cwd: "/repo"})
	base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		return map[string]any{"session": proto.Session{MachineID: "box", SessionID: "runtime0001"}}, nil
	})
	g := nodegraph.NewMemGraph()
	h := &todoSpawnHost{stubHost: &stubHost{FakeBase: base, graph: g, agentSurface: true, caller: sessiontree.NodeKey{MachineID: "box", SessionID: "parent"}}}
	c := hierarchy.New(h)
	ports := platformtest.NewSeamPorts(true)
	reg := seam.NewRegistry(ports, ports, ports, ports)
	reg.Register(hierarchy.NewModule(c))
	reg.Seal()
	reg.BindGraph(g)
	for _, id := range []string{"todo_work", ""} {
		args, _ := json.Marshal(map[string]any{"title": "Worker " + id, "prompt": "Work", "base_cwd": "/repo", "todo_id": id})
		out, ok, err := reg.RunTool(ctx, "tree_spawn", args)
		if !ok || err != nil {
			t.Fatalf("tree_spawn(%q)=%s, %v, %v", id, out, ok, err)
		}
		var result struct {
			MachineID string `json:"machine_id"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal([]byte(out), &result); err != nil {
			t.Fatal(err)
		}
		n, err := c.Store().SessionTreeGet(ctx, result.MachineID, result.SessionID)
		if err != nil || n == nil || n.TodoID != id {
			t.Fatalf("node=%+v, %v; want todo %q", n, err, id)
		}
	}
	if len(h.bound) != 1 || h.bound[0].TodoID != "todo_work" {
		t.Fatalf("binding adapter=%+v", h.bound)
	}
}
