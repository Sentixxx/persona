package project

import (
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Status is the lifecycle of a Project. The zero Status is no value.
type Status struct{ status string }

// StatusActive is the active status.
func StatusActive() Status { return Status{status: "active"} }

// StatusPaused is the paused status.
func StatusPaused() Status { return Status{status: "paused"} }

// StatusArchived is the archived status.
func StatusArchived() Status { return Status{status: "archived"} }

// StatusMerged is the merged status.
func StatusMerged() Status { return Status{status: "merged"} }

// ParseStatus refuses values outside the supported status set.
func ParseStatus(raw string) (out outcome.Of[Status, Fail]) {
	switch raw {
	case "active", "paused", "archived", "merged":
		return out.Ok(Status{status: raw})
	default:
		return out.Err(invalidPart("project.invalid_status", "status"))
	}
}

// StatusVisitor handles every status.
type StatusVisitor interface {
	VisitActive()
	VisitPaused()
	VisitArchived()
	VisitMerged()
}

// Accept tells v which status applies.
func (v Status) Accept(visitor StatusVisitor) {
	switch v {
	case StatusActive():
		visitor.VisitActive()
	case StatusPaused():
		visitor.VisitPaused()
	case StatusArchived():
		visitor.VisitArchived()
	case StatusMerged():
		visitor.VisitMerged()
	default:
		defect.Raise("project.Status.Accept", "the zero Status")
	}
}

// SubjectKind is the type of item a Project can contain. The zero SubjectKind is no value.
type SubjectKind struct{ subjectKind string }

// SubjectKindSession is the session subjectKind.
func SubjectKindSession() SubjectKind { return SubjectKind{subjectKind: "session"} }

// SubjectKindTodo is the todo subjectKind.
func SubjectKindTodo() SubjectKind { return SubjectKind{subjectKind: "todo"} }

// SubjectKindInboxItem is the inbox item subjectKind.
func SubjectKindInboxItem() SubjectKind { return SubjectKind{subjectKind: "inbox_item"} }

// ParseSubjectKind refuses values outside the supported subjectKind set.
func ParseSubjectKind(raw string) (out outcome.Of[SubjectKind, Fail]) {
	switch raw {
	case "session", "todo", "inbox_item":
		return out.Ok(SubjectKind{subjectKind: raw})
	default:
		return out.Err(invalidPart("project.invalid_subject_kind", "subject.kind"))
	}
}

// SubjectKindVisitor handles every subjectKind.
type SubjectKindVisitor interface {
	VisitSession()
	VisitTodo()
	VisitInboxItem()
}

// Accept tells v which subjectKind applies.
func (v SubjectKind) Accept(visitor SubjectKindVisitor) {
	switch v {
	case SubjectKindSession():
		visitor.VisitSession()
	case SubjectKindTodo():
		visitor.VisitTodo()
	case SubjectKindInboxItem():
		visitor.VisitInboxItem()
	default:
		defect.Raise("project.SubjectKind.Accept", "the zero SubjectKind")
	}
}

// State is what has been decided about a subject's filing. The zero State is no value.
type State struct{ state string }

// StateAssigned is the assigned state.
func StateAssigned() State { return State{state: "assigned"} }

// StateSuggested is the suggested state.
func StateSuggested() State { return State{state: "suggested"} }

// StateUnassigned is the unassigned state.
func StateUnassigned() State { return State{state: "unassigned"} }

// StateHeldOut is the held out state.
func StateHeldOut() State { return State{state: "held_out"} }

// ParseState refuses values outside the supported state set.
func ParseState(raw string) (out outcome.Of[State, Fail]) {
	switch raw {
	case "assigned", "suggested", "unassigned", "held_out":
		return out.Ok(State{state: raw})
	default:
		return out.Err(invalidPart("project.invalid_state", "state"))
	}
}

// StateVisitor handles every state.
type StateVisitor interface {
	VisitAssigned()
	VisitSuggested()
	VisitUnassigned()
	VisitHeldOut()
}

// Accept tells v which state applies.
func (v State) Accept(visitor StateVisitor) {
	switch v {
	case StateAssigned():
		visitor.VisitAssigned()
	case StateSuggested():
		visitor.VisitSuggested()
	case StateUnassigned():
		visitor.VisitUnassigned()
	case StateHeldOut():
		visitor.VisitHeldOut()
	default:
		defect.Raise("project.State.Accept", "the zero State")
	}
}

// Source is the origin of a filing decision. The zero Source is no value.
type Source struct{ source string }

// SourceUser is the user source.
func SourceUser() Source { return Source{source: "user"} }

// SourceTodoLink is the todo link source.
func SourceTodoLink() Source { return Source{source: "todo_link"} }

// SourceParentInherit is the parent inherit source.
func SourceParentInherit() Source { return Source{source: "parent_inherit"} }

// SourceExplicitBinding is the explicit binding source.
func SourceExplicitBinding() Source { return Source{source: "explicit_binding"} }

// SourceRule is the rule source.
func SourceRule() Source { return Source{source: "rule"} }

// SourceModel is the model source.
func SourceModel() Source { return Source{source: "model"} }

// SourceImport is the import source.
func SourceImport() Source { return Source{source: "import"} }

// ParseSource refuses values outside the supported source set.
func ParseSource(raw string) (out outcome.Of[Source, Fail]) {
	switch raw {
	case "user", "todo_link", "parent_inherit", "explicit_binding", "rule", "model", "import":
		return out.Ok(Source{source: raw})
	default:
		return out.Err(invalidPart("project.invalid_source", "source"))
	}
}

// SourceVisitor handles every source.
type SourceVisitor interface {
	VisitUser()
	VisitTodoLink()
	VisitParentInherit()
	VisitExplicitBinding()
	VisitRule()
	VisitModel()
	VisitImport()
}

// Accept tells v which source applies.
func (v Source) Accept(visitor SourceVisitor) {
	switch v {
	case SourceUser():
		visitor.VisitUser()
	case SourceTodoLink():
		visitor.VisitTodoLink()
	case SourceParentInherit():
		visitor.VisitParentInherit()
	case SourceExplicitBinding():
		visitor.VisitExplicitBinding()
	case SourceRule():
		visitor.VisitRule()
	case SourceModel():
		visitor.VisitModel()
	case SourceImport():
		visitor.VisitImport()
	default:
		defect.Raise("project.Source.Accept", "the zero Source")
	}
}
