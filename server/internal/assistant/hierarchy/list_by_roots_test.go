package hierarchy

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type perRootStore struct {
	Store
	byRoot map[sessiontree.NodeKey][]proto.SessionTreeNode
	calls  int
}

func (s *perRootStore) SessionTreeListByRoot(_ context.Context, machine, session string) ([]proto.SessionTreeNode, error) {
	s.calls++
	return s.byRoot[sessiontree.NodeKey{MachineID: strings.TrimSpace(machine), SessionID: strings.TrimSpace(session)}], nil
}

type batchRootStore struct{ perRootStore }

func (s *batchRootStore) SessionTreeListByRoots(_ context.Context, roots []sessiontree.NodeKey) (map[sessiontree.NodeKey][]proto.SessionTreeNode, error) {
	out := make(map[sessiontree.NodeKey][]proto.SessionTreeNode)
	for _, r := range roots {
		k := sessiontree.NodeKey{MachineID: strings.TrimSpace(r.MachineID), SessionID: strings.TrimSpace(r.SessionID)}
		if nodes, ok := s.byRoot[k]; ok {
			out[k] = nodes
		}
	}
	return out, nil
}

// The one-read path lists roots in the caller's order, repeats a repeated root and trims keys, as the per-root
// path does.
func TestListByRootsBatchMatchesPerRoot(t *testing.T) {
	node := func(root, id string) proto.SessionTreeNode {
		return proto.SessionTreeNode{MachineID: "m", SessionID: id, RootMachineID: "m", RootSessionID: root}
	}
	data := map[sessiontree.NodeKey][]proto.SessionTreeNode{
		{MachineID: "m", SessionID: "a"}: {node("a", "a"), node("a", "a-1")},
		{MachineID: "m", SessionID: "b"}: {node("b", "b")},
	}
	roots := []sessiontree.NodeKey{{MachineID: "m", SessionID: "b"}, {MachineID: " m", SessionID: "a "}, {MachineID: "m", SessionID: "none"}, {MachineID: "m", SessionID: "b"}}
	per := &perRootStore{byRoot: data}
	want, err := listByRoots(t.Context(), per, roots)
	if err != nil {
		t.Fatal(err)
	}
	batch := &batchRootStore{perRootStore{byRoot: data}}
	got, err := listByRoots(t.Context(), batch, roots)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) || len(got) != 4 {
		t.Fatalf("batched = %+v, per root = %+v", got, want)
	}
	if batch.calls != 0 {
		t.Fatalf("batched path made %d per-root reads", batch.calls)
	}
}
