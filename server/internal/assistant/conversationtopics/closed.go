package conversationtopics

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// Status is a status as conversationtopics knows it: needs action, handed off or resolved. The zero Status is no
// status; only its constructors make one, and Accept raises a defect on it.
type Status struct{ status uint8 }

// StatusNeedsAction is the needs action status.
func StatusNeedsAction() Status { return Status{status: 1} }

// StatusHandedOff is the handed off status.
func StatusHandedOff() Status { return Status{status: 2} }

// StatusResolved is the resolved status.
func StatusResolved() Status { return Status{status: 3} }

// StatusVisitor is told which status it is.
type StatusVisitor interface {
	VisitNeedsAction()
	VisitHandedOff()
	VisitResolved()
}

// Accept tells v which status it is; the zero Status is a defect.
func (x Status) Accept(v StatusVisitor) {
	switch x.status {
	case 1:
		v.VisitNeedsAction()
	case 2:
		v.VisitHandedOff()
	case 3:
		v.VisitResolved()
	default:
		defect.Raise("conversationtopics.Status.Accept", "the zero Status")
	}
}

// Freshness is a freshness as conversationtopics knows it: fresh, stale, incomplete, error, unavailable or unknown.
// The zero Freshness is no freshness; only its constructors make one, and Accept raises a defect on it.
type Freshness struct{ freshness uint8 }

// FreshnessFresh is the fresh freshness.
func FreshnessFresh() Freshness { return Freshness{freshness: 1} }

// FreshnessStale is the stale freshness.
func FreshnessStale() Freshness { return Freshness{freshness: 2} }

// FreshnessIncomplete is the incomplete freshness.
func FreshnessIncomplete() Freshness { return Freshness{freshness: 3} }

// FreshnessError is the error freshness.
func FreshnessError() Freshness { return Freshness{freshness: 4} }

// FreshnessUnavailable is the unavailable freshness.
func FreshnessUnavailable() Freshness { return Freshness{freshness: 5} }

// FreshnessUnknown is the unknown freshness.
func FreshnessUnknown() Freshness { return Freshness{freshness: 6} }

// FreshnessVisitor is told which freshness it is.
type FreshnessVisitor interface {
	VisitFresh()
	VisitStale()
	VisitIncomplete()
	VisitError()
	VisitUnavailable()
	VisitUnknown()
}

// Accept tells v which freshness it is; the zero Freshness is a defect.
func (x Freshness) Accept(v FreshnessVisitor) {
	switch x.freshness {
	case 1:
		v.VisitFresh()
	case 2:
		v.VisitStale()
	case 3:
		v.VisitIncomplete()
	case 4:
		v.VisitError()
	case 5:
		v.VisitUnavailable()
	case 6:
		v.VisitUnknown()
	default:
		defect.Raise("conversationtopics.Freshness.Accept", "the zero Freshness")
	}
}

// Override is an override as conversationtopics knows it: none or user. The zero Override is no override; only its
// constructors make one, and Accept raises a defect on it.
type Override struct{ override uint8 }

// OverrideNone is the none override.
func OverrideNone() Override { return Override{override: 1} }

// OverrideUser is the user override.
func OverrideUser() Override { return Override{override: 2} }

// OverrideVisitor is told which override it is.
type OverrideVisitor interface {
	VisitNone()
	VisitUser()
}

// Accept tells v which override it is; the zero Override is a defect.
func (o Override) Accept(v OverrideVisitor) {
	switch o.override {
	case 1:
		v.VisitNone()
	case 2:
		v.VisitUser()
	default:
		defect.Raise("conversationtopics.Override.Accept", "the zero Override")
	}
}

// Tombstone is a tombstone as conversationtopics knows it: absent or present. The zero Tombstone is no tombstone; only
// its constructors make one, and Accept raises a defect on it.
type Tombstone struct{ tombstone uint8 }

// TombstoneAbsent is the absent tombstone.
func TombstoneAbsent() Tombstone { return Tombstone{tombstone: 1} }

