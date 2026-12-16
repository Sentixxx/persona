package rolecap

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// Domain groups tools by the authority they require. The zero Domain is a defect.
type Domain struct{ domain uint8 }

const (
	observe = iota + 1
	issueManage
	projectAdmin
	dispatch
	personalIO
	outward
	report
	domainCount = report
)

// DomainObserve covers read-only queries about work and its state.
func DomainObserve() Domain { return Domain{domain: observe} }

// DomainIssueManage covers managing to-dos, directions and task records.
func DomainIssueManage() Domain { return Domain{domain: issueManage} }

// DomainProjectAdmin covers changing projects and their configuration.
func DomainProjectAdmin() Domain { return Domain{domain: projectAdmin} }

// DomainDispatch covers starting, directing and supervising agents and work.
func DomainDispatch() Domain { return Domain{domain: dispatch} }

// DomainPersonalIO covers personal data and system settings.
func DomainPersonalIO() Domain { return Domain{domain: personalIO} }

// DomainOutward covers external or irreversible actions and unclassified tools.
func DomainOutward() Domain { return Domain{domain: outward} }

// DomainReport covers reports and questions made on the caller's own behalf.
func DomainReport() Domain { return Domain{domain: report} }

// DomainVisitor is told which domain it is.
type DomainVisitor interface {
	VisitObserve()
	VisitIssueManage()
	VisitProjectAdmin()
	VisitDispatch()
	VisitPersonalIO()
	VisitOutward()
	VisitReport()
}

// Accept tells v which domain it is.
func (d Domain) Accept(v DomainVisitor) {
	d.known("rolecap.Domain.Accept")
	switch d.domain {
	case observe:
		v.VisitObserve()
	case issueManage:
		v.VisitIssueManage()
	case projectAdmin:
		v.VisitProjectAdmin()
	case dispatch:
		v.VisitDispatch()
	case personalIO:
		v.VisitPersonalIO()
	case outward:
		v.VisitOutward()
	case report:
		v.VisitReport()
	}
}

// IsObserve reports whether d covers read-only work queries.
func (d Domain) IsObserve() bool { return d.is(DomainObserve()) }

// IsIssueManage reports whether d covers managing work records.
func (d Domain) IsIssueManage() bool { return d.is(DomainIssueManage()) }

// IsProjectAdmin reports whether d covers project administration.
func (d Domain) IsProjectAdmin() bool { return d.is(DomainProjectAdmin()) }

// IsDispatch reports whether d covers dispatch and supervision.
func (d Domain) IsDispatch() bool { return d.is(DomainDispatch()) }

// IsPersonalIO reports whether d covers personal data and settings.
func (d Domain) IsPersonalIO() bool { return d.is(DomainPersonalIO()) }

// IsOutward reports whether d covers external or irreversible actions.
func (d Domain) IsOutward() bool { return d.is(DomainOutward()) }

// IsReport reports whether d covers the caller's own reporting.
func (d Domain) IsReport() bool { return d.is(DomainReport()) }

func (d Domain) is(domain Domain) bool {
	d.known("rolecap.Domain")
	return d == domain
}

func (d Domain) known(op string) {
	if d.domain == 0 || d.domain > domainCount {
		defect.Raise(op, "an unknown Domain")
	}
}

// Effect is the decision to deny, ask the owner, or allow a tool call. The zero Effect is a defect.
type Effect struct{ effect uint8 }

// EffectDeny forbids the call.
func EffectDeny() Effect { return Effect{effect: 1} }

// EffectAskOwner requires the owner's approval.
func EffectAskOwner() Effect { return Effect{effect: 2} }

// EffectAllow permits the call.
func EffectAllow() Effect { return Effect{effect: 3} }

// EffectVisitor is told which effect it is.
type EffectVisitor interface {
	VisitDeny()
	VisitAskOwner()
	VisitAllow()
}

// Accept tells v which effect it is.
func (e Effect) Accept(v EffectVisitor) {
	switch e {
	case EffectDeny():
		v.VisitDeny()
	case EffectAskOwner():
		v.VisitAskOwner()
	case EffectAllow():
		v.VisitAllow()
	default:
		defect.Raise("rolecap.Effect.Accept", "the zero Effect")
	}
}

// IsDeny reports whether e forbids the call.
func (e Effect) IsDeny() bool {
	e.known("rolecap.Effect.IsDeny")
	return e == EffectDeny()
}

