package worktreediff_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/worktreediff"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type stubHost struct {
	*platformtest.FakeBase
	graph *nodegraph.MemGraph
	live  proto.Session
}

func (h *stubHost) Graph() nodegraph.Port { return h.graph }
func (h *stubHost) LiveSession(context.Context, string, string) (proto.Session, bool) {
	return h.live, h.live.SessionID != ""
}
func (stubHost) LatestTurnError(proto.Session) (string, string, string) { return "", "", "" }
func (stubHost) WithLifecycle(fn func() error) error                    { return fn() }
func (stubHost) BroadcastChanged(context.Context)                       {}

func TestTurnSettledComputesDiffAndDecoratesNode(t *testing.T) {
	ctx := context.Background()
	base := platformtest.NewBase(t)
	base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method == "git.status" {
			return map[string]any{
				"is_repo": true,
				"files": []map[string]any{
					{"path": "main.go", "index": " ", "worktree": "M", "added": 5, "deleted": 2},
				},
			}, nil
		}
		return nil, nil
	})
	g := nodegraph.NewMemGraph()
	host := &stubHost{
		FakeBase: base,
		graph:    g,
		live:     proto.Session{MachineID: "box", SessionID: "child-1", Status: proto.StatusIdle},
	}
	comp := worktreediff.New(host)
	p := platformtest.NewSeamPorts(true)
	reg := seam.NewRegistry(p, p, p, p)
	reg.Register(worktreediff.NewModule(comp))
	reg.Seal()
	reg.BindGraph(g)

	root, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1"}, time.Now())
	child, _ := sessiontree.ValidateSpawn([]proto.SessionTreeNode{root}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: "root-1", MachineID: "box", SessionID: "child-1", Title: "Writer",
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Path: "/tmp/wt"},
		Policy:    &proto.SessionTreePolicy{AllowWrite: true},
	}, time.Now())
	_ = platformtest.PutTreeNode(ctx, g, root, false)
	_ = platformtest.PutTreeNode(ctx, g, child, false)

	g.Emit(ctx, nodegraphwire.Event{
		Kind:   nodegraphwire.TurnSettled,
		NodeID: nodegraphwire.SessionNodeID("box", "child-1"),
	})

	updated, err := platformtest.GetTreeNode(ctx, g, "box", "child-1")
	if err != nil || updated == nil {
		t.Fatalf("GetTreeNode = (%+v, %v)", updated, err)
	}
	if !updated.Workspace.Dirty || updated.State != proto.SessionTreeStateInReview {
		t.Fatalf("unexpected updated node: state=%s dirty=%v summary=%q", updated.State, updated.Workspace.Dirty, updated.ArtifactSummary)
	}
	decs, err := g.Decorate(ctx, []nodegraphwire.NodeID{nodegraphwire.SessionNodeID("box", "child-1")})
	if err != nil || len(decs) == 0 {
		t.Fatalf("Decorate = (%+v, %v)", decs, err)
	}
	var gotDiff proto.SessionTreeDiffSummary
	if err := json.Unmarshal(decs[nodegraphwire.SessionNodeID("box", "child-1")][0].Payload, &gotDiff); err != nil || !gotDiff.Dirty || gotDiff.Added != 5 {
		t.Fatalf("unexpected diff decoration: %+v (%v)", gotDiff, err)
	}
}

func TestTurnSettledCleanReadOnlyChildTransitionsToWaitingNotInReview(t *testing.T) {
	ctx := context.Background()
	base := platformtest.NewBase(t)
	g := nodegraph.NewMemGraph()
	host := &stubHost{
		FakeBase: base,
		graph:    g,
		live:     proto.Session{MachineID: "box", SessionID: "ro-child", Status: proto.StatusIdle, State: "unread"},
	}
	comp := worktreediff.New(host)
	p := platformtest.NewSeamPorts(true)
	reg := seam.NewRegistry(p, p, p, p)
	reg.Register(worktreediff.NewModule(comp))
	reg.Seal()
	reg.BindGraph(g)

	root, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1"}, time.Now())
	child, _ := sessiontree.ValidateSpawn([]proto.SessionTreeNode{root}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: "root-1", MachineID: "box", SessionID: "ro-child", Title: "Read-only Reviewer",
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO},
	}, time.Now())
	_ = platformtest.PutTreeNode(ctx, g, root, false)
	_ = platformtest.PutTreeNode(ctx, g, child, false)

	g.Emit(ctx, nodegraphwire.Event{
		Kind:   nodegraphwire.TurnSettled,
		NodeID: nodegraphwire.SessionNodeID("box", "ro-child"),
	})

	updated, err := platformtest.GetTreeNode(ctx, g, "box", "ro-child")
	if err != nil || updated == nil {
		t.Fatalf("GetTreeNode = (%+v, %v)", updated, err)
	}
	if updated.State != proto.SessionTreeStateWaiting {
		t.Fatalf("clean shared_ro child state = %s, want waiting", updated.State)
	}
}

func TestModuleDefectsOnZeroOrNil(t *testing.T) {
	assertDefect := func(name string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Errorf("%s: expected defect panic", name)
				return
			}
			if _, ok := r.(defect.Defect); !ok {
				t.Errorf("%s: panic was %T, want defect.Defect", name, r)
			}
		}()
		fn()
	}
	assertDefect("New(nil)", func() { worktreediff.New(nil) })
	assertDefect("NewModule(nil)", func() { worktreediff.NewModule(nil) })
	assertDefect("zero Module.Register", func() {
		p := platformtest.NewSeamPorts(true)
		seam.NewRegistry(p, p, p, p).Register(worktreediff.Module{})
	})
}
