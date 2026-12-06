package nodegraph

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/clock/clocktest"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeBackingStore struct {
	nodes       map[string]proto.SessionTreeNode
	rootMachine string
	rootSession string
	projects    []assistantwire.ProjectRecord
	assignments []assistantwire.ProjectAssignment
	leaders     []string
}

func (f *fakeBackingStore) GetSessionTreeNode(_ context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	n, ok := f.nodes[machine+"/"+session]
	if !ok {
		return nil, nil
	}
	cp := n
	return &cp, nil
}

func (f *fakeBackingStore) ListSessionTreeNodes(_ context.Context, _ int) ([]proto.SessionTreeNode, error) {
	out := make([]proto.SessionTreeNode, 0, len(f.nodes))
	for _, n := range f.nodes {
		out = append(out, n)
	}
	return out, nil
}

func (f *fakeBackingStore) UpsertSessionTreeNode(_ context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	f.nodes[node.MachineID+"/"+node.SessionID] = node
	return node, nil
}

func (f *fakeBackingStore) ReparentSessionTreeNode(_ context.Context, machine, session, parentMachine, parentSession string) (proto.SessionTreeNode, error) {
	n := f.nodes[machine+"/"+session]
	n.ParentMachineID, n.ParentSessionID = parentMachine, parentSession
	f.nodes[machine+"/"+session] = n
	return n, nil
}

func (f *fakeBackingStore) GetProjectRoot(_ context.Context) (string, string, error) {
	return f.rootMachine, f.rootSession, nil
}

func (f *fakeBackingStore) SetProjectRoot(_ context.Context, machine, session string) error {
	f.rootMachine, f.rootSession = machine, session
	return nil
}

func (f *fakeBackingStore) ListProjects(_ context.Context) ([]assistantwire.ProjectRecord, error) {
	return f.projects, nil
}

func (f *fakeBackingStore) ListProjectAssignments(_ context.Context) ([]assistantwire.ProjectAssignment, error) {
	return f.assignments, nil
}

func (f *fakeBackingStore) ListLeaderIDs(_ context.Context) ([]string, error) {
	return f.leaders, nil
}

func (f *fakeBackingStore) ListReferenceEdges(_ context.Context, _, _ string) ([]nodegraphwire.Connection, error) {
	return nil, nil
}

func (f *fakeBackingStore) ListWorkLinks(_ context.Context) ([]nodegraphwire.Connection, error) {
	return nil, nil
}

func TestStoreAdapterNilFallsBackToMemGraph(t *testing.T) {
	ctx := t.Context()
	sa := NewStoreAdapter(nil)
	id := nodegraphwire.SessionNodeID("box", "s1")
	if _, err := sa.UpsertNode(ctx, nodegraphwire.Node{ID: id, State: nodegraphwire.StateActive}); err != nil {
		t.Fatal(err)
	}
	got, err := sa.GetNode(ctx, id)
	if err != nil || got == nil || got.ID != id {
		t.Fatalf("GetNode = %+v, %v", got, err)
	}
}

func TestStoreAdapterBackingSynthesis(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(200, 0).UTC()
	f := &fakeBackingStore{
		rootMachine: "box",
		rootSession: "main",
		nodes: map[string]proto.SessionTreeNode{
			"box/main": {MachineID: "box", SessionID: "main", RootMachineID: "box", RootSessionID: "main", Depth: 0, CreatedAt: now, UpdatedAt: now},
			"box/pn_1": {MachineID: "box", SessionID: "pn_1", ParentMachineID: "box", ParentSessionID: "main", RootMachineID: "box", RootSessionID: "main", Depth: 1, Kind: proto.SessionTreeKindProject, ResumeHandle: "lead-1", CreatedAt: now, UpdatedAt: now},
			"box/w1":   {MachineID: "box", SessionID: "w1", ParentMachineID: "box", ParentSessionID: "pn_1", RootMachineID: "box", RootSessionID: "main", Depth: 2, CreatedAt: now, UpdatedAt: now},
		},
		projects: []assistantwire.ProjectRecord{
			{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Name: "Work", Status: "active", MasterDirectionID: "lead-1"}, NodeKey: "session:box/pn_1"},
		},
		assignments: []assistantwire.ProjectAssignment{
			{SubjectKind: "session", SubjectID: `["box","w1"]`, ProjectID: "work", State: "assigned", Source: "user", Locked: true, NodeKey: "session:box/w1"},
		},
		leaders: []string{"lead-1"},
	}
	sa := NewStoreAdapter(f)
	roots, err := sa.ListNodes(ctx, nodegraphwire.NodeFilter{Labels: map[string]string{"role": "project_root"}})
	if err != nil || len(roots) != 1 || roots[0].ID != nodegraphwire.SessionNodeID("box", "main") {
		t.Fatalf("project_root = %+v, %v", roots, err)
	}
	manages, err := sa.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnManages})
	if err != nil || len(manages) != 1 || manages[0].Src != nodegraphwire.SessionNodeID("box", "lead-1") {
		t.Fatalf("ConnManages = %+v, %v", manages, err)
	}
	belongs, err := sa.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnBelongsTo})
	if err != nil || len(belongs) != 1 || !belongs[0].Locked || belongs[0].Dst != nodegraphwire.SessionNodeID("box", "pn_1") {
		t.Fatalf("ConnBelongsTo = %+v, %v", belongs, err)
	}
}

type adapterTestIndex struct {
	GraphIndexBacking
	graphKernelBacking
	edges     []Connection
	commitErr error
	committed bool
}

