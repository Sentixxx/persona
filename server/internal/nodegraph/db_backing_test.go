package nodegraph

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type stubObservedTreeBacking struct {
	observedCalls int
	spawnCalls    int
	rootCalls     int
	lastObserved  proto.SessionTreeNode
}

func (s *stubObservedTreeBacking) SessionTreeGet(context.Context, string, string) (*proto.SessionTreeNode, error) {
	return nil, nil
}
func (s *stubObservedTreeBacking) SessionTreeGetByHandle(context.Context, string, string) (*proto.SessionTreeNode, error) {
	return nil, nil
}
func (s *stubObservedTreeBacking) SessionTreeListAll(context.Context, int) ([]proto.SessionTreeNode, error) {
	return nil, nil
}
func (s *stubObservedTreeBacking) SessionTreeUpsertRoot(context.Context, proto.SessionTreeRootRequest, ...bool) (proto.SessionTreeNode, error) {
	s.rootCalls++
	return proto.SessionTreeNode{}, nil
}
func (s *stubObservedTreeBacking) SessionTreeSpawnChild(context.Context, proto.SessionTreeSpawnRequest, ...assistantwire.SessionTreeLaunchReservation) (proto.SessionTreeNode, error) {
	s.spawnCalls++
	return proto.SessionTreeNode{}, nil
}
func (s *stubObservedTreeBacking) SessionTreePatchRuntime(context.Context, proto.SessionTreeRuntimePatch, time.Time, ...proto.SessionTreeEvent) (proto.SessionTreeNode, error) {
	return proto.SessionTreeNode{}, nil
}
func (s *stubObservedTreeBacking) SessionTreeReparent(context.Context, proto.SessionTreeReparentRequest) (proto.SessionTreeNode, error) {
	return proto.SessionTreeNode{}, nil
}
func (s *stubObservedTreeBacking) SessionTreeReferenceRules(context.Context, sessiontree.NodeKey, ...string) ([]proto.SessionTreeNode, []sessiontree.NodeKey, []sessiontree.NodeKey, error) {
	return nil, nil, nil, nil
}
func (s *stubObservedTreeBacking) SessionTreeInsertObserved(_ context.Context, n proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	s.observedCalls++
	s.lastObserved = n
	return n, nil
}

func TestDBBackingUpsertSessionTreeNodePreservesObserved(t *testing.T) {
	stub := &stubObservedTreeBacking{}
	adapter := NewStoreAdapter(NewDBBacking(func() TreeBacking { return stub }, nil, nil))
	activity := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	n := proto.SessionTreeNode{
		MachineID:          "devbox",
		SessionID:          "agy-herdr-core-t1q8",
		ParentMachineID:    "local",
		ParentSessionID:    "pn_proj",
		RootMachineID:      "local",
		RootSessionID:      "root",
		Depth:              2,
		Kind:               proto.SessionTreeKindSession,
		State:              proto.SessionTreeStateWaiting,
		Observed:           true,
		ObservedActivityAt: activity,
	}
	gn := GraphNodeFromSessionTreeNode(n, false)
	out, err := adapter.UpsertNode(context.Background(), gn)
	if err != nil {
		t.Fatalf("UpsertNode: %v", err)
	}
	if stub.observedCalls != 1 || stub.spawnCalls != 0 || stub.rootCalls != 0 {
		t.Fatalf("calls = observed:%d spawn:%d root:%d, want 1/0/0", stub.observedCalls, stub.spawnCalls, stub.rootCalls)
	}
	if !stub.lastObserved.Observed || stub.lastObserved.ResumeHandle != "" || !stub.lastObserved.ObservedActivityAt.Equal(activity) {
		t.Fatalf("inserted observed node = %+v", stub.lastObserved)
	}
	if out.Labels["observed"] != "true" {
		t.Fatalf("returned node labels = %v, want observed=true", out.Labels)
	}
}