// IsAskOwner reports whether e requires approval.
func (e Effect) IsAskOwner() bool {
	e.known("rolecap.Effect.IsAskOwner")
	return e == EffectAskOwner()
}

// IsAllow reports whether e permits the call.
func (e Effect) IsAllow() bool {
	e.known("rolecap.Effect.IsAllow")
	return e == EffectAllow()
}

// Meet returns the stricter of two effects.
func (e Effect) Meet(other Effect) Effect {
	if e.AtMost(other) {
		return e
	}
	return other
}

// AtMost reports whether e grants at most the authority that other grants.
func (e Effect) AtMost(other Effect) bool {
	const op = "rolecap.Effect.AtMost"
	e.known(op)
	other.known(op)
	return e.effect <= other.effect
}

func (e Effect) known(op string) {
	if e.effect == 0 {
		defect.Raise(op, "the zero Effect")
	}
}

// ExecLevel is the authority to execute with no access, read-only access, or isolated write access.
// The zero ExecLevel is a defect.
type ExecLevel struct{ execLevel uint8 }

// ExecLevelNone forbids execution access.
func ExecLevelNone() ExecLevel { return ExecLevel{execLevel: 1} }

// ExecLevelReadonly permits reading.
func ExecLevelReadonly() ExecLevel { return ExecLevel{execLevel: 2} }

// ExecLevelIsolatedWrite permits reading and writing in isolation.
func ExecLevelIsolatedWrite() ExecLevel { return ExecLevel{execLevel: 3} }

// ExecLevelVisitor is told which execution level it is.
type ExecLevelVisitor interface {
	VisitNone()
	VisitReadonly()
	VisitIsolatedWrite()
}

// Accept tells v which execution level it is.
func (e ExecLevel) Accept(v ExecLevelVisitor) {
	switch e {
	case ExecLevelNone():
		v.VisitNone()
	case ExecLevelReadonly():
		v.VisitReadonly()
	case ExecLevelIsolatedWrite():
		v.VisitIsolatedWrite()
	default:
		defect.Raise("rolecap.ExecLevel.Accept", "the zero ExecLevel")
	}
}

// AllowsRead reports whether e permits reading.
func (e ExecLevel) AllowsRead() bool {
	e.known("rolecap.ExecLevel.AllowsRead")
	return e.execLevel >= ExecLevelReadonly().execLevel
}

// AllowsWrite reports whether e permits isolated writing.
func (e ExecLevel) AllowsWrite() bool {
	e.known("rolecap.ExecLevel.AllowsWrite")
	return e == ExecLevelIsolatedWrite()
}

// Meet returns the stricter of two execution levels.
func (e ExecLevel) Meet(other ExecLevel) ExecLevel {
	if e.AtMost(other) {
		return e
	}
	return other
}

// AtMost reports whether e grants at most the access that other grants.
func (e ExecLevel) AtMost(other ExecLevel) bool {
	const op = "rolecap.ExecLevel.AtMost"
	e.known(op)
	other.known(op)
	return e.execLevel <= other.execLevel
}

func (e ExecLevel) known(op string) {
	if e.execLevel == 0 {
		defect.Raise(op, "the zero ExecLevel")
	}
}

// Preset names a built-in role capability policy. The zero Preset is a defect.
type Preset struct{ preset uint8 }

// PresetFrontline denies all capabilities.
func PresetFrontline() Preset { return Preset{preset: 1} }

// PresetGlobalAssistant is the global assistant preset.
func PresetGlobalAssistant() Preset { return Preset{preset: 2} }

// PresetProjectMaster is the project master preset.
func PresetProjectMaster() Preset { return Preset{preset: 3} }

// PresetDispatcher is the dispatcher preset.
func PresetDispatcher() Preset { return Preset{preset: 4} }

// PresetVerifier is the verifier preset.
func PresetVerifier() Preset { return Preset{preset: 5} }

// PresetWorker is the worker preset.
func PresetWorker() Preset { return Preset{preset: 6} }

// PresetOperator is the operator preset.
func PresetOperator() Preset { return Preset{preset: 7} }

// PresetDeployer is the deployer preset: it integrates accepted work, runs the build and deployment scripts, checks
// the service's health and rolls back, on the hub's own machine only.
func PresetDeployer() Preset { return Preset{preset: 8} }

// PresetVisitor is told which preset it is.
type PresetVisitor interface {
	VisitFrontline()
	VisitGlobalAssistant()
	VisitProjectMaster()
	VisitDispatcher()
	VisitVerifier()
	VisitWorker()
	VisitOperator()
	VisitDeployer()
}

