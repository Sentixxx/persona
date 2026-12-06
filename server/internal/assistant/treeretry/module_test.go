package treeretry_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/treeretry"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/clock/clocktest"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type stubHost struct {
	*platformtest.FakeBase
	graph     *nodegraph.MemGraph
	live      proto.Session
	turnErr   string
	turnKind  string
	turnCode  string
	capable   bool
	published []proto.SessionTreeEvent
}

func (h *stubHost) Graph() nodegraph.Port                               { return h.graph }
func (stubHost) PhysicalAliases(m string) []string                      { return []string{m} }
func (stubHost) IsMainRootSession(context.Context, string, string) bool { return false }
func (h *stubHost) LiveSession(context.Context, string, string) (proto.Session, bool) {
	return h.live, h.live.SessionID != ""
}
func (h *stubHost) LatestTurnError(proto.Session) (string, string, string) {
	return h.turnErr, h.turnKind, h.turnCode
}
func (stubHost) RuntimeConfig(context.Context) proto.SessionTreeRuntimeConfig {
	return sessiontree.DefaultRuntimeConfig()
}
func (h *stubHost) LifecycleCapable(context.Context, string) bool { return h.capable }
func (stubHost) RefusedWith(error, string) bool                   { return false }
func (stubHost) WithLifecycle(fn func() error) error              { return fn() }
func (h *stubHost) PublishReport(_ context.Context, _ proto.SessionTreeNode, ev proto.SessionTreeEvent) {
	h.published = append(h.published, ev)
}
func (stubHost) BroadcastChanged(context.Context) {}

func TestTurnSettledRetryAndDispatch(t *testing.T) {
	ctx := context.Background()
	base := platformtest.NewBase(t)
	var sent int
	base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method == assistantwire.DeviceSessionTreeIdleSend {
			sent++
			return map[string]any{}, nil
		}
		return nil, nil
	})
	start := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	fc := clocktest.NewFake(start)
	g := nodegraph.NewMemGraphWithClock(fc)
	host := &stubHost{
		FakeBase: base,
		graph:    g,
		live:     proto.Session{MachineID: "box", SessionID: "child-1", Status: proto.StatusIdle, Rev: 1, UpdatedAt: start},
		turnErr:  "rate limit 429",
		turnKind: "rate_limit",
		capable:  true,
	}
	comp := treeretry.New(host)
	p := platformtest.NewSeamPorts(true)
	reg := seam.NewRegistry(p, p, p, p)
	reg.Register(treeretry.NewModule(comp))
	reg.Seal()
	reg.BindGraph(g)

	root, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1"}, start)
	child, _ := sessiontree.ValidateSpawn([]proto.SessionTreeNode{root}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: "root-1", MachineID: "box", SessionID: "child-1", Title: "Retry",
	}, start)
	_ = platformtest.PutTreeNode(ctx, g, root, false)
	_ = platformtest.PutTreeNode(ctx, g, child, false)

	g.Emit(ctx, nodegraphwire.Event{
		Kind:   nodegraphwire.TurnSettled,
		NodeID: nodegraphwire.SessionNodeID("box", "child-1"),
	})

	afterErr, _ := platformtest.GetTreeNode(ctx, g, "box", "child-1")
	if afterErr.State != proto.SessionTreeStateRetrying || afterErr.RetryCount != 1 {
		t.Fatalf("after TurnSettled = state:%s retry:%d, want retrying/1", afterErr.State, afterErr.RetryCount)
	}
	fc.Advance(afterErr.RetryAfter.Sub(start) + time.Second)
	if n := comp.RunPass(ctx, afterErr.RetryAfter.Add(time.Second)); n != 1 || sent != 1 {
		t.Fatalf("RunPass = %d (sent=%d), want 1/1", n, sent)
	}
	afterRetry, _ := platformtest.GetTreeNode(ctx, g, "box", "child-1")
	if afterRetry.State != proto.SessionTreeStateActive {
		t.Fatalf("after RunPass state = %s, want active", afterRetry.State)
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
	assertDefect("New(nil)", func() { treeretry.New(nil) })
	assertDefect("NewModule(nil)", func() { treeretry.NewModule(nil) })
	assertDefect("zero Module.Register", func() {
		p := platformtest.NewSeamPorts(true)
		seam.NewRegistry(p, p, p, p).Register(treeretry.Module{})
	})
}
