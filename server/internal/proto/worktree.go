package proto

import "time"

// Work tree (Project -> Issue / Direct Session -> Resource Entities):
// Models a flexible tree where:
//   - Projects own their topology placement (zone, machines, per-machine working directories, git repo, default pool)
//     and can hold Issues, direct Sessions (not bound to any Issue), and direct Resources.
//   - Issues belong to a Project (optionally nested via Parent) and aggregate Sessions plus direct/rolled-up Resources.
//   - Sessions can belong directly to a Project OR aggregate under an Issue, and attach produced Resources (MRs, docs,
//     branches, preview links, notes).
//   - Resources polymorphically attach to a Project, Issue, or Session.

// WorkProjectID is the typed slug identifier of a Project.
type WorkProjectID string

// String returns the raw project identifier.
func (id WorkProjectID) String() string { return string(id) }

// WorkIssueID is the typed slug identifier of an Issue.
type WorkIssueID string

// String returns the raw issue identifier.
func (id WorkIssueID) String() string { return string(id) }

// WorkSessionID is the typed identifier of a tracked Session link in the work tree.
type WorkSessionID string

// String returns the raw session link identifier.
func (id WorkSessionID) String() string { return string(id) }

// WorkResourceID is the typed identifier of a Resource entity attached to a Project, Issue, or Session.
type WorkResourceID string

// String returns the raw resource identifier.
func (id WorkResourceID) String() string { return string(id) }

// WorkTargetRef is the typed identifier of the node (Project, Issue, or Session) a Resource attaches to.
type WorkTargetRef string

// String returns the raw target reference.
func (r WorkTargetRef) String() string { return string(r) }

// WorkIssueStatus is the lifecycle state of an Issue.
type WorkIssueStatus string

const (
	WorkIssueOpen       WorkIssueStatus = "open"
	WorkIssueInProgress WorkIssueStatus = "in_progress"
	WorkIssueReview     WorkIssueStatus = "review"
	WorkIssueDone       WorkIssueStatus = "done"
	WorkIssueArchived   WorkIssueStatus = "archived"
)

// Valid reports whether s is a known issue status.
func (s WorkIssueStatus) Valid() bool {
	switch s {
	case WorkIssueOpen, WorkIssueInProgress, WorkIssueReview, WorkIssueDone, WorkIssueArchived:
		return true
	}
	return false
}

// WorkResourceKind classifies an artifact/resource attached to a Project, Issue, or Session.
type WorkResourceKind string

const (
	WorkResourceMR     WorkResourceKind = "mr"
	WorkResourceDoc    WorkResourceKind = "doc"
	WorkResourceLink   WorkResourceKind = "link"
	WorkResourceBranch WorkResourceKind = "branch"
	WorkResourceNote   WorkResourceKind = "note"
)

// Valid reports whether k is a known resource kind.
func (k WorkResourceKind) Valid() bool {
	switch k {
	case WorkResourceMR, WorkResourceDoc, WorkResourceLink, WorkResourceBranch, WorkResourceNote:
		return true
	}
	return false
}

// WorkTargetKind identifies which node level a Resource is attached to.
type WorkTargetKind string

const (
	WorkTargetProject WorkTargetKind = "project"
	WorkTargetIssue   WorkTargetKind = "issue"
	WorkTargetSession WorkTargetKind = "session"
)

// Valid reports whether k is a known attachment target kind.
func (k WorkTargetKind) Valid() bool {
	return k == WorkTargetProject || k == WorkTargetIssue || k == WorkTargetSession
}

// WorkProject is a top-level project node owning topology placement, per-machine directories, and default pool.
type WorkProject struct {
	ID          WorkProjectID     `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Repo        string            `json:"repo,omitempty"`
	Zone        TopologyZoneID    `json:"zone,omitempty"`
	Machines    []string          `json:"machines,omitempty"`
	MachineDirs map[string]string `json:"machine_dirs,omitempty"`
	DefaultPool ExecutionPoolID   `json:"default_pool,omitempty"`
	Updated     time.Time         `json:"updated,omitempty"`
}

// WorkIssue is a trackable unit of work inside a Project, optionally nested under a parent Issue.
type WorkIssue struct {
	ID          WorkIssueID     `json:"id"`
	Project     WorkProjectID   `json:"project"`
	Parent      WorkIssueID     `json:"parent,omitempty"`
	Title       string          `json:"title"`
	Description string          `json:"description,omitempty"`
	Status      WorkIssueStatus `json:"status"`
	Pool        ExecutionPoolID `json:"pool,omitempty"`
	Labels      []string        `json:"labels,omitempty"`
	Created     time.Time       `json:"created,omitempty"`
	Updated     time.Time       `json:"updated,omitempty"`
}

// WorkSessionLink attaches an Agent session to a Project (directly or aggregated under an Issue).
type WorkSessionLink struct {
	ID         WorkSessionID   `json:"id"`
	Project    WorkProjectID   `json:"project,omitempty"`
	Issue      WorkIssueID     `json:"issue,omitempty"`
	Title      string          `json:"title,omitempty"`
	Machine    string          `json:"machine,omitempty"`
	SessionRef string          `json:"session_ref,omitempty"`
	Pool       ExecutionPoolID `json:"pool,omitempty"`
	Runtime    string          `json:"runtime,omitempty"`
	Model      string          `json:"model,omitempty"`
	Cwd        string          `json:"cwd,omitempty"`
	State      string          `json:"state,omitempty"`
	Updated    time.Time       `json:"updated,omitempty"`
}

// WorkResource is an artifact (MR/PR, doc, link, branch, note) attached to a Project, Issue, or Session.
type WorkResource struct {
	ID         WorkResourceID   `json:"id"`
	TargetKind WorkTargetKind   `json:"target_kind"`
	TargetRef  WorkTargetRef    `json:"target_ref"`
	Kind       WorkResourceKind `json:"kind"`
	Title      string           `json:"title"`
	URL        string           `json:"url,omitempty"`
	Status     string           `json:"status,omitempty"`
	Summary    string           `json:"summary,omitempty"`
	Updated    time.Time        `json:"updated,omitempty"`
}

// WorkTreeConfig is stored in settings under execution.worktree.
type WorkTreeConfig struct {
	Projects  []WorkProject     `json:"projects,omitempty"`
	Issues    []WorkIssue       `json:"issues,omitempty"`
	Sessions  []WorkSessionLink `json:"sessions,omitempty"`
	Resources []WorkResource    `json:"resources,omitempty"`
}

// WorkTreeView is GET /api/v1/work/tree.
type WorkTreeView struct {
	Revision  int64             `json:"revision"`
	Projects  []WorkProject     `json:"projects"`
	Issues    []WorkIssue       `json:"issues"`
	Sessions  []WorkSessionLink `json:"sessions"`
	Resources []WorkResource    `json:"resources"`
}