// Accept tells v which preset it is.
func (p Preset) Accept(v PresetVisitor) {
	switch p {
	case PresetFrontline():
		v.VisitFrontline()
	case PresetGlobalAssistant():
		v.VisitGlobalAssistant()
	case PresetProjectMaster():
		v.VisitProjectMaster()
	case PresetDispatcher():
		v.VisitDispatcher()
	case PresetVerifier():
		v.VisitVerifier()
	case PresetWorker():
		v.VisitWorker()
	case PresetOperator():
		v.VisitOperator()
	case PresetDeployer():
		v.VisitDeployer()
	default:
		defect.Raise("rolecap.Preset.Accept", "the zero Preset")
	}
}

// IsFrontline reports whether p is the frontline preset.
func (p Preset) IsFrontline() bool { return p.is(PresetFrontline()) }

// IsGlobalAssistant reports whether p is the global assistant preset.
func (p Preset) IsGlobalAssistant() bool { return p.is(PresetGlobalAssistant()) }

// IsProjectMaster reports whether p is the project master preset.
func (p Preset) IsProjectMaster() bool { return p.is(PresetProjectMaster()) }

// IsDispatcher reports whether p is the dispatcher preset.
func (p Preset) IsDispatcher() bool { return p.is(PresetDispatcher()) }

// IsVerifier reports whether p is the verifier preset.
func (p Preset) IsVerifier() bool { return p.is(PresetVerifier()) }

// IsWorker reports whether p is the worker preset.
func (p Preset) IsWorker() bool { return p.is(PresetWorker()) }

// IsOperator reports whether p is the operator preset.
func (p Preset) IsOperator() bool { return p.is(PresetOperator()) }

// IsDeployer reports whether p is the deployer preset.
func (p Preset) IsDeployer() bool { return p.is(PresetDeployer()) }

// AllowsMachine reports whether a conversation under p may run on machine: every preset runs anywhere except the
// deployer, which runs only on the hub's own machine (MachineIDLocal).
func (p Preset) AllowsMachine(machine MachineID) bool {
	return p.machineBound().allows(machine)
}

func (p Preset) machineBound() MachineBound {
	if p.IsDeployer() {
		return MachineBoundLocal()
	}
	return MachineBoundAny()
}

func (p Preset) is(preset Preset) bool {
	if p.preset == 0 {
		defect.Raise("rolecap.Preset", "the zero Preset")
	}
	return p == preset
}

// MachineBound is the set of machines a policy may run on: any machine, or only the hub's own.
// The zero MachineBound is a defect.
type MachineBound struct{ machineBound uint8 }

// MachineBoundAny lets a policy run on any machine.
func MachineBoundAny() MachineBound { return MachineBound{machineBound: 2} }

// MachineBoundLocal lets a policy run only on the hub's own machine (MachineIDLocal).
func MachineBoundLocal() MachineBound { return MachineBound{machineBound: 1} }

// MachineBoundVisitor is told which machine bound it is.
type MachineBoundVisitor interface {
	VisitAnyMachine()
	VisitLocalMachine()
}

// Accept tells v which machine bound it is.
func (b MachineBound) Accept(v MachineBoundVisitor) {
	switch b {
	case MachineBoundAny():
		v.VisitAnyMachine()
	case MachineBoundLocal():
		v.VisitLocalMachine()
	default:
		defect.Raise("rolecap.MachineBound.Accept", "the zero MachineBound")
	}
}

// AtMost reports whether b admits at most the machines that other admits.
func (b MachineBound) AtMost(other MachineBound) bool {
	const op = "rolecap.MachineBound.AtMost"
	b.known(op)
	other.known(op)
	return b.machineBound <= other.machineBound
}

// Meet returns the narrower of two machine bounds.
func (b MachineBound) Meet(other MachineBound) MachineBound {
	if b.AtMost(other) {
		return b
	}
	return other
}

func (b MachineBound) allows(machine MachineID) bool {
	const op = "rolecap.MachineBound.allows"
	b.known(op)
	if machine == (MachineID{}) {
		defect.Raise(op, "the zero MachineID")
	}
	return b == MachineBoundAny() || machine == MachineIDLocal()
}

func (b MachineBound) known(op string) {
	if b.machineBound == 0 {
		defect.Raise(op, "the zero MachineBound")
	}
}
