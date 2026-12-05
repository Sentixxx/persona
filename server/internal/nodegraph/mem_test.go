package nodegraph

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodegraphwire"
)

type testConstraint struct {
	err error
}

func (c testConstraint) Kinds() []nodegraphwire.ConnectionKind {
	return []nodegraphwire.ConnectionKind{nodegraphwire.ConnParent}
}

func (c testConstraint) ValidatePut(_ context.Context, g Reader, next nodegraphwire.Connection) error {
	// Ensure Constraint can read through g without deadlocking.
	if _, err := g.ListConnections(context.Background(), nodegraphwire.ConnFilter{Src: &next.Src}); err != nil {
		return err
	}
	return c.err
}

func (c testConstraint) ValidateRemove(_ context.Context, _ Reader, _ nodegraphwire.Connection) error {
	return nil
}

type testSubscriber struct {
	mu   sync.Mutex
	name string
	g    Port
	evs  []nodegraphwire.Event
}

func (s *testSubscriber) Name() string { return s.name }

func (s *testSubscriber) OnGraphEvent(ctx context.Context, ev nodegraphwire.Event) {
	// Verify MemGraph does not hold its lock across Subscriber callbacks.
	_, _ = s.g.ListNodes(ctx, nodegraphwire.NodeFilter{})
	s.mu.Lock()
	s.evs = append(s.evs, ev)
	s.mu.Unlock()
}

type testDecorator struct{}

func (testDecorator) Key() string { return "badge" }

func (testDecorator) DecorateNodes(_ context.Context, ids []nodegraphwire.NodeID) (map[nodegraphwire.NodeID]json.RawMessage, error) {
	out := make(map[nodegraphwire.NodeID]json.RawMessage, len(ids))
	for _, id := range ids {
		out[id] = json.RawMessage(`{"ok":true}`)
	}
	return out, nil
}

type testPolicy struct{}

func (testPolicy) Actions() []nodegraphwire.Action {
	return []nodegraphwire.Action{nodegraphwire.ActionMessage}
}

func (testPolicy) Evaluate(_ context.Context, _ Reader, src, dst nodegraphwire.NodeID, _ nodegraphwire.Action) (nodegraphwire.Decision, bool, error) {
	if src == dst {
		return nodegraphwire.Decision{Allowed: true}, true, nil
	}
	return nodegraphwire.Decision{Allowed: false, Reason: "blocked"}, true, nil
}

func TestMemGraphCRUDHooksAndConcurrency(t *testing.T) {
	ctx := t.Context()
	g := NewMemGraph()
	sub := &testSubscriber{name: "sub", g: g}
	g.RegisterSubscriber(sub)
	g.RegisterDecorator(testDecorator{})
	g.RegisterPolicyHook(testPolicy{})

	rootID := nodegraphwire.SessionNodeID("box", "root")
	p1ID := nodegraphwire.SessionNodeID("box", "p1")
	cID := nodegraphwire.SessionNodeID("box", "c1")

	if _, err := g.UpsertNode(ctx, nodegraphwire.Node{ID: rootID, State: nodegraphwire.StateActive, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.UpsertNode(ctx, nodegraphwire.Node{ID: p1ID, State: nodegraphwire.StateActive}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.UpsertNode(ctx, nodegraphwire.Node{ID: cID, State: nodegraphwire.StateActive}); err != nil {
		t.Fatal(err)
	}

	if _, err := g.PutConnection(ctx, nodegraphwire.Connection{Src: cID, Dst: rootID, Kind: nodegraphwire.ConnParent, Source: nodegraphwire.SourceRuntime}); err != nil {
		t.Fatal(err)
	}
	// Replacing single-parent ConnParent replaces rootID with p1ID atomically.
	if _, err := g.PutConnection(ctx, nodegraphwire.Connection{Src: cID, Dst: p1ID, Kind: nodegraphwire.ConnParent, Source: nodegraphwire.SourceUser}); err != nil {
		t.Fatal(err)
	}
	conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &cID, Kind: nodegraphwire.ConnParent})
	if err != nil || len(conns) != 1 || conns[0].Dst != p1ID {
		t.Fatalf("ConnParent replace failed: %+v, %v", conns, err)
	}

	dec, err := g.Decorate(ctx, []nodegraphwire.NodeID{cID})
	if err != nil || len(dec[cID]) != 1 || dec[cID][0].Key != "badge" {
		t.Fatalf("Decorate = %+v, %v", dec, err)
	}
	d, err := g.Can(ctx, cID, p1ID, nodegraphwire.ActionMessage)
	if err != nil || d.Allowed || d.Reason != "blocked" {
		t.Fatalf("Can = %+v, %v", d, err)
	}

	wantErr := errors.New("owner_lock")
	g.RegisterConstraint(testConstraint{err: wantErr})
	if _, err := g.PutConnection(ctx, nodegraphwire.Connection{Src: cID, Dst: rootID, Kind: nodegraphwire.ConnParent}); !errors.Is(err, wantErr) {
		t.Fatalf("Constraint err = %v, want %v", err, wantErr)
	}
	if len(sub.evs) == 0 {
		t.Fatal("expected subscriber events")
	}

	// Concurrent reads/writes must stay race-free.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			id := nodegraphwire.SessionNodeID("box", string(rune('a'+i)))
			_, _ = g.UpsertNode(ctx, nodegraphwire.Node{ID: id, State: nodegraphwire.StateActive})
			_, _ = g.ListNodes(ctx, nodegraphwire.NodeFilter{})
		})
	}
	wg.Wait()
}