// TombstonePresent is the present tombstone.
func TombstonePresent() Tombstone { return Tombstone{tombstone: 2} }

// TombstoneVisitor is told which tombstone it is.
type TombstoneVisitor interface {
	VisitAbsent()
	VisitPresent()
}

// Accept tells v which tombstone it is; the zero Tombstone is a defect.
func (x Tombstone) Accept(v TombstoneVisitor) {
	switch x.tombstone {
	case 1:
		v.VisitAbsent()
	case 2:
		v.VisitPresent()
	default:
		defect.Raise("conversationtopics.Tombstone.Accept", "the zero Tombstone")
	}
}

// HandoffEvidence is a handoff evidence as conversationtopics knows it: none, queued, todo or delivered.
// The zero HandoffEvidence is no handoff evidence; only its constructors make one, and Accept raises a defect on it.
type HandoffEvidence struct{ handoffEvidence uint8 }

// HandoffEvidenceNone is the none handoff evidence.
func HandoffEvidenceNone() HandoffEvidence { return HandoffEvidence{handoffEvidence: 1} }

// HandoffEvidenceQueued is the queued handoff evidence.
func HandoffEvidenceQueued() HandoffEvidence { return HandoffEvidence{handoffEvidence: 2} }

// HandoffEvidenceTodo is the todo handoff evidence.
func HandoffEvidenceTodo() HandoffEvidence { return HandoffEvidence{handoffEvidence: 3} }

// HandoffEvidenceDelivered is the delivered handoff evidence.
func HandoffEvidenceDelivered() HandoffEvidence { return HandoffEvidence{handoffEvidence: 4} }

// HandoffEvidenceVisitor is told which handoff evidence it is.
type HandoffEvidenceVisitor interface {
	VisitNone()
	VisitQueued()
	VisitTodo()
	VisitDelivered()
}

// Accept tells v which handoff evidence it is; the zero HandoffEvidence is a defect.
func (h HandoffEvidence) Accept(v HandoffEvidenceVisitor) {
	switch h.handoffEvidence {
	case 1:
		v.VisitNone()
	case 2:
		v.VisitQueued()
	case 3:
		v.VisitTodo()
	case 4:
		v.VisitDelivered()
	default:
		defect.Raise("conversationtopics.HandoffEvidence.Accept", "the zero HandoffEvidence")
	}
}

// OrganizationOutcome is an organization outcome as conversationtopics knows it: complete, incomplete or failed.
// The zero OrganizationOutcome is no organization outcome; only its constructors make one, and Accept raises a defect
// on it.
type OrganizationOutcome struct{ organizationOutcome uint8 }

// OrganizationOutcomeComplete is the complete organization outcome.
func OrganizationOutcomeComplete() OrganizationOutcome {
	return OrganizationOutcome{organizationOutcome: 1}
}

// OrganizationOutcomeIncomplete is the incomplete organization outcome.
func OrganizationOutcomeIncomplete() OrganizationOutcome {
	return OrganizationOutcome{organizationOutcome: 2}
}

// OrganizationOutcomeFailed is the failed organization outcome.
func OrganizationOutcomeFailed() OrganizationOutcome {
	return OrganizationOutcome{organizationOutcome: 3}
}

// OrganizationOutcomeVisitor is told which organization outcome it is.
type OrganizationOutcomeVisitor interface {
	VisitComplete()
	VisitIncomplete()
	VisitFailed()
}

// Accept tells v which organization outcome it is; the zero OrganizationOutcome is a defect.
func (o OrganizationOutcome) Accept(v OrganizationOutcomeVisitor) {
	switch o.organizationOutcome {
	case 1:
		v.VisitComplete()
	case 2:
		v.VisitIncomplete()
	case 3:
		v.VisitFailed()
	default:
		defect.Raise("conversationtopics.OrganizationOutcome.Accept", "the zero OrganizationOutcome")
	}
}
