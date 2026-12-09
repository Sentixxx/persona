package supervision

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// Role is a role as supervision knows it: worker or assistant. The zero Role is no role; only its constructors make
// one, and Accept raises a defect on it.
type Role struct{ role uint8 }

// RoleWorker is the worker role.
func RoleWorker() Role { return Role{role: 1} }

// RoleAssistant is the assistant role.
func RoleAssistant() Role { return Role{role: 2} }

// RoleVisitor is told which role it is.
type RoleVisitor interface {
	VisitWorker()
	VisitAssistant()
}

// Accept tells v which role it is; the zero Role is a defect.
func (x Role) Accept(v RoleVisitor) {
	switch x.role {
	case 1:
		v.VisitWorker()
	case 2:
		v.VisitAssistant()
	default:
		defect.Raise("supervision.Role.Accept", "the zero Role")
	}
}

// Availability is an availability as supervision knows it: available, hibernated or archived. The zero Availability is
// no availability; only its constructors make one, and Accept raises a defect on it.
type Availability struct{ availability uint8 }

// AvailabilityAvailable is the available availability.
func AvailabilityAvailable() Availability { return Availability{availability: 1} }

// AvailabilityHibernated is the hibernated availability.
func AvailabilityHibernated() Availability { return Availability{availability: 2} }

// AvailabilityArchived is the archived availability.
func AvailabilityArchived() Availability { return Availability{availability: 3} }

// AvailabilityVisitor is told which availability it is.
type AvailabilityVisitor interface {
	VisitAvailable()
	VisitHibernated()
	VisitArchived()
}

// Accept tells v which availability it is; the zero Availability is a defect.
func (a Availability) Accept(v AvailabilityVisitor) {
	switch a.availability {
	case 1:
		v.VisitAvailable()
	case 2:
		v.VisitHibernated()
	case 3:
		v.VisitArchived()
	default:
		defect.Raise("supervision.Availability.Accept", "the zero Availability")
	}
}

// Result is a result as supervision knows it: chosen, unbound, no ancestor, no common ancestor or broken tree.
// The zero Result is no result; only its constructors make one, and Accept raises a defect on it.
type Result struct{ result uint8 }

// ResultChosen is the chosen result.
func ResultChosen() Result { return Result{result: 1} }

// ResultUnbound is the unbound result.
func ResultUnbound() Result { return Result{result: 2} }

// ResultNoAncestor is the no ancestor result.
func ResultNoAncestor() Result { return Result{result: 3} }

// ResultNoCommonAncestor is the no common ancestor result.
func ResultNoCommonAncestor() Result { return Result{result: 4} }

// ResultBrokenTree is the broken tree result.
func ResultBrokenTree() Result { return Result{result: 5} }

// ResultVisitor is told which result it is.
type ResultVisitor interface {
	VisitChosen()
	VisitUnbound()
	VisitNoAncestor()
	VisitNoCommonAncestor()
	VisitBrokenTree()
}

// Accept tells v which result it is; the zero Result is a defect.
func (x Result) Accept(v ResultVisitor) {
	switch x.result {
	case 1:
		v.VisitChosen()
	case 2:
		v.VisitUnbound()
	case 3:
		v.VisitNoAncestor()
	case 4:
		v.VisitNoCommonAncestor()
	case 5:
		v.VisitBrokenTree()
	default:
		defect.Raise("supervision.Result.Accept", "the zero Result")
	}
}
