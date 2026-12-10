package observeddiscovery_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/observeddiscovery"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type stubHost struct {
	*platformtest.FakeBase
	graph    nodegraph.Port
	archived []proto.Session
	links    map[sessiontree.NodeKey]sessiontree.NodeKey
}

func (h *stubHost) Graph() nodegraph.Port                                 { return h.graph }
func (stubHost) Canonical(m string) string                                { return m }
func (stubHost) ResolvePhysicalMachine(m string) (string, []string)       { return m, []string{m} }
func (stubHost) FleetMachineIDs() []string                                { return nil }
func (stubHost) NodeSession(string, string) (proto.Session, bool)         { return proto.Session{}, false }
func (stubHost) NodeSessions(string) []proto.Session                      { return nil }
func (stubHost) FleetShownSessions() map[string][]proto.Session           { return nil }
func (stubHost) EnsureSubagentsChecked(context.Context, string, []string) {}
func (h *stubHost) SubagentParentLinks([]sessiontree.NodeKey) map[sessiontree.NodeKey]sessiontree.NodeKey {
	return h.links
}
func (h *stubHost) ArchiveSessions(context.Context) ([]proto.Session, error) { return h.archived, nil }
func (stubHost) DirectionMachines(context.Context) map[string]string         { return nil }
func (stubHost) KnownRecordedSessions(context.Context) ([]proto.Session, error) {
	return nil, nil
}
func (stubHost) TodoWorkerSupervisors(context.Context, []sessiontree.NodeKey) (map[sessiontree.NodeKey]string, error) {
	return nil, nil
}
func (stubHost) ProjectLiveSessions(s []proto.Session, _ bool) []proto.Session { return s }
func (stubHost) BroadcastChanged(context.Context)                              {}

type countingDiscoveryGraph struct {
	nodegraph.Port
	fullLists          int
	afterFirstFullList func(context.Context)
}

func (g *countingDiscoveryGraph) ListNodes(ctx context.Context, filter nodegraphwire.NodeFilter) ([]nodegraphwire.Node, error) {
	nodes, err := g.Port.ListNodes(ctx, filter)
	if filter.Kind == "" && filter.Scope == "" && len(filter.Labels) == 0 {
		g.fullLists++
		if err == nil && g.fullLists == 1 && g.afterFirstFullList != nil {
			g.afterFirstFullList(ctx)
		}
	}
	return nodes, err
}

func TestRegisterRowsFindsParentRegisteredAfterLookupListing(t *testing.T) {
	ctx := t.Context()
	g := &countingDiscoveryGraph{Port: nodegraph.NewMemGraph()}
	root, err := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "main"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := platformtest.PutTreeNode(ctx, g, root, true); err != nil {
		t.Fatal(err)
	}
	parent := proto.Session{MachineID: "box", SessionID: "parent"}
	g.afterFirstFullList = func(ctx context.Context) {
		node, err := sessiontree.PlanObservedSession(root, parent, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := platformtest.PutTreeNode(ctx, g.Port, node, false); err != nil {
			t.Fatal(err)
		}
	}
	c := observeddiscovery.New(&stubHost{FakeBase: platformtest.NewBase(t), graph: g})
	if err := c.RegisterRows(ctx, []proto.Session{
		{MachineID: "box", SessionID: "child", ParentSessionID: parent.SessionID}, parent,
	}); err != nil {
		t.Fatal(err)
	}
	child, err := platformtest.GetTreeNode(ctx, g, "box", "child")
	if err != nil || child == nil || child.ParentSessionID != parent.SessionID {
		t.Fatalf("registered child = %+v, %v, want parent %q", child, err, parent.SessionID)
	}
}

func TestRegisterRowsSharesLookupListingForKnownSessions(t *testing.T) {
	ctx := t.Context()
	g := &countingDiscoveryGraph{Port: nodegraph.NewMemGraph()}
	root, err := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "main"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := platformtest.PutTreeNode(ctx, g, root, true); err != nil {
		t.Fatal(err)
	}
	var rows []proto.Session
	for i := range 24 {
		id := fmt.Sprintf("session-%d", i)
		n := proto.SessionTreeNode{MachineID: "box", SessionID: id, ParentMachineID: root.MachineID, ParentSessionID: root.SessionID, Observed: true}
		if err := platformtest.PutTreeNode(ctx, g, n, false); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, proto.Session{MachineID: "box", SessionID: id})
	}
	c := observeddiscovery.New(&stubHost{FakeBase: platformtest.NewBase(t), graph: g})
	if err := c.RegisterRows(ctx, rows); err != nil {
		t.Fatal(err)
	}
	if g.fullLists != 1 {
		t.Fatalf("registration listed the full graph %d times for %d known sessions, want 1", g.fullLists, len(rows))
	}
}

func TestBackfillAndObservedDiscoveryEvent(t *testing.T) {
	ctx := context.Background()
	base := platformtest.NewBase(t)
	g := nodegraph.NewMemGraph()
	root, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "main-root"}, time.Now())
	_ = platformtest.PutTreeNode(ctx, g, root, true)

	host := &stubHost{
		FakeBase: base,
		graph:    g,
		archived: []proto.Session{{MachineID: "box", SessionID: "arch-1"}},
		links: map[sessiontree.NodeKey]sessiontree.NodeKey{
			{MachineID: "box", SessionID: "sub-1"}: {MachineID: "box", SessionID: "arch-1"},
		},
	}
	comp := observeddiscovery.New(host)
	p := platformtest.NewSeamPorts(true)
	reg := seam.NewRegistry(p, p, p, p)
	reg.Register(observeddiscovery.NewModule(comp))
	reg.Seal()
	reg.BindGraph(g)

	if err := comp.Backfill(ctx); err != nil {
		t.Fatal(err)
	}
	var done bool
	if _, err := base.Store().Setting(ctx, observeddiscovery.BackfillMarker, &done); err != nil || !done {
		t.Fatalf("BackfillMarker = %v, %v", done, err)
	}
	arch, err := platformtest.GetTreeNode(ctx, g, "box", "arch-1")
	if err != nil || arch == nil || !arch.Observed || arch.ParentSessionID != "main-root" {
		t.Fatalf("archived node = (%+v, %v)", arch, err)
	}

	g.Emit(ctx, nodegraphwire.Event{
		Kind: nodegraphwire.ObservedDiscoveryRequested,
		Payload: nodegraph.MarshalSessionRowsPayload([]proto.Session{
			{MachineID: "box", SessionID: "sub-1"},
			{MachineID: "box", SessionID: "sub-2", ParentSessionID: "sub-1"},
		}),
	})
	sub2, err := platformtest.GetTreeNode(ctx, g, "box", "sub-2")
	if err != nil || sub2 == nil || sub2.ParentSessionID != "sub-1" {
		t.Fatalf("sub-2 = (%+v, %v)", sub2, err)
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
	assertDefect("New(nil)", func() { observeddiscovery.New(nil) })
	assertDefect("NewModule(nil)", func() { observeddiscovery.NewModule(nil) })
	assertDefect("zero Module.Register", func() {
		p := platformtest.NewSeamPorts(true)
		seam.NewRegistry(p, p, p, p).Register(observeddiscovery.Module{})
	})
}
