package nodegraph

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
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
	now := time.Now().UTC()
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
