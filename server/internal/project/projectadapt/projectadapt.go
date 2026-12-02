package projectadapt

import (
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/project"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// NormalizeProject validates a Project and converts it to its canonical record.
func NormalizeProject(record assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	var in decoder
	id := read(&in, project.ParseProjectID(string(record.ID)))
	name := read(&in, project.ParseName(record.Name))
	aliases := in.tags(record.Aliases)
	description := read(&in, project.ParseDescription(record.Description))
	scope := read(&in, project.ParseScope(record.Scope))
	profile := read(&in, project.NewProfile(name, aliases, description, scope))
	links := read(&in, project.NewLinks(in.optionalID(record.ParentID),
		read(&in, project.ParseDirectionID(string(record.MasterDirectionID))),
		read(&in, project.ParsePoolID(record.DefaultPool)), read(&in, project.ParseKBSlug(record.KBSlug))))
	placement := read(&in, project.NewPlacement(read(&in, project.ParseStatus(record.Status)),
		in.optionalID(record.MergedInto), links))
	signals := project.NewSignals(in.folders(record.Signals.Folders), in.tags(record.Signals.Repos),
		project.NewSignalText(in.tags(record.Signals.ExternalRefs), in.tags(record.Signals.Keywords)),
		project.ParseSignalPriority(record.Signals.Priority))
	version := read(&in, project.NewVersion(read(&in, project.ParseRevision(record.Revision)),
		in.at(record.CreatedAt), in.at(record.UpdatedAt)))
	value := read(&in, project.NewProjectBuilder(id, profile).Placement(placement).Signals(signals, version).Build())
	if in.err != nil {
		return assistantwire.ProjectRecord{}, in.err
	}
	return projectRecord(value), nil
}

// ValidateProjectID checks the slug used in a route.
func ValidateProjectID(raw string) error {
	var in decoder
	read(&in, project.ParseProjectID(raw))
	return in.err
}

// ValidateSubjectKind checks the kind used in a list filter.
func ValidateSubjectKind(raw string) error {
	var in decoder
	read(&in, project.ParseSubjectKind(raw))
	return in.err
}

// Apply decides one filing change and returns the record and whether to append an event.
func Apply(current *assistantwire.ProjectAssignment, proposed assistantwire.ProjectAssignment) (assistantwire.ProjectAssignmentChange, error) {
	var in decoder
	next := in.assignment(proposed)
	var old opt.Option[project.Assignment]
	if current != nil {
		old = opt.Some(in.assignment(*current))
	}
	if in.err != nil {
		return assistantwire.ProjectAssignmentChange{}, in.err
	}
	decision := read(&in, project.Decide(old, next))
	if in.err != nil {
		return assistantwire.ProjectAssignmentChange{}, in.err
	}
	var writer assignmentWriter
	decision.Accept(&writer)
	return writer.change, nil
}

type decoder struct{ err error }

func read[T any](in *decoder, result outcome.Of[T, project.Fail]) T {
	value, problem := outcome.Unpack(result)
	if problem != nil && in.err == nil {
		problem.Accept(in)
	}
	return value
}

func (in *decoder) VisitInvalid(code fail.Code, _ fail.Part) { in.recordError(code) }
func (in *decoder) VisitRefused(code fail.Code)              { in.recordError(code) }
func (in *decoder) VisitMissing(code fail.Code)              { in.recordError(code) }
func (in *decoder) VisitConflict(code fail.Code)             { in.recordError(code) }

func (in *decoder) recordError(code fail.Code) {
	if in.err == nil {
		in.err = errors.New(code.Wire())
	}
}

func (in *decoder) at(t time.Time) instant.Instant {
	if !t.IsZero() && !time.Unix(0, t.UnixNano()).Equal(t) {
		if in.err == nil {
			in.err = errors.New("project.invalid_timestamp")
		}
		var unknown instant.Instant
		return unknown
	}
	return instant.At(t)
}

func (in *decoder) optionalID(raw assistantwire.ProjectID) opt.Option[project.ProjectID] {
	if raw == "" {
		return opt.None[project.ProjectID]()
	}
	return opt.Some(read(in, project.ParseProjectID(string(raw))))
}

func (in *decoder) tags(raw []string) project.Tags {
	tags := make([]project.Tag, 0, len(raw))
	for _, tag := range raw {
		tags = append(tags, read(in, project.ParseTag(tag)))
	}
	return read(in, project.NewTags(tags))
}

func (in *decoder) folders(raw []assistantwire.ProjectFolder) project.Folders {
	folders := make([]project.Folder, 0, len(raw))
	for _, folder := range raw {
		pattern, ok := proto.CleanDirPattern(folder.Pattern)
		if !ok || !proto.ValidDirPattern(pattern) {
			if in.err == nil {
				in.err = errors.New("project.invalid_folder_pattern")
			}
			break
		}
		machine := read(in, project.ParseMachineID(string(folder.MachineID)))
		value := read(in, project.ParseFolderPattern(pattern))
		folders = append(folders, read(in, project.NewFolder(machine, value)))
	}
	return read(in, project.NewFolders(folders))
}

func (in *decoder) subject(kind, id string) project.Subject {
	return read(in, project.NewSubject(read(in, project.ParseSubjectKind(kind)), read(in, project.ParseSubjectID(id))))
}

func (in *decoder) assignment(raw assistantwire.ProjectAssignment) project.Assignment {
	subject := in.subject(raw.SubjectKind, string(raw.SubjectID))
	filing := read(in, project.NewFiling(read(in, project.ParseState(raw.State)), in.optionalID(raw.ProjectID)))
	if raw.State == "unassigned" && len(raw.Candidates) > 0 {
		ids := make([]project.ProjectID, 0, len(raw.Candidates))
		for _, id := range raw.Candidates {
			ids = append(ids, read(in, project.ParseProjectID(string(id))))
		}
		filing = read(in, project.NewCandidateFiling(ids))
	}
	lock := project.LockOpen()
	if raw.Locked {
		lock = project.LockOwner()
	}
	provenance := read(in, project.NewProvenance(read(in, project.ParseSource(raw.Source)), lock,
		read(in, project.ParseConfidence(raw.Confidence)), read(in, project.ParseReason(raw.Reason))))
	return read(in, project.NewAssignment(subject, filing, provenance, in.at(raw.UpdatedAt)))
}

func projectRecord(p project.Project) assistantwire.ProjectRecord {
	w := projectWriter{}
	w.record.ID = assistantwire.ProjectID(p.ID().Wire())
	p.Accept(&w)
	return w.record
}

type projectWriter struct{ record assistantwire.ProjectRecord }

func (w *projectWriter) VisitProject(profile project.Profile, placement project.Placement, signals project.Signals, version project.Version) {
	profile.Accept(w)
	placement.Accept(w)
	signals.Accept(w)
	version.Accept(w)
}

func (w *projectWriter) VisitProfile(name project.Name, aliases project.Tags, description project.Description, scope project.Scope) {
	w.record.Name, w.record.Description, w.record.Scope = name.Wire(), description.Wire(), scope.Wire()
	aliases.Accept(tagWriter{into: &w.record.Aliases})
}

func (w *projectWriter) VisitPlacement(status project.Status, merged opt.Option[project.ProjectID], links project.Links) {
	status.Accept(statusWriter{into: &w.record.Status})
	merged.Match(func(id project.ProjectID) { w.record.MergedInto = assistantwire.ProjectID(id.Wire()) }, func() {})
	links.Accept(w)
}

func (w *projectWriter) VisitLinks(parent opt.Option[project.ProjectID], direction project.DirectionID, pool project.PoolID, kb project.KBSlug) {
	parent.Match(func(id project.ProjectID) { w.record.ParentID = assistantwire.ProjectID(id.Wire()) }, func() {})
	w.record.MasterDirectionID, w.record.DefaultPool, w.record.KBSlug = wireids.ConversationID(direction.Wire()), pool.Wire(), kb.Wire()
}

func (w *projectWriter) VisitSignalPriority(priority project.SignalPriority) {
	w.record.Signals.Priority = priority.Wire()
}

func (w *projectWriter) VisitSignals(folders project.Folders, repos, refs, keywords project.Tags) {
	folders.Accept(w)
	repos.Accept(tagWriter{into: &w.record.Signals.Repos})
	refs.Accept(tagWriter{into: &w.record.Signals.ExternalRefs})
	keywords.Accept(tagWriter{into: &w.record.Signals.Keywords})
}

func (w *projectWriter) VisitFolder(machine project.MachineID, pattern project.FolderPattern) {
	w.record.Signals.Folders = append(w.record.Signals.Folders, assistantwire.ProjectFolder{MachineID: wireids.MachineID(machine.Wire()), Pattern: pattern.Wire()})
}

func (w *projectWriter) VisitVersion(revision project.Revision, created, updated instant.Instant) {
	w.record.Revision, w.record.CreatedAt, w.record.UpdatedAt = revision.Wire(), wireTime(created), wireTime(updated)
}

type tagWriter struct{ into *[]string }

func (w tagWriter) VisitTag(tag project.Tag) { *w.into = append(*w.into, tag.Wire()) }

type assignmentWriter struct {
	change assistantwire.ProjectAssignmentChange
}

func (w *assignmentWriter) VisitChanged(a project.Assignment) {
	w.change.Changed = true
	a.Accept(w)
}

func (w *assignmentWriter) VisitUnchanged(a project.Assignment) { a.Accept(w) }

func (w *assignmentWriter) VisitAssignment(subject project.Subject, filing project.Filing, provenance project.Provenance, at instant.Instant) {
	subject.Accept(w)
	filing.Accept(w)
	provenance.Accept(w)
	w.change.Assignment.UpdatedAt = wireTime(at)
}

func (w *assignmentWriter) VisitSubject(kind project.SubjectKind, id project.SubjectID) {
	kind.Accept(subjectKindWriter{into: &w.change.Assignment.SubjectKind})
	w.change.Assignment.SubjectID = assistantwire.ProjectSubjectID(id.Wire())
}

func (w *assignmentWriter) VisitFiling(state project.State, projectID opt.Option[project.ProjectID]) {
	state.Accept(stateWriter{into: &w.change.Assignment.State})
	projectID.Match(func(id project.ProjectID) { w.change.Assignment.ProjectID = assistantwire.ProjectID(id.Wire()) }, func() {})
}

func (w *assignmentWriter) VisitCandidates(ids project.ProjectCandidates) {
	ids.Accept(candidateWriter{into: &w.change.Assignment.Candidates})
}

type candidateWriter struct{ into *[]assistantwire.ProjectID }

func (w candidateWriter) VisitCandidate(id project.ProjectID) {
	*w.into = append(*w.into, assistantwire.ProjectID(id.Wire()))
}

func (w *assignmentWriter) VisitProvenance(source project.Source, lock project.Lock, confidence project.Confidence, reason project.Reason) {
	source.Accept(sourceWriter{into: &w.change.Assignment.Source})
	w.change.Assignment.Locked = lock.Wire()
	w.change.Assignment.Confidence = confidence.Wire()
	w.change.Assignment.Reason = reason.Wire()
}

func wireTime(at instant.Instant) time.Time { return time.Unix(0, at.Wire()).UTC() }

type statusWriter struct{ into *string }

func (w statusWriter) VisitActive()   { *w.into = "active" }
func (w statusWriter) VisitPaused()   { *w.into = "paused" }
func (w statusWriter) VisitArchived() { *w.into = "archived" }
func (w statusWriter) VisitMerged()   { *w.into = "merged" }

type subjectKindWriter struct{ into *string }

func (w subjectKindWriter) VisitSession()   { *w.into = "session" }
func (w subjectKindWriter) VisitTodo()      { *w.into = "todo" }
func (w subjectKindWriter) VisitInboxItem() { *w.into = "inbox_item" }

type stateWriter struct{ into *string }

func (w stateWriter) VisitAssigned()   { *w.into = "assigned" }
func (w stateWriter) VisitSuggested()  { *w.into = "suggested" }
func (w stateWriter) VisitUnassigned() { *w.into = "unassigned" }
func (w stateWriter) VisitHeldOut()    { *w.into = "held_out" }

type sourceWriter struct{ into *string }

func (w sourceWriter) VisitUser()            { *w.into = "user" }
func (w sourceWriter) VisitTodoLink()        { *w.into = "todo_link" }
func (w sourceWriter) VisitParentInherit()   { *w.into = "parent_inherit" }
func (w sourceWriter) VisitExplicitBinding() { *w.into = "explicit_binding" }
func (w sourceWriter) VisitRule()            { *w.into = "rule" }
func (w sourceWriter) VisitModel()           { *w.into = "model" }
func (w sourceWriter) VisitImport()          { *w.into = "import" }
