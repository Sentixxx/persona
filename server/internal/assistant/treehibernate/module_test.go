package treehibernate_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/treehibernate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type stubHost struct {
	*platformtest.FakeBase
	graph   *nodegraph.MemGraph
	devices []assistantwire.Device
}

func (h *stubHost) Graph() nodegraph.Port                           { return h.graph }
func (h *stubHost) HasRuntime() bool                                { return len(h.devices) > 0 }
func (stubHost) PhysicalAliases(m string) []string                  { return []string{m} }
func (stubHost) ResolvePhysicalMachine(m string) (string, []string) { return m, []string{m} }
func (h *stubHost) FleetMachineIDs() []string {
	var out []string
	for _, d := range h.devices {
		out = append(out, d.ID)
	}
	return out
}
func (h *stubHost) DecoratedSessions(m string) []proto.Session {
	list, _ := h.Sessions(context.Background(), m)
	return list
}
func (h *stubHost) DecoratedSession(m, sid string) (proto.Session, bool) {
	return h.Session(context.Background(), m, sid)
}
func (stubHost) FleetShownSessions() map[string][]proto.Session { return nil }
func (h *stubHost) LiveSession(ctx context.Context, m, sid string) (proto.Session, bool) {
	return h.Session(ctx, m, sid)
}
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
func (stubHost) ApplyModel(context.Context, string, map[string]any) error { return nil }
func (stubHost) ResumeLauncher(context.Context, string, string) (string, error) {
	return "claude", nil
}
func (stubHost) VerifiedWorktree(context.Context, proto.SessionTreeNode) (string, error) {
	return "", nil
}
func (stubHost) WithLifecycle(fn func() error) error { return fn() }
func (stubHost) PendingLaunchOps(context.Context) ([]assistantwire.SessionTreeLaunchOperation, error) {
	return nil, nil
}
func (stubHost) ClaimResume(_ context.Context, n proto.SessionTreeNode, _ int, _ ...assistantwire.SessionTreeLaunchReservation) (proto.SessionTreeNode, error) {
	return n, nil
}
func (stubHost) SendStart(context.Context, string, assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error) {
	return proto.SessionTreeNode{}, nil
}
func (stubHost) AttachHandle(_ context.Context, n proto.SessionTreeNode, handle string) (proto.SessionTreeNode, error) {
	n.ResumeHandle = handle
	return n, nil
}
func (stubHost) FinishHandover(_ context.Context, n proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	return n, nil
}
func (stubHost) SyncFoldLink(proto.SessionTreeNode)                                          {}
func (stubHost) DeliverEvent(context.Context, proto.SessionTreeNode, proto.SessionTreeEvent) {}
func (stubHost) BroadcastChanged(context.Context)                                            {}

func TestModuleRegistrationAndIdleHibernatePass(t *testing.T) {
	ctx := context.Background()
	base := platformtest.NewBase(t)
	dev := assistantwire.Device{ID: "box", Reachable: true, SessionTreeLifecycle: true}
	base.SetDevices(dev)
	now := time.Now().UTC()
	base.SetSessions("box",
		proto.Session{
			MachineID: "box", SessionID: "child-idle", Status: proto.StatusIdle,
			LastText: "done", Rev: 1, UpdatedAt: now.Add(-150 * time.Minute),
		},
		proto.Session{
			MachineID: "box", SessionID: "resident-idle", Status: proto.StatusIdle,
			LastText: "resident work", Rev: 1, UpdatedAt: now.Add(-150 * time.Minute),
		},
	)
	stopCalls := 0
	base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		switch method {
		case assistantwire.DeviceSessionTreeStop:
			stopCalls++
			tval := true
			return map[string]any{"stopped": &tval}, nil
		case "session.screen":
			return map[string]any{"text": "idle", "status": "idle"}, nil
		case assistantwire.DeviceSessionItems:
			return map[string]any{"to_seq": 1}, nil
		}
		return nil, nil
	})
	g := nodegraph.NewMemGraph()
	host := &stubHost{FakeBase: base, graph: g, devices: []assistantwire.Device{dev}}
	comp := treehibernate.New(host)
	p := platformtest.NewSeamPorts(true)
	reg := seam.NewRegistry(p, p, p, p)
	reg.Register(treehibernate.NewModule(comp))
	reg.Seal()
	reg.BindGraph(g)

	if !p.Routes["POST /api/v1/sessions/tree/resume"] {
		t.Fatalf("missing resume route: %+v", p.Routes)
	}

	root, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1"}, now.Add(-3*time.Hour))
	child, _ := sessiontree.ValidateSpawn([]proto.SessionTreeNode{root}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: "root-1", MachineID: "box", SessionID: "child-idle", Title: "Idle",
	}, now.Add(-3*time.Hour))
	child.ResumeHandle = "child-idle"
	resident := proto.SessionTreeNode{
		MachineID: "box", SessionID: "resident-idle", ParentMachineID: "box", ParentSessionID: "root-1",
		RootMachineID: "box", RootSessionID: "root-1", Depth: 1, Kind: proto.SessionTreeKindSession,
		State: proto.SessionTreeStateActive, CreatedAt: now.Add(-3 * time.Hour), UpdatedAt: now.Add(-150 * time.Minute),
		ResumeHandle: "resident-idle",
	}
	_ = platformtest.PutTreeNode(ctx, g, root, false)
	_ = platformtest.PutTreeNode(ctx, g, child, false)
	_ = platformtest.PutTreeNode(ctx, g, resident, false)
	residentGraphNode, err := g.GetNode(ctx, nodegraphwire.SessionNodeID("box", "resident-idle"))
	if err != nil || residentGraphNode == nil {
		t.Fatalf("load resident graph node: node=%+v err=%v", residentGraphNode, err)
	}
	residentGraphNode.Labels["resident"] = "true"
	if _, err := g.UpsertNode(ctx, *residentGraphNode); err != nil {
		t.Fatalf("label resident graph node: %v", err)
	}
	residentForSchedule := resident
	residentForSchedule.Resident = true
	if err := comp.ScheduleHibernateDue(ctx, residentForSchedule, now, proto.HibernateReasonIdleTimeout, 3*time.Hour); err != nil {
		t.Fatalf("ScheduleHibernateDue(resident): %v", err)
	}

	decisions := comp.RunPass(ctx, now)
	if len(decisions) != 1 || stopCalls != 1 {
		t.Fatalf("RunPass = %+v (stopCalls=%d), want only the non-resident hibernated", decisions, stopCalls)
	}
	got, _ := platformtest.GetTreeNode(ctx, g, "box", "child-idle")
	if !got.Hibernated || got.Hibernating {
		t.Fatalf("after RunPass node = hibernated:%v hibernating:%v, want true/false", got.Hibernated, got.Hibernating)
	}
	residentAfter, _ := platformtest.GetTreeNode(ctx, g, "box", "resident-idle")
	if residentAfter == nil || !residentAfter.Resident || residentAfter.Hibernated || residentAfter.Hibernating {
		t.Fatalf("after RunPass resident node = %+v, want resident and live", residentAfter)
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
	assertDefect("New(nil)", func() { treehibernate.New(nil) })
	assertDefect("NewModule(nil)", func() { treehibernate.NewModule(nil) })
	assertDefect("zero Module.Register", func() {
		p := platformtest.NewSeamPorts(true)
		seam.NewRegistry(p, p, p, p).Register(treehibernate.Module{})
	})
}
