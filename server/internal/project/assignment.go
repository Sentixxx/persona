package project

import (
	"cmp"
	"slices"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Subject is an item that may be filed. The zero Subject is missing its identity.
type Subject struct {
	kind SubjectKind
	id   SubjectID
}

// NewSubject identifies a supported item.
func NewSubject(kind SubjectKind, id SubjectID) (out outcome.Of[Subject, Fail]) {
	if kind == (SubjectKind{}) || id == (SubjectID{}) {
		return out.Err(invalidPart("project.invalid_subject", "subject"))
	}
	return out.Ok(Subject{kind: kind, id: id})
}

// SubjectVisitor is told a subject's kind and identity.
type SubjectVisitor interface{ VisitSubject(SubjectKind, SubjectID) }

// Accept tells v the subject's kind and identity.
func (s Subject) Accept(v SubjectVisitor) {
	if s.kind == (SubjectKind{}) {
		defect.Raise("project.Subject.Accept", "the zero Subject")
	}
	v.VisitSubject(s.kind, s.id)
}

// Filing holds a subject's state and possible Project. The zero Filing is missing its state.
type Filing struct {
	state      State
	project    opt.Option[ProjectID]
	candidates ProjectCandidates
}

// NewFiling requires a Project for assigned and suggested states, and its absence for the other states.
func NewFiling(state State, project opt.Option[ProjectID]) (out outcome.Of[Filing, Fail]) {
	switch state {
	case StateAssigned(), StateSuggested():
		if opt.Fold(project, func(id ProjectID) bool { return id == (ProjectID{}) }, func() bool { return true }) {
			return out.Err(invalidPart("project.assignment_needs_project", "project"))
		}
	case StateUnassigned(), StateHeldOut():
		if !project.IsNone() {
			return out.Err(invalidPart("project.assignment_has_project", "project"))
		}
	default:
		return out.Err(invalidPart("project.invalid_state", "state"))
	}
	return out.Ok(Filing{state: state, project: project})
}

// ProjectCandidates contains distinct Project IDs. The zero ProjectCandidates is empty.
type ProjectCandidates struct{ projectCandidates []ProjectID }

// ProjectCandidateVisitor is told the identity of each candidate.
type ProjectCandidateVisitor interface{ VisitCandidate(ProjectID) }

// Accept visits the candidates in ID order.
func (c ProjectCandidates) Accept(v ProjectCandidateVisitor) {
	for _, id := range c.projectCandidates {
		v.VisitCandidate(id)
	}
}

// NewCandidateFiling records an unresolved choice across multiple distinct Projects.
func NewCandidateFiling(ids []ProjectID) (out outcome.Of[Filing, Fail]) {
	ordered := slices.Clone(ids)
	slices.SortFunc(ordered, func(a, b ProjectID) int { return cmp.Compare(a.project, b.project) })
	ordered = slices.Compact(ordered)
	if len(ordered) < 2 || ordered[0] == (ProjectID{}) {
		return out.Err(invalidPart("project.invalid_id", "candidates"))
	}
	return out.Ok(Filing{state: StateUnassigned(), candidates: ProjectCandidates{projectCandidates: ordered}})
}

// FilingVisitor receives a state and its optional Project.
type FilingVisitor interface {
	VisitFiling(State, opt.Option[ProjectID])
	VisitCandidates(ProjectCandidates)
}

// Accept tells v the filing.
func (f Filing) Accept(v FilingVisitor) {
	if f.state == (State{}) {
		defect.Raise("project.Filing.Accept", "the zero Filing")
	}
	v.VisitFiling(f.state, f.project)
	v.VisitCandidates(f.candidates)
}

// Lock describes whether only the owner may change a filing. The zero Lock is open.
type Lock struct{ lock bool }

// LockOpen permits a later proposal.
func LockOpen() Lock { return Lock{} }

// LockOwner protects an owner choice.
func LockOwner() Lock { return Lock{lock: true} }

// Wire is whether the filing is locked. Adapters only.
func (l Lock) Wire() bool { return l.lock }

// Confidence is a score from zero to one. The zero Confidence is a score of zero.
type Confidence struct{ confidence float64 }

// ParseConfidence refuses non-finite or out-of-range scores.
func ParseConfidence(raw float64) (out outcome.Of[Confidence, Fail]) {
	if !(raw >= 0 && raw <= 1) {
		return out.Err(invalidPart("project.invalid_confidence", "confidence"))
	}
	return out.Ok(Confidence{confidence: raw})
}

// Wire is the confidence score. Adapters only.
func (c Confidence) Wire() float64 { return c.confidence }

// Provenance records why a subject was filed. The zero Provenance is missing its source.
type Provenance struct {
	source     Source
	lock       Lock
	confidence Confidence
	reason     Reason
}

// NewProvenance accepts a lock from an owner or from the owner-filing import.
func NewProvenance(source Source, lock Lock, confidence Confidence, reason Reason) (out outcome.Of[Provenance, Fail]) {
	if source == (Source{}) {
		return out.Err(invalidPart("project.invalid_source", "source"))
	}
	if lock == LockOwner() && source != SourceUser() && source != SourceImport() {
		return out.Err(invalidPart("project.invalid_lock", "lock"))
	}
	return out.Ok(Provenance{source: source, lock: lock, confidence: confidence, reason: reason})
}

// ProvenanceVisitor is told where a filing came from.
type ProvenanceVisitor interface {
	VisitProvenance(Source, Lock, Confidence, Reason)
}

// Accept tells v the source and evidence.
func (p Provenance) Accept(v ProvenanceVisitor) {
	if p.source == (Source{}) {
		defect.Raise("project.Provenance.Accept", "the zero Provenance")
	}
	v.VisitProvenance(p.source, p.lock, p.confidence, p.reason)
}

// Assignment records one subject's filing. The zero Assignment is missing its subject.
type Assignment struct {
	subject    Subject
	filing     Filing
	provenance Provenance
	updatedAt  instant.Instant
}

// NewAssignment validates a filing, including whether the source can hold it out.
func NewAssignment(subject Subject, filing Filing, provenance Provenance, at instant.Instant) (out outcome.Of[Assignment, Fail]) {
	switch {
	case subject == (Subject{}):
		return out.Err(invalidPart("project.invalid_subject", "subject"))
	case filing.state == (State{}):
		return out.Err(invalidPart("project.invalid_state", "state"))
	case provenance.source == (Source{}):
		return out.Err(invalidPart("project.invalid_source", "source"))
	case !at.Known():
		return out.Err(invalidPart("project.invalid_assignment_time", "updated.at"))
	case filing.state == StateHeldOut() && provenance.source != SourceUser() &&
		(provenance.source != SourceImport() || provenance.lock != LockOwner()):
		return out.Err(invalidPart("project.owner_required", "state"))
	}
	return out.Ok(Assignment{subject: subject, filing: filing, provenance: provenance, updatedAt: at})
}

// AssignmentVisitor is told the assignment's filing, origin and time.
type AssignmentVisitor interface {
	VisitAssignment(Subject, Filing, Provenance, instant.Instant)
}

// Accept tells v about the recorded choice.
func (a Assignment) Accept(v AssignmentVisitor) {
	a.known("project.Assignment.Accept")
	v.VisitAssignment(a.subject, a.filing, a.provenance, a.updatedAt)
}

func (a Assignment) known(op string) {
	if a.subject == (Subject{}) {
		defect.Raise(op, "the zero Assignment")
	}
}

// Decision describes whether a proposed filing changes the current one. The zero Decision is missing its assignment.
type Decision struct {
	assignment Assignment
	change     changeFlag
}

type changeFlag struct{ changed bool }

// DecisionVisitor is told the resulting assignment and whether it changed.
type DecisionVisitor interface {
	VisitChanged(Assignment)
	VisitUnchanged(Assignment)
}

// Accept tells v the assignment and whether to record a new decision.
func (d Decision) Accept(v DecisionVisitor) {
	d.assignment.known("project.Decision.Accept")
	if d.change.changed {
		v.VisitChanged(d.assignment)
	} else {
		v.VisitUnchanged(d.assignment)
	}
}

// Decide applies a proposal to one subject. Only the owner may change a locked filing.
func Decide(current opt.Option[Assignment], proposed Assignment) outcome.Of[Decision, Fail] {
	proposed.known("project.Decide")
	if proposed.provenance.source == SourceUser() {
		proposed.provenance.lock = LockOwner()
	}
	return opt.Fold(current, func(old Assignment) outcome.Of[Decision, Fail] {
		return decideRecorded(old, proposed)
	}, func() (out outcome.Of[Decision, Fail]) {
		return out.Ok(Decision{assignment: proposed, change: changeFlag{changed: true}})
	})
}

func decideRecorded(old, proposed Assignment) (out outcome.Of[Decision, Fail]) {
	old.known("project.Decide")
	switch {
	case old.subject != proposed.subject:
		return out.Err(invalidPart("project.assignment_subject_mismatch", "subject"))
	case old.provenance.lock == LockOwner() && proposed.provenance.source != SourceUser():
		return out.Ok(Decision{assignment: old})
	case old.filing.state == proposed.filing.state && old.filing.project == proposed.filing.project &&
		slices.Equal(old.filing.candidates.projectCandidates, proposed.filing.candidates.projectCandidates) && old.provenance == proposed.provenance:
		return out.Ok(Decision{assignment: old})
	default:
		return out.Ok(Decision{assignment: proposed, change: changeFlag{changed: true}})
	}
}
