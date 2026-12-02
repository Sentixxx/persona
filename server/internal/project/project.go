package project

import (
	"slices"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Profile names and describes a Project. The zero Profile is missing its name.
type Profile struct {
	name        Name
	aliases     Tags
	description Description
	scope       Scope
}

// NewProfile makes the descriptive part of a Project.
func NewProfile(name Name, aliases Tags, description Description, scope Scope) (out outcome.Of[Profile, Fail]) {
	if name == (Name{}) {
		return out.Err(invalidPart("project.invalid_name", "name"))
	}
	return out.Ok(Profile{name: name, aliases: aliases, description: description, scope: scope})
}

// ProfileVisitor receives the descriptive fields.
type ProfileVisitor interface {
	VisitProfile(Name, Tags, Description, Scope)
}

// Accept tells v the descriptive fields.
func (p Profile) Accept(v ProfileVisitor) {
	if p.name == (Name{}) {
		defect.Raise("project.Profile.Accept", "the zero Profile")
	}
	v.VisitProfile(p.name, p.aliases, p.description, p.scope)
}

// Links holds a Project's optional references. The zero Links is missing its references.
type Links struct {
	parentID          opt.Option[ProjectID]
	masterDirectionID DirectionID
	defaultPool       PoolID
	kbSlug            KBSlug
}

// NewLinks records the optional references.
func NewLinks(parent opt.Option[ProjectID], direction DirectionID, pool PoolID, kb KBSlug) (out outcome.Of[Links, Fail]) {
	if opt.Fold(parent, func(id ProjectID) bool { return id == (ProjectID{}) }, func() bool { return false }) {
		return out.Err(invalidPart("project.invalid_parent", "parent"))
	}
	return out.Ok(Links{parentID: parent, masterDirectionID: direction, defaultPool: pool, kbSlug: kb})
}

// LinksVisitor receives a Project's optional references.
type LinksVisitor interface {
	VisitLinks(opt.Option[ProjectID], DirectionID, PoolID, KBSlug)
}

// Accept tells v the optional references.
func (l Links) Accept(v LinksVisitor) {
	v.VisitLinks(l.parentID, l.masterDirectionID, l.defaultPool, l.kbSlug)
}

// Placement holds a Project's lifecycle and references. The zero Placement is missing its status.
type Placement struct {
	status     Status
	mergedInto opt.Option[ProjectID]
	links      Links
}

// NewPlacement requires a merge target exactly when the Project is merged.
func NewPlacement(status Status, mergedInto opt.Option[ProjectID], links Links) (out outcome.Of[Placement, Fail]) {
	if status == (Status{}) {
		return out.Err(invalidPart("project.invalid_status", "status"))
	}
	if (status == StatusMerged()) == mergedInto.IsNone() ||
		opt.Fold(mergedInto, func(id ProjectID) bool { return id == (ProjectID{}) }, func() bool { return false }) {
		return out.Err(invalidPart("project.invalid_merge_target", "merged.into"))
	}
	return out.Ok(Placement{status: status, mergedInto: mergedInto, links: links})
}

// PlacementVisitor receives the lifecycle and references.
type PlacementVisitor interface {
	VisitPlacement(Status, opt.Option[ProjectID], Links)
}

// Accept tells v the lifecycle and references.
func (p Placement) Accept(v PlacementVisitor) {
	if p.status == (Status{}) {
		defect.Raise("project.Placement.Accept", "the zero Placement")
	}
	v.VisitPlacement(p.status, p.mergedInto, p.links)
}

// Folder is a computer and folder pattern used as a signal. The zero Folder is missing its pattern.
type Folder struct {
	machine MachineID
	pattern FolderPattern
}

// NewFolder records where a pattern applies.
func NewFolder(machine MachineID, pattern FolderPattern) (out outcome.Of[Folder, Fail]) {
	if machine == (MachineID{}) || pattern == (FolderPattern{}) {
		return out.Err(invalidPart("project.invalid_folder", "folder"))
	}
	return out.Ok(Folder{machine: machine, pattern: pattern})
}

// Folders is an ordered set of folder signals. The zero Folders is empty.
type Folders struct{ folders []Folder }

// NewFolders copies the folder signals.
func NewFolders(folders []Folder) (out outcome.Of[Folders, Fail]) {
	for _, folder := range folders {
		if folder == (Folder{}) {
			return out.Err(invalidPart("project.invalid_folder", "folder"))
		}
	}
	return out.Ok(Folders{folders: slices.Clone(folders)})
}

// FoldersVisitor is told every folder pattern in order.
type FoldersVisitor interface {
	VisitFolder(MachineID, FolderPattern)
}

// Accept tells v the folder patterns in order.
func (f Folders) Accept(v FoldersVisitor) {
	for _, folder := range f.folders {
		v.VisitFolder(folder.machine, folder.pattern)
	}
}

// Signals holds hints a sorter can consider. The zero Signals is missing its hints.
type Signals struct {
	folders  Folders
	repos    Tags
	text     SignalText
	priority SignalPriority
}

// SignalText contains external-reference and title-keyword signals. The zero SignalText is empty.
type SignalText struct {
	externalRefs Tags
	keywords     Tags
}

// NewSignalText groups textual signals.
func NewSignalText(externalRefs, keywords Tags) SignalText {
	return SignalText{externalRefs: externalRefs, keywords: keywords}
}

// NewSignals groups the available hints.
func NewSignals(folders Folders, repos Tags, text SignalText, priority SignalPriority) Signals {
	return Signals{folders: folders, repos: repos, text: text, priority: priority}
}

// SignalsVisitor receives the rule priority and groups of hints.
type SignalsVisitor interface {
	VisitSignalPriority(SignalPriority)
	VisitSignals(Folders, Tags, Tags, Tags)
}

// Accept tells v the priority and groups of hints.
func (s Signals) Accept(v SignalsVisitor) {
	v.VisitSignalPriority(s.priority)
	v.VisitSignals(s.folders, s.repos, s.text.externalRefs, s.text.keywords)
}

// Project is a place to file sessions, to-dos, and Inbox items. The zero Project is missing its identity.
type Project struct {
	id        ProjectID
	profile   Profile
	placement Placement
	signals   Signals
	version   Version
}

// ProjectPlacementStep asks for the lifecycle and references. The zero ProjectPlacementStep is a skipped stage without identity and profile.
type ProjectPlacementStep struct{ projectPlacementStep Project }

// ProjectSignalsStep asks for the hints and version. The zero ProjectSignalsStep is a skipped stage without identity, profile, and placement.
type ProjectSignalsStep struct{ projectSignalsStep Project }

// ProjectBuilder validates a complete Project. The zero ProjectBuilder is missing its parts.
type ProjectBuilder struct{ projectBuilder Project }

// NewProjectBuilder starts a Project with its identity and name.
func NewProjectBuilder(id ProjectID, profile Profile) ProjectPlacementStep {
	return ProjectPlacementStep{projectPlacementStep: Project{id: id, profile: profile}}
}

// Placement adds the lifecycle and references.
func (s ProjectPlacementStep) Placement(placement Placement) ProjectSignalsStep {
	p := s.projectPlacementStep
	p.placement = placement
	return ProjectSignalsStep{projectSignalsStep: p}
}

// Signals adds the hints and stored version.
func (s ProjectSignalsStep) Signals(signals Signals, version Version) ProjectBuilder {
	p := s.projectSignalsStep
	p.signals, p.version = signals, version
	return ProjectBuilder{projectBuilder: p}
}

// Build checks the Project's parts and rejects self-references.
func (b ProjectBuilder) Build() (out outcome.Of[Project, Fail]) {
	p := b.projectBuilder
	switch {
	case p.id == (ProjectID{}):
		return out.Err(invalidPart("project.invalid_id", "id"))
	case p.profile.name == (Name{}):
		return out.Err(invalidPart("project.invalid_name", "name"))
	case p.placement.status == (Status{}):
		return out.Err(invalidPart("project.invalid_status", "status"))
	case p.version == (Version{}):
		return out.Err(invalidPart("project.invalid_version", "version"))
	case p.placement.links.parentID == opt.Some(p.id):
		return out.Err(invalidPart("project.self_parent", "parent"))
	case p.placement.mergedInto == opt.Some(p.id):
		return out.Err(invalidPart("project.self_merge", "merged.into"))
	}
	return out.Ok(p)
}

// ProjectVisitor receives the Project's description and stored version.
type ProjectVisitor interface {
	VisitProject(Profile, Placement, Signals, Version)
}

// ID is this Project's identity.
func (p Project) ID() ProjectID {
	p.known("project.Project.ID")
	return p.id
}

// Accept tells v how the Project is described.
func (p Project) Accept(v ProjectVisitor) {
	p.known("project.Project.Accept")
	v.VisitProject(p.profile, p.placement, p.signals, p.version)
}

func (p Project) known(op string) {
	if p.id == (ProjectID{}) {
		defect.Raise(op, "the zero Project")
	}
}
