package teamadapt

import "errors"

// ReusePolicy chooses a binding from a delegate and its Candidates, HasLeader and AllowNew.
type ReusePolicy interface {
	Decide(input Record) Record
}

// HarnessPolicy maps Intent, HasProject, HasDirectory and CanIsolate to a harness and permission.
type HarnessPolicy interface {
	Resolve(input Record) (Record, bool)
}

// Digest summarizes RouteKey, Status, Text and Links for the next turn.
type Digest interface {
	Build(input Record) Record
}

// Registry is ready at its zero value. Register pure implementations before sharing
// it for concurrent reads. An empty name selects the default without a fallback.
type Registry struct {
	reuse   policies[ReusePolicy]
	harness policies[HarnessPolicy]
	digest  policies[Digest]
}

type policies[Policy any] map[string]Policy

func (policies *policies[Policy]) register(name string, policy Policy) error {
	if _, exists := (*policies)[name]; exists || name == "" {
		return errors.New("policy name must be nonempty and unique")
	}
	if *policies == nil {
		*policies = make(map[string]Policy)
	}
	(*policies)[name] = policy
	return nil
}

func (policies policies[Policy]) lookup(name, defaultName string, builtin Policy) (Policy, bool) {
	if policy, found := policies[name]; found {
		return policy, false
	}
	return builtin, name != "" && name != defaultName
}

func (registry *Registry) RegisterReuse(name string, policy ReusePolicy) error {
	if policy == nil || name == "default-main" {
		return errors.New("expected a reuse policy and a non-reserved name")
	}
	return registry.reuse.register(name, policy)
}

func (registry *Registry) RegisterHarness(name string, policy HarnessPolicy) error {
	if policy == nil || name == "off" || name == "default" {
		return errors.New("expected a harness policy and a non-reserved name")
	}
	return registry.harness.register(name, policy)
}

func (registry *Registry) RegisterDigest(name string, policy Digest) error {
	if policy == nil || name == "default" {
		return errors.New("expected a digest and a non-reserved name")
	}
	return registry.digest.register(name, policy)
}

// Decide looks up a reuse policy and returns Kind, RouteID, Reason and Fallback.
func (registry *Registry) Decide(name string, input Record) Record {
	policy, fallback := registry.reuse.lookup(name, "default-main", mainPolicy{})
	result := policy.Decide(input)
	result.Fallback = fallback
	return result
}

// Resolve looks up a harness policy and returns its settings, Allowed and Fallback.
func (registry *Registry) Resolve(name string, input Record) Record {
	policy, fallback := registry.harness.lookup(name, "off", offPolicy{})
	if name == "default" {
		policy, fallback = defaultHarness{}, false
	}
	result, allowed := policy.Resolve(input)
	result.Allowed, result.Fallback = allowed, fallback
	return result
}

// Build looks up a digest policy and reports a fallback alongside the summary.
func (registry *Registry) Build(name string, input Record) Record {
	policy, fallback := registry.digest.lookup(name, "default", defaultDigest{})
	result := policy.Build(input)
	result.Fallback = fallback
	return result
}
