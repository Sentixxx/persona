package proto

import "time"

// SessionTreeNodeKind is an optional aggregation label for a homogeneous Session node.
// All nodes share the exact same schema and lifecycle regardless of kind.
type SessionTreeNodeKind string

const (
	SessionTreeKindSession SessionTreeNodeKind = "session"
	SessionTreeKindIssue   SessionTreeNodeKind = "issue"
	SessionTreeKindProject SessionTreeNodeKind = "project"
)

// Valid reports whether k is empty (defaults to session) or a known aggregation label.
func (k SessionTreeNodeKind) Valid() bool {
	switch k {
	case "", SessionTreeKindSession, SessionTreeKindIssue, SessionTreeKindProject:
		return true
	}
	return false
}

// SessionTreeState is the durable orchestration state of a node in a Session tree.
type SessionTreeState string

const (
	SessionTreeStateActive    SessionTreeState = "active"
	SessionTreeStateWaiting   SessionTreeState = "waiting"
	SessionTreeStateInReview  SessionTreeState = "in_review"
	SessionTreeStateNeedsYou  SessionTreeState = "needs_you"
	SessionTreeStateCompleted SessionTreeState = "completed"
	SessionTreeStateFailed    SessionTreeState = "failed"
	SessionTreeStateCanceled  SessionTreeState = "canceled"
)

// Valid reports whether st is a recognized session tree state.
func (st SessionTreeState) Valid() bool {
	switch st {
	case SessionTreeStateActive, SessionTreeStateWaiting, SessionTreeStateInReview,
		SessionTreeStateNeedsYou, SessionTreeStateCompleted, SessionTreeStateFailed,
		SessionTreeStateCanceled:
		return true
	}
	return false
}

// Terminal reports whether the node no longer consumes active concurrency budget.
func (st SessionTreeState) Terminal() bool {
	switch st {
	case SessionTreeStateCompleted, SessionTreeStateFailed, SessionTreeStateCanceled:
		return true
	}
	return false
}

// WorkspaceMode controls how a Session binds to a Workspace on its backing host.
type WorkspaceMode string

const (
	WorkspaceModeSharedRO         WorkspaceMode = "shared_ro"
	WorkspaceModeIsolatedWorktree WorkspaceMode = "isolated_worktree"
)

// Valid reports whether m is a supported workspace mode.
func (m WorkspaceMode) Valid() bool {
	return m == WorkspaceModeSharedRO || m == WorkspaceModeIsolatedWorktree
}

// SessionWorkspaceBinding binds a Session to its Workspace (shared read-only directory or
// an engine-managed isolated git worktree). AutoCommit is always false by core invariant:
// code-writing workers leave uncommitted changes for parent/human review.
type SessionWorkspaceBinding struct {
	Mode       WorkspaceMode `json:"mode"`
	Path       string        `json:"path,omitempty"`
	BaseCWD    string        `json:"base_cwd,omitempty"`
	Branch     string        `json:"branch,omitempty"`
	EngineKind string        `json:"engine_kind,omitempty"`
	Dirty      bool          `json:"dirty,omitempty"`
	AutoCommit bool          `json:"auto_commit,omitempty"`
}

// SessionTreePolicy defines the kernel-enforced budgets and capability ceilings for a Session
// and its descendants. Descendants can only monotonically tighten these bounds.
type SessionTreePolicy struct {
	MaxDepth          int    `json:"max_depth"`
	MaxActiveChildren int    `json:"max_active_children"`
	MaxTreeActive     int    `json:"max_tree_active"`
	AllowWrite        bool   `json:"allow_write"`
	AllowOutbound     bool   `json:"allow_outbound,omitempty"`
	PolicyArtifact    string `json:"policy_artifact,omitempty"`
}

// SessionTreeNode is one homogeneous first-class Session in an arbitrary-depth hierarchy.
type SessionTreeNode struct {
	MachineID       string                  `json:"machine_id"`
	SessionID       string                  `json:"session_id"`
	ParentMachineID string                  `json:"parent_machine_id,omitempty"`
	ParentSessionID string                  `json:"parent_session_id,omitempty"`
	RootMachineID   string                  `json:"root_machine_id"`
	RootSessionID   string                  `json:"root_session_id"`
	Depth           int                     `json:"depth"`
	Kind            SessionTreeNodeKind     `json:"kind"`
	Title           string                  `json:"title,omitempty"`
	ProjectID       string                  `json:"project_id,omitempty"`
	State           SessionTreeState        `json:"state"`
	ProfileArtifact string                  `json:"profile_artifact,omitempty"`
	Workspace       SessionWorkspaceBinding `json:"workspace"`
	Policy          SessionTreePolicy       `json:"policy"`
	ArtifactSummary string                  `json:"artifact_summary,omitempty"`
	CreatedAt       time.Time               `json:"created_at,omitzero"`
	UpdatedAt       time.Time               `json:"updated_at,omitzero"`
}

