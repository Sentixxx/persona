package seam_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
)

type stubGraphConstraint struct{}

func (stubGraphConstraint) Kinds() []nodegraphwire.ConnectionKind {
	return []nodegraphwire.ConnectionKind{nodegraphwire.ConnParent}
}
func (stubGraphConstraint) ValidatePut(context.Context, nodegraph.Reader, nodegraphwire.Connection) error {
	return nil
}
func (stubGraphConstraint) ValidateRemove(context.Context, nodegraph.Reader, nodegraphwire.Connection) error {
	return nil
}

type stubGraphSubscriber struct{ count *int }

func (stubGraphSubscriber) Name() string { return "stub" }
func (s stubGraphSubscriber) OnGraphEvent(context.Context, nodegraphwire.Event) {
	*s.count++
}

type stubNodeDecorator struct{}

func (stubNodeDecorator) Key() string { return "stub" }
func (stubNodeDecorator) DecorateNodes(context.Context, []nodegraphwire.NodeID) (map[nodegraphwire.NodeID]json.RawMessage, error) {
	return nil, nil
}

type stubPolicyHook struct{}

func (stubPolicyHook) Actions() []nodegraphwire.Action {
	return []nodegraphwire.Action{nodegraphwire.ActionRead}
}
func (stubPolicyHook) Evaluate(context.Context, nodegraph.Reader, nodegraphwire.NodeID, nodegraphwire.NodeID, nodegraphwire.Action) (nodegraphwire.Decision, bool, error) {
	return nodegraphwire.Decision{Allowed: true}, true, nil
}

type graphTestModule struct {
	name   string
	events *int
}

func (m graphTestModule) Name() seam.ModuleName { return seam.NewModuleName(m.name) }
func (m graphTestModule) Register(k seam.Kernel) {
	k.GraphConstraint(stubGraphConstraint{})
	k.GraphSubscriber(stubGraphSubscriber{count: m.events})
	k.NodeDecorator(stubNodeDecorator{})
	k.PolicyHook(stubPolicyHook{})
}

func TestGraphSlotsBindToSink(t *testing.T) {
	reg := newPorts().registry()
	events := 0
	reg.Register(graphTestModule{name: "alpha", events: &events})
	reg.Seal()

	g := nodegraph.NewMemGraph()
	reg.BindGraph(g)
	g.Emit(t.Context(), nodegraphwire.Event{Kind: nodegraphwire.TreeChanged})
	if events != 1 {
		t.Fatalf("events = %d, want 1", events)
	}
}

func TestGraphSlotsRejectInvalidCalls(t *testing.T) {
	assertDefect := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Fatalf("%s did not raise a defect", name)
			}
		}()
		fn()
	}

	assertDefect("BindGraph(nil)", func() {
		reg := newPorts().registry()
		reg.BindGraph(nil)
	})
	assertDefect("GraphConstraint(nil)", func() {
		reg := newPorts().registry()
		reg.Register(nilGraphHookModule{which: "constraint"})
	})
	assertDefect("GraphSubscriber(nil)", func() {
		reg := newPorts().registry()
		reg.Register(nilGraphHookModule{which: "subscriber"})
	})
	assertDefect("NodeDecorator(nil)", func() {
		reg := newPorts().registry()
		reg.Register(nilGraphHookModule{which: "decorator"})
	})
	assertDefect("PolicyHook(nil)", func() {
		reg := newPorts().registry()
		reg.Register(nilGraphHookModule{which: "policy"})
	})
}

type nilGraphHookModule struct{ which string }

func (nilGraphHookModule) Name() seam.ModuleName { return seam.NewModuleName("nilcheck") }
func (m nilGraphHookModule) Register(k seam.Kernel) {
	switch m.which {
	case "constraint":
		k.GraphConstraint(nil)
	case "subscriber":
		k.GraphSubscriber(nil)
	case "decorator":
		k.NodeDecorator(nil)
	case "policy":
		k.PolicyHook(nil)
	}
}
