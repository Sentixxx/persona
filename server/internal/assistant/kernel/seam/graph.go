package seam

import (
	"strconv"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/nodegraph"
)

// GraphConstraint registers a connection constraint validator on the assistant's L0 graph.
// A nil constraint or a call after Seal is a defect.
func (k Kernel) GraphConstraint(c nodegraph.Constraint) {
	const op = "seam.Kernel.GraphConstraint"
	reg := k.registry(op)
	reg.open(op)
	if c == nil {
		defect.Raise(op, "module "+strconv.Quote(k.module.moduleName)+"'s GraphConstraint is nil")
	}
	reg.constraints = append(reg.constraints, c)
}

// GraphSubscriber registers a subscriber for committed graph events.
// A nil subscriber or a call after Seal is a defect.
func (k Kernel) GraphSubscriber(s nodegraph.Subscriber) {
	const op = "seam.Kernel.GraphSubscriber"
	reg := k.registry(op)
	reg.open(op)
	if s == nil {
		defect.Raise(op, "module "+strconv.Quote(k.module.moduleName)+"'s GraphSubscriber is nil")
	}
	reg.subscribers = append(reg.subscribers, s)
}

// NodeDecorator registers a typed node decorator keyed by Decorator.Key().
// A nil decorator or a call after Seal is a defect.
func (k Kernel) NodeDecorator(d nodegraph.Decorator) {
	const op = "seam.Kernel.NodeDecorator"
	reg := k.registry(op)
	reg.open(op)
	if d == nil {
		defect.Raise(op, "module "+strconv.Quote(k.module.moduleName)+"'s NodeDecorator is nil")
	}
	reg.decorators = append(reg.decorators, d)
}

// PolicyHook registers a graph authorization policy hook evaluated by nodegraph.Reader.Can.
// A nil hook or a call after Seal is a defect.
func (k Kernel) PolicyHook(p nodegraph.PolicyHook) {
	const op = "seam.Kernel.PolicyHook"
	reg := k.registry(op)
	reg.open(op)
	if p == nil {
		defect.Raise(op, "module "+strconv.Quote(k.module.moduleName)+"'s PolicyHook is nil")
	}
	reg.policyHooks = append(reg.policyHooks, p)
}

// BindGraph installs all registered graph constraints, subscribers, decorators, and policy hooks into sink.
// A zero Registry or a nil sink is a defect.
func (r *Registry) BindGraph(sink nodegraph.HookSink) {
	const op = "seam.Registry.BindGraph"
	r.made(op)
	if sink == nil {
		defect.Raise(op, "the HookSink is nil")
	}
	for _, c := range r.constraints {
		sink.RegisterConstraint(c)
	}
	for _, s := range r.subscribers {
		sink.RegisterSubscriber(s)
	}
	for _, d := range r.decorators {
		sink.RegisterDecorator(d)
	}
	for _, p := range r.policyHooks {
		sink.RegisterPolicyHook(p)
	}
}