// EntityRef returns the canonical "session:<machine>/<session>" reference for this node.
func (n SessionTreeNode) EntityRef() EntityRef {
	return SessionEntityRef(n.MachineID, n.SessionID)
}

// ParentEntityRef returns the canonical parent reference, or "" for a root node.
func (n SessionTreeNode) ParentEntityRef() EntityRef {
	if n.ParentMachineID == "" || n.ParentSessionID == "" {
		return ""
	}
	return SessionEntityRef(n.ParentMachineID, n.ParentSessionID)
}

// RootEntityRef returns the canonical root reference.
func (n SessionTreeNode) RootEntityRef() EntityRef {
	return SessionEntityRef(n.RootMachineID, n.RootSessionID)
}

// SessionTreeRollup aggregates counts across a node and all of its descendants.
type SessionTreeRollup struct {
	Total             int `json:"total"`
	Active            int `json:"active,omitempty"`
	Waiting           int `json:"waiting,omitempty"`
	InReview          int `json:"in_review,omitempty"`
	NeedsYou          int `json:"needs_you,omitempty"`
	Completed         int `json:"completed,omitempty"`
	Failed            int `json:"failed,omitempty"`
	Canceled          int `json:"canceled,omitempty"`
	IsolatedWorktrees int `json:"isolated_worktrees,omitempty"`
	DirtyWorktrees    int `json:"dirty_worktrees,omitempty"`
	MaxDepth          int `json:"max_depth,omitempty"`
	Issues            int `json:"issues,omitempty"`
	Projects          int `json:"projects,omitempty"`
}

// SessionTreeView is the recursive arbitrary-depth tree projection returned by the API.
type SessionTreeView struct {
	Node     SessionTreeNode   `json:"node"`
	Rollup   SessionTreeRollup `json:"rollup"`
	Children []SessionTreeView `json:"children,omitempty"`
}

// SessionTreeRootRequest registers a root Session node with initial workspace and policy budgets.
type SessionTreeRootRequest struct {
	MachineID       string                  `json:"machine_id"`
	SessionID       string                  `json:"session_id"`
	Kind            SessionTreeNodeKind     `json:"kind,omitempty"`
	Title           string                  `json:"title,omitempty"`
	ProjectID       string                  `json:"project_id,omitempty"`
	ProfileArtifact string                  `json:"profile_artifact,omitempty"`
	Workspace       SessionWorkspaceBinding `json:"workspace"`
	Policy          *SessionTreePolicy      `json:"policy,omitempty"`
}

// SessionTreeSpawnRequest spawns a child Session under an existing parent node.
type SessionTreeSpawnRequest struct {
	ParentMachineID string                  `json:"parent_machine_id"`
	ParentSessionID string                  `json:"parent_session_id"`
	MachineID       string                  `json:"machine_id,omitempty"`
	SessionID       string                  `json:"session_id,omitempty"`
	Kind            SessionTreeNodeKind     `json:"kind,omitempty"`
	Title           string                  `json:"title,omitempty"`
	ProjectID       string                  `json:"project_id,omitempty"`
	Prompt          string                  `json:"prompt,omitempty"`
	Launcher        string                  `json:"launcher,omitempty"`
	Tier            string                  `json:"tier,omitempty"`
	ProfileArtifact string                  `json:"profile_artifact,omitempty"`
	Workspace       SessionWorkspaceBinding `json:"workspace"`
	Policy          *SessionTreePolicy      `json:"policy,omitempty"`
	CreateWorktree  bool                    `json:"create_worktree,omitempty"`
}

// SessionTreeStateRequest updates a node's lifecycle state, worktree dirty flag, artifact summary, and optional project link.
type SessionTreeStateRequest struct {
	MachineID       string           `json:"machine_id"`
	SessionID       string           `json:"session_id"`
	State           SessionTreeState `json:"state"`
	Dirty           *bool            `json:"dirty,omitempty"`
	ArtifactSummary *string          `json:"artifact_summary,omitempty"`
	ProjectID       *string          `json:"project_id,omitempty"`
}

// SessionTreeCancelRequest cancels a node and all non-terminal descendants without deleting uncommitted worktrees.
type SessionTreeCancelRequest struct {
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
	Reason    string `json:"reason,omitempty"`
}

// SessionTreeCancelResult reports the canceled nodes and any isolated worktrees preserved for review.
type SessionTreeCancelResult struct {
	Canceled           []EntityRef               `json:"canceled"`
	PreservedWorktrees []SessionWorkspaceBinding `json:"preserved_worktrees,omitempty"`
}
