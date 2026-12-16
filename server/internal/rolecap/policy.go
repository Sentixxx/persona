package rolecap

import (
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Policy grants an effect for every domain and an execution level within a scope. The zero Policy is a defect.
type Policy struct {
	effects   [domainCount]Effect
	execLevel ExecLevel
	scope     Scope
	machines  MachineBound
}

// PolicyIn applies a preset to the given scope.
func PolicyIn(preset Preset, scope Scope) Policy {
	const op = "rolecap.PolicyIn"
	scope.known(op)
	allow, ask, deny := EffectAllow(), EffectAskOwner(), EffectDeny()
	none, read, write := ExecLevelNone(), ExecLevelReadonly(), ExecLevelIsolatedWrite()
	// The columns are observe, issue manage, project admin, dispatch, personal IO, outward and report.
	var effects [domainCount]Effect
	var exec ExecLevel
	switch preset {
	case PresetFrontline():
		effects, exec = [domainCount]Effect{deny, deny, deny, deny, deny, deny, deny}, none
	case PresetGlobalAssistant():
		effects, exec = [domainCount]Effect{allow, allow, allow, allow, allow, ask, allow}, write
	case PresetProjectMaster():
		effects, exec = [domainCount]Effect{allow, allow, ask, allow, deny, ask, allow}, read
	case PresetDispatcher():
		effects, exec = [domainCount]Effect{allow, allow, deny, allow, deny, deny, allow}, read
	case PresetVerifier():
		effects, exec = [domainCount]Effect{allow, deny, deny, deny, deny, deny, allow}, read
	case PresetWorker():
		effects, exec = [domainCount]Effect{allow, deny, deny, deny, deny, deny, allow}, write
	case PresetOperator():
		effects, exec = [domainCount]Effect{allow, allow, ask, ask, deny, ask, allow}, write
	case PresetDeployer():
		// Deploying runs build and deployment scripts through the shell, so it needs the local write level; it records
		// what it did through report and leaves outward actions (redeploying a machine, sending) to the owner.
		effects, exec = [domainCount]Effect{allow, deny, deny, deny, deny, ask, allow}, write
	default:
		defect.Raise(op, "the zero Preset")
	}
	return Policy{effects: effects, execLevel: exec, scope: scope, machines: preset.machineBound()}
}

// WithDomain overrides a capability pool effect. Use Delegate to validate the resulting child policy.
func (p Policy) WithDomain(domain Domain, effect Effect) Policy {
	const op = "rolecap.Policy.WithDomain"
	p.known(op)
	domain.known(op)
	effect.known(op)
	p.effects[domain.domain-1] = effect
	return p
}

// WithExec overrides a capability pool execution level. Use Delegate to validate the resulting child policy.
func (p Policy) WithExec(exec ExecLevel) Policy {
	const op = "rolecap.Policy.WithExec"
	p.known(op)
	exec.known(op)
	p.execLevel = exec
	return p
}

// Meet intersects two policies. Disjoint projects yield an all-denying policy scoped to the receiver's project.
func (p Policy) Meet(other Policy) Policy {
	const op = "rolecap.Policy.Meet"
	p.known(op)
	other.known(op)
	switch {
	case p.scope.Covers(other.scope):
		p.scope = other.scope
	case !other.scope.Covers(p.scope):
		denied := PolicyIn(PresetFrontline(), p.scope)
		denied.machines = p.machines.Meet(other.machines)
		return denied
	}
	for index := range p.effects {
		p.effects[index] = p.effects[index].Meet(other.effects[index])
	}
	p.execLevel = p.execLevel.Meet(other.execLevel)
	p.machines = p.machines.Meet(other.machines)
	return p
}

// Decide evaluates a tool call at target. Only self-reports and questions can apply outside the policy's scope.
func Decide(policy Policy, tool Tool, target Scope) Effect {
	policy.known("rolecap.Decide")
	domain := ClassifyTool(tool)
	if !policy.scope.Covers(target) && !domain.IsReport() {
		return EffectDeny()
	}
	return policy.effects[domain.domain-1]
}

// DecideHere evaluates a tool call within the policy's own scope.
func DecideHere(policy Policy, tool Tool) Effect {
	return Decide(policy, tool, policy.scope)
}

// ExecAtMost reports whether the policy grants at most limit for execution access.
func (p Policy) ExecAtMost(limit ExecLevel) bool {
	p.known("rolecap.Policy.ExecAtMost")
	return p.execLevel.AtMost(limit)
}

// AllowsRead reports whether the policy permits execution with read access.
func (p Policy) AllowsRead() bool {
	p.known("rolecap.Policy.AllowsRead")
	return p.execLevel.AllowsRead()
}

// AllowsWrite reports whether the policy permits execution with isolated write access.
func (p Policy) AllowsWrite() bool {
	p.known("rolecap.Policy.AllowsWrite")
	return p.execLevel.AllowsWrite()
}

// AllowsMachine reports whether a conversation under the policy may run on machine, or name it as a target.
func (p Policy) AllowsMachine(machine MachineID) bool {
	p.known("rolecap.Policy.AllowsMachine")
	return p.machines.allows(machine)
}

// AnyMachine reports whether the policy runs on every machine, with no machine bound.
func (p Policy) AnyMachine() bool {
	p.known("rolecap.Policy.AnyMachine")
	return p.machines == MachineBoundAny()
}

func (p Policy) known(op string) {
	if p.execLevel == (ExecLevel{}) {
		defect.Raise(op, "the zero Policy")
	}
}

// Delegate authorizes child only when all its capabilities and its scope fit inside parent. The machine bound is not
// compared: it is inherited instead, since every child is met with its parent at runtime (Meet keeps the narrower
// bound), so a frontline child stays valid under a deployer parent and still runs only where the parent may.
func Delegate(parent, child Policy) (out outcome.Of[Policy, Fail]) {
	const op = "rolecap.Delegate"
	parent.known(op)
	child.known(op)
	domainParts := [domainCount]string{"observe", "issue_manage", "project_admin", "dispatch", "personal_io", "outward", "report"}
	for index, effect := range child.effects {
		if !effect.AtMost(parent.effects[index]) {
			return out.Err(escalationIn(domainParts[index]))
		}
	}
	if !child.execLevel.AtMost(parent.execLevel) {
		return out.Err(escalationIn("exec"))
	}
	if !parent.scope.Covers(child.scope) {
		return out.Err(escalationIn("scope"))
	}
	return out.Ok(child)
}
