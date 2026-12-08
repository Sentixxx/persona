package linksstore

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type membershipTestHost struct {
	t                         *testing.T
	locked, applied, notified bool
	bound, unbound            string
}

func (h *membershipTestHost) WithTodoMemberships(_ context.Context, write func() error) error {
	h.locked = true
	defer func() { h.locked = false }()
	return write()
}
func (h *membershipTestHost) ApplyTodoMemberships(map[string][]db.TodoAgentRow) {
	if !h.locked {
		h.t.Fatal("projection applied without the writing lock")
	}
	h.applied = true
}
func (h *membershipTestHost) TodoMembershipsChanged(context.Context, string) {
	if h.locked || !h.applied {
		h.t.Fatal("success published before the committed projection")
	}
	h.notified = true
}
func (h *membershipTestHost) BindNodeTodo(_ context.Context, node proto.SessionTreeNode) {
	h.bound = node.TodoID
}
func (h *membershipTestHost) UnbindNodeTodo(_ context.Context, id, _, _ string) { h.unbound = id }

func TestNodeTodoWriteFailureDoesNotPublish(t *testing.T) {
	h := &membershipTestHost{t: t}
	failure := errors.New("binding write failed")
	_, err := UpdateNodeTodo(t.Context(), h, db.TaskLinkStore{}, true, "A", func() (proto.SessionTreeNode, error) {
		if !h.locked {
			t.Fatal("tree mutation started outside the writing lock")
		}
		return proto.SessionTreeNode{}, failure
	})
	if !errors.Is(err, failure) || h.locked || h.applied || h.notified {
		t.Fatalf("failed binding published a projection: err=%v host=%+v", err, h)
	}
}

func TestNodeTodoFallbackRetainsCallbacks(t *testing.T) {
	h := &membershipTestHost{t: t}
	node, err := UpdateNodeTodo(t.Context(), h, db.TaskLinkStore{}, false, "A", func() (proto.SessionTreeNode, error) {
		return proto.SessionTreeNode{MachineID: "m", SessionID: "d", TodoID: "B"}, nil
	})
	if err != nil || node.TodoID != "B" || h.unbound != "A" || h.bound != "B" || h.applied || h.notified {
		t.Fatalf("fallback lost binding callbacks: node=%+v host=%+v err=%v", node, h, err)
	}
}
