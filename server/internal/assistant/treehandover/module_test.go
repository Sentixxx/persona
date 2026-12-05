package treehandover_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/treehandover"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type stubHost struct {
	*platformtest.FakeBase
	graph    *nodegraph.MemGraph
	devices  []assistantwire.Device
	sessions []proto.Session
}

func (h *stubHost) Graph() nodegraph.Port                          { return h.graph }
func (stubHost) PhysicalAliases(m string) []string                 { return []string{m} }
func (h *stubHost) FleetMachineIDs() []string                      { return []string{"box"} }
func (h *stubHost) DecoratedSessions(string) []proto.Session       { return h.sessions }
func (h *stubHost) FleetShownSessions() map[string][]proto.Session { return nil }
func (h *stubHost) DeviceInfo(ctx context.Context, m string) (assistantwire.Device, bool) {
	return h.Device(ctx, m)
}
func (h *stubHost) LifecycleCapable(ctx context.Context, m string) bool {
	d, ok := h.Device(ctx, m)
	return ok && d.Reachable && d.SessionTreeLifecycle
}
func (stubHost) RuntimeSessionBusy(s proto.Session) bool { return s.Status == proto.StatusWorking }
func (stubHost) RefusedWith(error, string) bool          { return false }
func (stubHost) IsNoTerminalStopError(error) bool        { return false }
func (stubHost) RuntimeConfig(context.Context) proto.SessionTreeRuntimeConfig {
	return sessiontree.DefaultRuntimeConfig()
}
func (stubHost) LookupEffectivePool(context.Context, string) (proto.ExecutionPoolConfig, bool) {
	return proto.ExecutionPoolConfig{}, false
}
func (stubHost) ResolveExecutionPool(context.Context, proto.ExecutionPoolResolveRequest, i18n.Lang) (proto.ExecutionPoolResolveResult, error) {
	return proto.ExecutionPoolResolveResult{}, nil
}
func (stubHost) CompactRecoveryExtra(context.Context, string, string, int) string { return "" }
func (stubHost) PendingBrief(string, string) (string, bool)                       { return "", false }
func (stubHost) WithLifecycle(fn func() error) error                              { return fn() }
func (stubHost) LaunchSettled(context.Context, proto.SessionTreeNode) bool        { return true }
func (stubHost) LaunchResult(context.Context, assistantwire.SessionTreeOperationID, ...bool) (proto.SessionTreeNode, bool, error) {
	return proto.SessionTreeNode{}, false, nil
}
func (stubHost) StartParams(context.Context, assistantwire.Device, proto.SessionTreeNode, proto.SessionTreeSpawnRequest, *proto.ExecutionPoolResolveResult, assistantwire.SessionTreeLaunchOperation) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (h *stubHost) DispatchReservedLaunch(ctx context.Context, _ assistantwire.Device, _, planned proto.SessionTreeNode, _ proto.SessionTreeSpawnRequest, _ *proto.ExecutionPoolResolveResult, _ assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error) {
	planned.ResumeHandle = "cont-handle"
	_, _ = h.graph.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(planned, false))
	return planned, nil
}
func (h *stubHost) ContinueNode(ctx context.Context, machine, oldSession string, _ time.Time, res assistantwire.SessionTreeLaunchReservation, _ ...string) (proto.SessionTreeNode, error) {
	oldNode, _ := platformtest.GetTreeNode(ctx, h.graph, machine, oldSession)
	next := *oldNode
	next.SessionID = res.Target.String()
	next.ResumeHandle = res.Target.String()
	next.HandoverCount++
	next.HandoverPending = false
	next.PredecessorRef = oldNode.EntityRef()
	_, _ = h.graph.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(next, false))
	return next, nil
}
func (stubHost) CloseProcess(context.Context, string, string, string, bool) error { return nil }
func (stubHost) BroadcastChanged(context.Context)                                 {}

func TestHandoverPassAndCompleteCreatesContinuesEdge(t *testing.T) {
	ctx := context.Background()
	base := platformtest.NewBase(t)
	dev := assistantwire.Device{ID: "box", Reachable: true, SessionTreeLifecycle: true}
	base.SetDevices(dev)
	var prompted bool
	base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method == assistantwire.DeviceSessionTreeIdleSend {
			prompted = true
			return map[string]any{}, nil
		}
		return nil, nil
	})
	g := nodegraph.NewMemGraph()
	host := &stubHost{
		FakeBase: base,
		graph:    g,
		devices:  []assistantwire.Device{dev},
		sessions: []proto.Session{{
			MachineID: "box", SessionID: "root-1", Status: proto.StatusIdle,
			ContextTokens: 70000, ContextWindow: 100000,
		}},
	}
	comp := treehandover.New(host)
	p := platformtest.NewSeamPorts(true)
	reg := seam.NewRegistry(p, p, p, p)
	reg.Register(treehandover.NewModule(comp))
	reg.Seal()
	reg.BindGraph(g)

	if !p.Routes["POST /api/v1/sessions/tree/handover"] {
		t.Fatalf("missing handover route: %+v", p.Routes)
	}

	root, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1"}, time.Now())
	root.ResumeHandle = "root-1"
	child, _ := sessiontree.ValidateSpawn([]proto.SessionTreeNode{root}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: "root-1", MachineID: "box", SessionID: "child-1", Title: "Worker",
	}, time.Now())
	_ = platformtest.PutTreeNode(ctx, g, root, false)
	_ = platformtest.PutTreeNode(ctx, g, child, false)

	if n := comp.RunPass(ctx); n != 1 || !prompted {
		t.Fatalf("RunPass = %d (prompted=%v), want 1/true", n, prompted)
	}
	cont, err := comp.CompleteHandover(ctx, proto.SessionTreeHandoverRequest{
		Machine: "box", Session: "root-1",
		Snapshot: proto.SessionTreeHandoverSnapshot{State: "ready"},
	}, time.Time{})
	if err != nil || cont.HandoverCount != 1 {
		t.Fatalf("CompleteHandover = (%+v, %v)", cont, err)
	}
	conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnContinues})
	if err != nil || len(conns) != 1 || conns[0].Dst != nodegraphwire.SessionNodeID("box", cont.SessionID) {
		t.Fatalf("ConnContinues = (%+v, %v)", conns, err)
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
	assertDefect("New(nil)", func() { treehandover.New(nil) })
	assertDefect("NewModule(nil)", func() { treehandover.NewModule(nil) })
	assertDefect("zero Module.Register", func() {
		p := platformtest.NewSeamPorts(true)
		seam.NewRegistry(p, p, p, p).Register(treehandover.Module{})
	})
}