func (b *adapterTestIndex) ListGraphConnections(_ context.Context, f ConnFilter) ([]Connection, error) {
	var rows []Connection
	for _, c := range b.edges {
		if matchesConnFilter(c, f) {
			rows = append(rows, c)
		}
	}
	return rows, nil
}

func (b *adapterTestIndex) CommitGraph(_ context.Context, req CommitRequest, now time.Time) (CommitReceipt, error) {
	b.committed = b.commitErr == nil
	return CommitReceipt{ID: req.ID, CommittedAt: now}, b.commitErr
}

type adapterEventRecorder struct {
	events []Event
}

func (r *adapterEventRecorder) Name() string { return "recorder" }
func (r *adapterEventRecorder) OnGraphEvent(_ context.Context, event Event) {
	r.events = append(r.events, event)
}

func TestStoreAdapterCommitClockAndEvents(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(1000, 0).UTC()
	clk := clocktest.NewFake(now)
	index := &adapterTestIndex{commitErr: ErrConflict}
	s := NewStoreAdapterWithClock(NewDBBackingWithIndex(nil, nil, nil, func() GraphIndexBacking { return index }), clk)
	k, ok := AsKernel(s)
	if !ok || k.Clock() != clk {
		t.Fatal("adapter did not expose its kernel clock")
	}
	sub := &adapterEventRecorder{}
	s.RegisterSubscriber(sub)
	req := CommitRequest{ID: "transition", Events: []Event{{Kind: nodegraphwire.TreeChanged}}}
	if _, err := k.Commit(ctx, req); !errors.Is(err, ErrConflict) || len(sub.events) != 0 {
		t.Fatalf("failed commit = %v, events %+v", err, sub.events)
	}
	index.commitErr = nil
	clk.Advance(time.Second)
	r, err := k.Commit(ctx, req)
	if err != nil || !index.committed || !r.CommittedAt.Equal(now.Add(time.Second)) || len(sub.events) != 1 ||
		!sub.events[0].Timestamp.Equal(r.CommittedAt) || sub.events[0].Kind != nodegraphwire.TreeChanged {
		t.Fatalf("commit = %+v, %v, events %+v", r, err, sub.events)
	}
}

func TestStoreAdapterGrantChainAndExpiration(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(1000, 0).UTC()
	expires := now.Add(time.Minute)
	clk := clocktest.NewFake(now)
	a, b, c := nodegraphwire.TodoNodeID("a"), nodegraphwire.TodoNodeID("b"), nodegraphwire.TodoNodeID("c")
	read, write := nodegraphwire.PermRead, nodegraphwire.PermWrite
	idx := &adapterTestIndex{edges: []Connection{
		{ID: "first", Kind: nodegraphwire.ConnLease, Src: a, Dst: b, Epoch: 1, Perms: []Perm{read, write}},
		{ID: "second", Kind: nodegraphwire.ConnLease, Src: b, Dst: c, Epoch: 2, Perms: []Perm{read}, ExpiresAt: &expires},
	}}
	s := NewStoreAdapterWithClock(NewDBBackingWithIndex(nil, nil, nil, func() GraphIndexBacking { return idx }), clk)
	auth := Authority{Principal: a, Target: c, Action: nodegraphwire.ActionRead, Perms: []Perm{read},
		Chain: []GrantHop{{Edge: "first", Epoch: 1}, {Edge: "second", Epoch: 2}}}
	check := func(a Authority, allow bool, code string) {
		t.Helper()
		d, err := s.Verify(ctx, a)
		wantErr := map[string]error{"expired": ErrExpired, "fenced": ErrFenced, "revoked": ErrNotFound}[code]
		if !errors.Is(err, wantErr) || d.Allowed != allow || d.Code != code {
			t.Fatalf("Verify(%+v) = %+v, %v", a, d, err)
		}
	}
	check(auth, true, "")
	missing := auth
	missing.Chain = []GrantHop{{Edge: "missing"}}
	check(missing, false, "revoked")
	bad := auth
	bad.Chain = slices.Clone(auth.Chain)
	bad.Chain[0].Epoch = 0
	check(bad, false, "fenced")
	bad = auth
	bad.Target = a
	check(bad, false, "invalid_chain")
	bad = auth
	bad.Action = nodegraphwire.ActionWorkspaceWrite
	check(bad, false, "permission_denied")
	bad = auth
	bad.Perms = []Perm{read, write}
	check(bad, false, "permission_escalation")
	idx.edges[1].Perms = []Perm{read, nodegraphwire.PermManage}
	check(auth, false, "permission_escalation")
	idx.edges[1].Perms = []Perm{read}
	bad = auth
	bad.ExpiresAt = &now
	check(bad, false, "expired")
	rows, err := s.ListConnections(ctx, ConnFilter{MinEpoch: 2})
	if err != nil || len(rows) != 1 || rows[0].ID != "second" {
		t.Fatalf("minimum epoch = %+v, %v", rows, err)
	}
	clk.Advance(time.Minute)
	check(auth, false, "expired")
	rows, err = s.ListConnections(ctx, ConnFilter{})
	if err != nil || len(rows) != 1 || rows[0].ID != "first" {
		t.Fatalf("at expiry = %+v, %v", rows, err)
	}
	rows, err = s.ListConnections(ctx, ConnFilter{IncludeExpired: true})
	if err != nil || len(rows) != 2 {
		t.Fatalf("include expired = %+v, %v", rows, err)
	}
}
