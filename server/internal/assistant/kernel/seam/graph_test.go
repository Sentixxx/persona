package seam_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/domainkit/clock"
	"github.com/nwverse/persona/server/internal/domainkit/clock/clocktest"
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

type kernelSubscriber struct {
	kernel nodegraph.Kernel
	clock  clock.Clock
	events int
}

func (s *kernelSubscriber) BindGraphKernel(k nodegraph.Kernel, c clock.Clock) {
	s.kernel, s.clock = k, c
}
func (s *kernelSubscriber) Name() string                                      { return "kernel-subscriber" }
func (s *kernelSubscriber) OnGraphEvent(context.Context, nodegraphwire.Event) { s.events++ }

type kernelSubscriberModule struct{ sub *kernelSubscriber }

func (kernelSubscriberModule) Name() seam.ModuleName    { return seam.NewModuleName("observer") }
func (m kernelSubscriberModule) Register(k seam.Kernel) { k.GraphSubscriber(m.sub) }

func TestBindGraphKernelAndClock(t *testing.T) {
	type hooksOnly struct{ nodegraph.HookSink }
	for _, mode := range []string{"kernel sink", "separate ports", "legacy sink"} {
		t.Run(mode, func(t *testing.T) {
			sub := &kernelSubscriber{}
			reg := newPorts().registry()
			reg.Register(kernelSubscriberModule{sub})
			reg.Seal()
			clk := clocktest.NewFake(time.Unix(1700000000, 0))
			g := nodegraph.NewMemGraphWithClock(clk)
			switch mode {
			case "kernel sink":
				reg.BindGraph(g)
			case "separate ports":
				reg.BindGraphKernel(hooksOnly{g}, g)
			case "legacy sink":
				reg.BindGraph(hooksOnly{g})
			}
			g.Emit(t.Context(), nodegraphwire.Event{Kind: nodegraphwire.TreeChanged})
			if sub.events != 1 {
				t.Fatalf("events = %d", sub.events)
			}
			if mode == "legacy sink" {
				if sub.kernel != nil || sub.clock != nil {
					t.Fatal("unexpected kernel on a legacy sink")
				}
			} else if sub.kernel != g || sub.clock != clk {
				t.Fatal("hook did not receive the bound kernel and its clock")
			}
		})
	}
}
