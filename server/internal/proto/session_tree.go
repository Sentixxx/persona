package proto

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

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

// SessionDirectoryRole distinguishes a machine's primary working directory from secondary reference/companion directories.
type SessionDirectoryRole string

const (
	SessionDirPrimary   SessionDirectoryRole = "primary"
	SessionDirSecondary SessionDirectoryRole = "secondary"
)

// Valid reports whether r is a recognized directory role.
func (r SessionDirectoryRole) Valid() bool {
	return r == SessionDirPrimary || r == SessionDirSecondary
}

// SessionDirectory binds one directory on one machine into a Session's optional directory group.
// Each machine in a Session's directory group may have at most one primary directory and any number of secondary directories.
type SessionDirectory struct {
	MachineID string               `json:"machine_id"`
	Path      string               `json:"path"`
	Role      SessionDirectoryRole `json:"role"`
	Label     string               `json:"label,omitempty"`
	ReadOnly  bool                 `json:"read_only,omitempty"`
}

// SessionTreeState is the durable orchestration state of a node in a Session tree.
type SessionTreeState string

const (
	SessionTreeStateActive    SessionTreeState = "active"
	SessionTreeStateWaiting   SessionTreeState = "waiting"
	SessionTreeStateRetrying  SessionTreeState = "retrying"
	SessionTreeStateInReview  SessionTreeState = "in_review"
	SessionTreeStateNeedsYou  SessionTreeState = "needs_you"
	SessionTreeStateCompleted SessionTreeState = "completed"
	SessionTreeStateFailed    SessionTreeState = "failed"
	SessionTreeStateError     SessionTreeState = "error"
	SessionTreeStateCanceled  SessionTreeState = "canceled"
)

// Valid reports whether st is a recognized session tree state.
func (st SessionTreeState) Valid() bool {
	switch st {
	case SessionTreeStateActive, SessionTreeStateWaiting, SessionTreeStateRetrying,
		SessionTreeStateInReview, SessionTreeStateNeedsYou, SessionTreeStateCompleted,
		SessionTreeStateFailed, SessionTreeStateError, SessionTreeStateCanceled:
		return true
	}
	return false
}

// Terminal reports whether the node no longer consumes active concurrency budget.
func (st SessionTreeState) Terminal() bool {
	switch st {
	case SessionTreeStateCompleted, SessionTreeStateFailed, SessionTreeStateError, SessionTreeStateCanceled:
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
// Any Session can optionally carry a cross-machine directory group (1 primary + N secondary dirs per machine),
// default execution pool, topology zone, repo, and instructions.
type SessionTreeNode struct {
	MachineID            string                  `json:"machine_id"`
	SessionID            string                  `json:"session_id"`
	ParentMachineID      string                  `json:"parent_machine_id,omitempty"`
	ParentSessionID      string                  `json:"parent_session_id,omitempty"`
	RootMachineID        string                  `json:"root_machine_id"`
	RootSessionID        string                  `json:"root_session_id"`
	Depth                int                     `json:"depth"`
	Kind                 SessionTreeNodeKind     `json:"kind"`
	Title                string                  `json:"title,omitempty"`
	Description          string                  `json:"description,omitempty"`
	Repo                 string                  `json:"repo,omitempty"`
	Directories          []SessionDirectory      `json:"directories,omitempty"`
	DefaultPool          string                  `json:"default_pool,omitempty"`
	Zone                 string                  `json:"zone,omitempty"`
	Instructions         string                  `json:"instructions,omitempty"`
	TodoID               string                  `json:"todo_id,omitempty"`
	State                SessionTreeState        `json:"state"`
	ProfileArtifact      string                  `json:"profile_artifact,omitempty"`
	Workspace            SessionWorkspaceBinding `json:"workspace"`
	Policy               SessionTreePolicy       `json:"policy"`
	ArtifactSummary      string                  `json:"artifact_summary,omitempty"`
	Observed             bool                    `json:"observed,omitempty"`
	ObservedActivityAt   time.Time               `json:"observed_activity_at,omitzero"`
	Hibernated           bool                    `json:"hibernated,omitempty"`
	Hibernating          bool                    `json:"hibernating,omitempty"`
	HibernatedAt         time.Time               `json:"hibernated_at,omitzero"`
	ResumeHandle         string                  `json:"resume_handle,omitempty"`
	RuntimeMachine       wireids.MachineID       `json:"-"`
	RetryCount           int                     `json:"retry_count,omitempty"`
	RetryAfter           time.Time               `json:"retry_after,omitzero"`
	RetryAnchor          string                  `json:"retry_anchor,omitempty"`
	LastError            string                  `json:"last_error,omitempty"`
	LastErrorKind        string                  `json:"last_error_kind,omitempty"`
	FinalFailureNotified bool                    `json:"final_failure_notified,omitempty"`
	HandoverArtifact     string                  `json:"handover_artifact,omitempty"`
	HandoverPending      bool                    `json:"handover_pending,omitempty"`
	HandoverCount        int                     `json:"handover_count,omitempty"`
	PredecessorRef       EntityRef               `json:"predecessor_ref,omitempty"`
	SuccessorRef         EntityRef               `json:"successor_ref,omitempty"`
	CreatedAt            time.Time               `json:"created_at,omitzero"`
	UpdatedAt            time.Time               `json:"updated_at,omitzero"`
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

// MachineDirs returns a map of machine_id -> primary directory path suitable for execution pool resolution.
func (n SessionTreeNode) MachineDirs() map[string]string {
	out := make(map[string]string)
	for _, d := range n.Directories {
		mid := strings.TrimSpace(d.MachineID)
		p := strings.TrimSpace(d.Path)
		if mid == "" || p == "" {
			continue
		}
		if d.Role == SessionDirPrimary {
			out[mid] = p
		} else if _, exists := out[mid]; !exists {
			out[mid] = p
		}
	}
	return out
}

// Machines returns deduplicated machine IDs referenced by this Session's directory group.
func (n SessionTreeNode) Machines() []string {
	var out []string
	for _, d := range n.Directories {
		mid := strings.TrimSpace(d.MachineID)
		if mid != "" && !slices.Contains(out, mid) {
			out = append(out, mid)
		}
	}
	return out
}

// SessionProjectionStatus is the closed server-classified live status of a node in a Session tree.
type SessionProjectionStatus string

const (
	SessionStatusNeedsYou SessionProjectionStatus = "needs_you"
	SessionStatusError    SessionProjectionStatus = "error"
	SessionStatusWorking  SessionProjectionStatus = "working"
	SessionStatusUnread   SessionProjectionStatus = "unread"
	SessionStatusIdle     SessionProjectionStatus = "idle"
	SessionStatusOffline  SessionProjectionStatus = "offline"
)

// Valid reports whether st is a recognized closed projection status.
func (st SessionProjectionStatus) Valid() bool {
	switch st {
	case SessionStatusNeedsYou, SessionStatusError, SessionStatusWorking,
		SessionStatusUnread, SessionStatusIdle, SessionStatusOffline:
		return true
	}
	return false
}

// SessionViewBucket is the closed server-computed section bucket for grouping and filtering sessions.
type SessionViewBucket string

const (
	SessionBucketAttention SessionViewBucket = "attention"
	SessionBucketRunning   SessionViewBucket = "running"
	SessionBucketIdle      SessionViewBucket = "idle"
	SessionBucketHistory   SessionViewBucket = "history"
)

// Valid reports whether b is a recognized view bucket.
func (b SessionViewBucket) Valid() bool {
	switch b {
	case SessionBucketAttention, SessionBucketRunning, SessionBucketIdle, SessionBucketHistory:
		return true
	}
	return false
}

// SessionKanbanColumn is the closed server-computed Kanban board column for a Session tree node.
type SessionKanbanColumn string

const (
	SessionKanbanActive   SessionKanbanColumn = "active"
	SessionKanbanWaiting  SessionKanbanColumn = "waiting"
	SessionKanbanInReview SessionKanbanColumn = "in_review"
	SessionKanbanDone     SessionKanbanColumn = "done"
)

// Valid reports whether col is a recognized Kanban column.
func (col SessionKanbanColumn) Valid() bool {
	switch col {
	case SessionKanbanActive, SessionKanbanWaiting, SessionKanbanInReview, SessionKanbanDone:
		return true
	}
	return false
}

// SessionWorkLocationKind classifies a node's physical workspace relative to its effective directory group.
type SessionWorkLocationKind string

const (
	SessionWorkLocationNone      SessionWorkLocationKind = "none"
	SessionWorkLocationPrimary   SessionWorkLocationKind = "primary"
	SessionWorkLocationSecondary SessionWorkLocationKind = "secondary"
	SessionWorkLocationCustom    SessionWorkLocationKind = "custom"
)

// Valid reports whether k is a recognized work location kind.
func (k SessionWorkLocationKind) Valid() bool {
	switch k {
	case SessionWorkLocationNone, SessionWorkLocationPrimary, SessionWorkLocationSecondary, SessionWorkLocationCustom:
		return true
	}
	return false
}

// SessionWorkLocation is the locale-neutral server classification of where a Session runs
// relative to its inherited directory group.
type SessionWorkLocation struct {
	Kind          SessionWorkLocationKind `json:"kind"`
	Label         string                  `json:"label,omitempty"`
	Path          string                  `json:"path,omitempty"`
	DirectoryPath string                  `json:"directory_path,omitempty"`
}

// SessionTreeProjectID identifies the assigned Project within the session's manager.
type SessionTreeProjectID string

// SessionTreeProject carries the Project identity and display name into the projection.
type SessionTreeProject struct {
	ID      SessionTreeProjectID
	Name    string
	Path    string
	NodeKey string
}

// SessionTreeProjection holds server-computed live status, sort order, display telemetry,
// Kanban column, inherited directory context, work location, and UI hints for one node
// in a SessionTreeView so Web, iOS, and Android render identically without deriving them locally.
type SessionTreeProjection struct {
	OwnStatus            SessionProjectionStatus `json:"own_status"`
	Status               SessionProjectionStatus `json:"status"`
	Bucket               SessionViewBucket       `json:"bucket"`
	KanbanColumn         SessionKanbanColumn     `json:"kanban_column,omitempty"`
	SortRank             int                     `json:"sort_rank"`
	SortAt               time.Time               `json:"sort_at,omitzero"`
	AutoExpand           bool                    `json:"auto_expand,omitempty"`
	Live                 bool                    `json:"live,omitempty"`
	Persisted            bool                    `json:"persisted,omitempty"`
	Views                []string                `json:"views,omitempty"`
	Title                string                  `json:"title,omitempty"`
	Preview              string                  `json:"preview,omitempty"`
	Activity             string                  `json:"activity,omitempty"`
	WorkerName           string                  `json:"worker_name,omitempty"`
	ProjectID            SessionTreeProjectID    `json:"project_id,omitempty"`
	ProjectName          string                  `json:"project_name,omitempty"`
	ProjectNodeKey       string                  `json:"project_node_key,omitempty"`
	ProjectPath          string                  `json:"project_path,omitempty"`
	PlaceLabel           string                  `json:"place_label,omitempty"`
	FullPath             string                  `json:"full_path,omitempty"`
	Branch               string                  `json:"branch,omitempty"`
	Agent                string                  `json:"agent,omitempty"`
	Model                string                  `json:"model,omitempty"`
	RawModel             string                  `json:"raw_model,omitempty"`
	ContextPct           *int                    `json:"context_pct,omitempty"`
	Host                 string                  `json:"host,omitempty"`
	Unread               bool                    `json:"unread,omitempty"`
	NeedsYou             bool                    `json:"needs_you,omitempty"`
	HasError             bool                    `json:"has_error,omitempty"`
	Hibernated           bool                    `json:"hibernated,omitempty"`
	Retrying             bool                    `json:"retrying,omitempty"`
	EffectiveDirectories []SessionDirectory      `json:"effective_directories,omitempty"`
	EffectiveDefaultPool string                  `json:"effective_default_pool,omitempty"`
	DirectoryOwner       EntityRef               `json:"directory_owner,omitempty"`
	WorkLocation         *SessionWorkLocation    `json:"work_location,omitempty"`
}

// SessionTreeListCounts summarizes forest-wide view and pulse counts for GET /api/v1/sessions/tree.
type SessionTreeListCounts struct {
	Total     int `json:"total"`
	Active    int `json:"active"`
	Running   int `json:"running"`
	Attention int `json:"attention"`
	NeedsYou  int `json:"needs_you"`
	Unread    int `json:"unread"`
	Trees     int `json:"trees"`
	History   int `json:"history"`
}

// SessionTreeQuery holds the wire query parameters for GET /api/v1/sessions/tree.
type SessionTreeQuery struct {
	Scope          string `json:"scope,omitempty"`
	View           string `json:"view,omitempty"`
	Machine        string `json:"machine,omitempty"`
	Query          string `json:"q,omitempty"`
	HasDirectories bool   `json:"has_directories,omitempty"`
	Limit          int    `json:"limit,omitempty"`
}

// SessionTreeListResponse is the wire response for GET /api/v1/sessions/tree.
type SessionTreeListResponse struct {
	Trees  []SessionTreeView     `json:"trees"`
	Counts SessionTreeListCounts `json:"counts"`
}

// SessionTreeRollup aggregates counts across a node and all of its descendants.
type SessionTreeRollup struct {
	Total             int `json:"total"`
	Active            int `json:"active,omitempty"`
	Waiting           int `json:"waiting,omitempty"`
	Retrying          int `json:"retrying,omitempty"`
	Hibernated        int `json:"hibernated,omitempty"`
	InReview          int `json:"in_review,omitempty"`
	NeedsYou          int `json:"needs_you,omitempty"`
	Completed         int `json:"completed,omitempty"`
	Failed            int `json:"failed,omitempty"`
	Canceled          int `json:"canceled,omitempty"`
	Working           int `json:"working,omitempty"`
	Unread            int `json:"unread,omitempty"`
	Error             int `json:"error,omitempty"`
	Idle              int `json:"idle,omitempty"`
	Offline           int `json:"offline,omitempty"`
	Attention         int `json:"attention,omitempty"`
	IsolatedWorktrees int `json:"isolated_worktrees,omitempty"`
	DirtyWorktrees    int `json:"dirty_worktrees,omitempty"`
	MaxDepth          int `json:"max_depth,omitempty"`
	Issues            int `json:"issues,omitempty"`
	Projects          int `json:"projects,omitempty"`
}

// SessionTreeView is the recursive arbitrary-depth tree projection returned by the API.
type SessionTreeView struct {
	Node       SessionTreeNode        `json:"node"`
	Rollup     SessionTreeRollup      `json:"rollup"`
	Projection *SessionTreeProjection `json:"projection,omitempty"`
	Ancestors  []SessionTreeNode      `json:"ancestors,omitempty"`
	Children   []SessionTreeView      `json:"children,omitempty"`
}

// SessionTreeTodoMatch describes one SessionTree node bound to a Todo together with its root,
// ancestor breadcrumb chain, and server projection.
type SessionTreeTodoMatch struct {
	Node       SessionTreeNode        `json:"node"`
	Root       SessionTreeNode        `json:"root"`
	Ancestors  []SessionTreeNode      `json:"ancestors,omitempty"`
	Projection *SessionTreeProjection `json:"projection,omitempty"`
}

// SessionTreeTodoResponse is the wire response for GET /api/v1/sessions/tree?todo_id=<id>.
// Nodes is preserved for backward compatibility; Matches adds root, ancestors, and projection.
type SessionTreeTodoResponse struct {
	Nodes   []SessionTreeNode      `json:"nodes"`
	Matches []SessionTreeTodoMatch `json:"matches,omitempty"`
}

// SessionTreeRootRequest registers a root Session node with initial workspace, optional directory group, and policy budgets.
type SessionTreeRootRequest struct {
	MachineID       string                  `json:"machine_id"`
	SessionID       string                  `json:"session_id"`
	Kind            SessionTreeNodeKind     `json:"kind,omitempty"`
	Title           string                  `json:"title,omitempty"`
	Description     string                  `json:"description,omitempty"`
	Repo            string                  `json:"repo,omitempty"`
	Directories     []SessionDirectory      `json:"directories,omitempty"`
	DefaultPool     string                  `json:"default_pool,omitempty"`
	Zone            string                  `json:"zone,omitempty"`
	Instructions    string                  `json:"instructions,omitempty"`
	TodoID          string                  `json:"todo_id,omitempty"`
	CreateTodo      bool                    `json:"create_todo,omitempty"`
	ProfileArtifact string                  `json:"profile_artifact,omitempty"`
	Workspace       SessionWorkspaceBinding `json:"workspace"`
	Policy          *SessionTreePolicy      `json:"policy,omitempty"`
}

// SessionTreeSpawnRequest spawns a child Session under an existing parent node.
type SessionTreeSpawnRequest struct {
	IdempotencyKey  string                  `json:"idempotency_key,omitempty"`
	ParentMachineID string                  `json:"parent_machine_id"`
	ParentSessionID string                  `json:"parent_session_id"`
	MachineID       string                  `json:"machine_id,omitempty"`
	SessionID       string                  `json:"session_id,omitempty"`
	Kind            SessionTreeNodeKind     `json:"kind,omitempty"`
	Title           string                  `json:"title,omitempty"`
	Description     string                  `json:"description,omitempty"`
	Repo            string                  `json:"repo,omitempty"`
	Directories     []SessionDirectory      `json:"directories,omitempty"`
	DefaultPool     string                  `json:"default_pool,omitempty"`
	Pool            string                  `json:"pool,omitempty"` // legacy alias for DefaultPool during rolling upgrades
	Zone            string                  `json:"zone,omitempty"`
	Instructions    string                  `json:"instructions,omitempty"`
	TodoID          string                  `json:"todo_id,omitempty"`
	CreateTodo      bool                    `json:"create_todo,omitempty"`
	Prompt          string                  `json:"prompt,omitempty"`
	Launcher        string                  `json:"launcher,omitempty"`
	Tier            string                  `json:"tier,omitempty"`
	ProfileArtifact string                  `json:"profile_artifact,omitempty"`
	Workspace       SessionWorkspaceBinding `json:"workspace"`
	Policy          *SessionTreePolicy      `json:"policy,omitempty"`
	CreateWorktree  bool                    `json:"create_worktree,omitempty"`
	LaunchRequired  bool                    `json:"launch_required,omitempty"`
}

// SessionTreeConfigRequest updates a Session node's title, kind, directory group, pool, zone, repo, instructions, and todo binding.
type SessionTreeConfigRequest struct {
	MachineID    string               `json:"machine_id"`
	SessionID    string               `json:"session_id"`
	Title        *string              `json:"title,omitempty"`
	Kind         *SessionTreeNodeKind `json:"kind,omitempty"`
	Description  *string              `json:"description,omitempty"`
	Repo         *string              `json:"repo,omitempty"`
	Directories  *[]SessionDirectory  `json:"directories,omitempty"`
	DefaultPool  *string              `json:"default_pool,omitempty"`
	Zone         *string              `json:"zone,omitempty"`
	Instructions *string              `json:"instructions,omitempty"`
	TodoID       *string              `json:"todo_id,omitempty"`
}

// SessionTreeReparentRequest moves a Session (and its descendants) under a new parent,
// or detaches it back to a depth-0 root when NewParentMachineID and NewParentSessionID are empty.
type SessionTreeReparentRequest struct {
	MachineID          string `json:"machine_id"`
	SessionID          string `json:"session_id"`
	NewParentMachineID string `json:"new_parent_machine_id,omitempty"`
	NewParentSessionID string `json:"new_parent_session_id,omitempty"`
}

// SessionTreeStateRequest updates a node's lifecycle state, worktree dirty flag, and artifact summary.
type SessionTreeStateRequest struct {
	MachineID         string           `json:"machine_id"`
	SessionID         string           `json:"session_id"`
	State             SessionTreeState `json:"state"`
	Reopen            bool             `json:"reopen,omitempty"`
	ExpectedUpdatedAt *time.Time       `json:"expected_updated_at,omitempty"`
	Dirty             *bool            `json:"dirty,omitempty"`
	ArtifactSummary   *string          `json:"artifact_summary,omitempty"`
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

// SessionTreeDiffFile describes one changed file from node-side git status/numstat inspection.
type SessionTreeDiffFile struct {
	Path     string `json:"path"`
	Index    string `json:"index,omitempty"`
	Worktree string `json:"worktree,omitempty"`
	Added    int    `json:"added,omitempty"`
	Deleted  int    `json:"deleted,omitempty"`
	Binary   bool   `json:"binary,omitempty"`
}

// SessionTreeDiffSummary summarizes uncommitted changes in an isolated worktree without auto-committing.
type SessionTreeDiffSummary struct {
	FilesChanged int    `json:"files_changed"`
	Added        int    `json:"added"`
	Deleted      int    `json:"deleted"`
	BinaryFiles  int    `json:"binary_files,omitempty"`
	Dirty        bool   `json:"dirty"`
	Summary      string `json:"summary"`
}

// SessionTreeEventKind classifies structured events delivered within a session tree.
type SessionTreeEventKind string

const (
	SessionTreeEventReport         SessionTreeEventKind = "report"
	SessionTreeEventErrorFinal     SessionTreeEventKind = "error_final"
	SessionTreeEventHibernated     SessionTreeEventKind = "hibernated"
	SessionTreeEventResumed        SessionTreeEventKind = "resumed"
	SessionTreeEventHandover       SessionTreeEventKind = "handover"
	SessionTreeEventSpawned        SessionTreeEventKind = "spawned"
	SessionTreeEventManagerRebound SessionTreeEventKind = "manager_rebound"
)

// SessionTreeEvent is a structured event delivered to a parent node (never injected as a fake user message).
type SessionTreeEvent struct {
	EventKey   string                  `json:"event_key"`
	Kind       SessionTreeEventKind    `json:"kind"`
	RootRef    EntityRef               `json:"root_ref,omitempty"`
	ParentRef  EntityRef               `json:"parent_ref,omitempty"`
	NodeRef    EntityRef               `json:"node_ref"`
	ReportKind string                  `json:"report_kind,omitempty"`
	Text       string                  `json:"text,omitempty"`
	Evidence   []string                `json:"evidence,omitempty"`
	Diff       *SessionTreeDiffSummary `json:"diff,omitempty"`
	Suggestion string                  `json:"suggestion,omitempty"`
	CreatedAt  time.Time               `json:"created_at,omitzero"`
}

// SessionTreeRuntimeConfig holds configurable thresholds for session-tree hibernation, retries, and handover.
type SessionTreeRuntimeConfig struct {
	StartupNoOutputMinutes    int   `json:"startup_no_output_minutes"`
	IdleHibernateMinutes      int   `json:"idle_hibernate_minutes"`
	LRUHibernateIdleMinutes   int   `json:"lru_hibernate_idle_minutes"`
	MaxLiveChildrenPerMachine int   `json:"max_live_children_per_machine"`
	MaxReclaimPerPass         int   `json:"max_reclaim_per_pass"`
	MaxRetries                int   `json:"max_retries"`
	RetryBackoffSeconds       []int `json:"retry_backoff_seconds,omitempty"`
	HandoverContextPct        int   `json:"handover_context_pct"`
	HandoverBudgetBytes       int   `json:"handover_budget_bytes"`
}

// SessionTreeHibernateReason explains why a child process was selected for hibernation.
type SessionTreeHibernateReason string

const (
	HibernateReasonStartupNoOutput SessionTreeHibernateReason = "startup_no_output"
	HibernateReasonIdleTimeout     SessionTreeHibernateReason = "idle_timeout"
	HibernateReasonMachineLiveLRU  SessionTreeHibernateReason = "machine_live_cap_lru"
)

// SessionTreeHibernateCandidate captures the live runtime state of one tree node for a hibernation pass.
type SessionTreeHibernateCandidate struct {
	Node           SessionTreeNode `json:"node"`
	Live           bool            `json:"live"`
	Busy           bool            `json:"busy"`
	HasOutput      bool            `json:"has_output"`
	StartedAt      time.Time       `json:"started_at,omitzero"`
	LastActivityAt time.Time       `json:"last_activity_at,omitzero"`
}

// SessionTreeHibernateDecision identifies a candidate chosen for hibernation in priority order.
type SessionTreeHibernateDecision struct {
	NodeRef  EntityRef                  `json:"node_ref"`
	Machine  string                     `json:"machine"`
	Session  string                     `json:"session"`
	Priority int                        `json:"priority"`
	Reason   SessionTreeHibernateReason `json:"reason"`
	IdleFor  time.Duration              `json:"idle_for"`
}

// SessionTreeErrorClass classifies structured turn errors for session tree retry handling.
type SessionTreeErrorClass string

const (
	SessionTreeErrorNone         SessionTreeErrorClass = "none"
	SessionTreeErrorRetryable    SessionTreeErrorClass = "retryable"
	SessionTreeErrorNonRetryable SessionTreeErrorClass = "non_retryable"
)

// SessionTreeErrorDecision describes the next state transition for a turn error on a tree node.
type SessionTreeErrorDecision struct {
	NoOp            bool                  `json:"no_op,omitempty"`
	Class           SessionTreeErrorClass `json:"class"`
	NextState       SessionTreeState      `json:"next_state,omitempty"`
	RetryCount      int                   `json:"retry_count,omitempty"`
	RetryAfter      time.Time             `json:"retry_after,omitzero"`
	RetryAnchor     string                `json:"retry_anchor,omitempty"`
	EmitParentEvent bool                  `json:"emit_parent_event,omitempty"`
	Suggestion      string                `json:"suggestion,omitempty"`
}

// SessionTreeHandoverSnapshot holds the structured state written by a long-lived parent before continuation.
type SessionTreeHandoverSnapshot struct {
	NodeRef      EntityRef `json:"node_ref,omitempty"`
	State        string    `json:"state,omitempty"`
	Decisions    []string  `json:"decisions,omitempty"`
	OpenChildren []string  `json:"open_children,omitempty"`
	NextSteps    []string  `json:"next_steps,omitempty"`
	ExtraNotes   string    `json:"extra_notes,omitempty"`
}

// SessionTreeRuntimePatch applies atomic lifecycle updates (hibernation, retries, handover) to a tree node.
type SessionTreeRuntimePatch struct {
	Machine              string             `json:"machine_id"`
	Session              string             `json:"session_id"`
	ExpectedParent       EntityRef          `json:"expected_parent,omitempty"`
	State                *SessionTreeState  `json:"state,omitempty"`
	StateEvent           string             `json:"state_event,omitempty"`
	Dirty                *bool              `json:"dirty,omitempty"`
	ArtifactSummary      *string            `json:"artifact_summary,omitempty"`
	Hibernated           *bool              `json:"hibernated,omitempty"`
	Hibernating          *bool              `json:"hibernating,omitempty"`
	HibernatedAt         *time.Time         `json:"hibernated_at,omitempty"`
	ResumeHandle         *string            `json:"resume_handle,omitempty"`
	RuntimeMachine       *wireids.MachineID `json:"-"`
	RetryCount           *int               `json:"retry_count,omitempty"`
	RetryAfter           *time.Time         `json:"retry_after,omitempty"`
	RetryAnchor          *string            `json:"retry_anchor,omitempty"`
	LastError            *string            `json:"last_error,omitempty"`
	LastErrorKind        *string            `json:"last_error_kind,omitempty"`
	FinalFailureNotified *bool              `json:"final_failure_notified,omitempty"`
	HandoverArtifact     *string            `json:"handover_artifact,omitempty"`
	HandoverPending      *bool              `json:"handover_pending,omitempty"`
	HandoverCount        *int               `json:"handover_count,omitempty"`
	PredecessorRef       *EntityRef         `json:"predecessor_ref,omitempty"`
	SuccessorRef         *EntityRef         `json:"successor_ref,omitempty"`
}

// SessionTreeResumeRequest resumes a hibernated node using its preserved worktree and runtime resume handle.
type SessionTreeResumeRequest struct {
	Machine string `json:"machine_id"`
	Session string `json:"session_id"`
}

// SessionTreeHandoverRequest stores a handover snapshot and launches a continuation session on the same tree node.
type SessionTreeHandoverRequest struct {
	Machine  string                      `json:"machine_id"`
	Session  string                      `json:"session_id"`
	Snapshot SessionTreeHandoverSnapshot `json:"snapshot"`
}

// SessionReferenceAction and SessionReferenceDecision are the closed sets used
// by the Core Session reference policy.
type SessionReferenceAction uint8
type SessionReferenceDecision uint8

// SessionTreeStateEvent identifies the lifecycle trigger requesting a SessionTreeState transition.
type SessionTreeStateEvent string

const (
	EventTurnStarted       SessionTreeStateEvent = "turn_started"
	EventTurnSettled       SessionTreeStateEvent = "turn_settled"
	EventTurnErrored       SessionTreeStateEvent = "turn_errored"
	EventLiveStatusChanged SessionTreeStateEvent = "live_status_changed"
	EventReport            SessionTreeStateEvent = "report"
	EventHibernate         SessionTreeStateEvent = "hibernate"
	EventResume            SessionTreeStateEvent = "resume"
	EventUserTransition    SessionTreeStateEvent = "user_transition"
	EventReopen            SessionTreeStateEvent = "reopen"
	EventCancel            SessionTreeStateEvent = "cancel"
)

// Valid reports whether e is a recognized session tree state event.
func (e SessionTreeStateEvent) Valid() bool {
	switch e {
	case EventTurnStarted, EventTurnSettled, EventTurnErrored, EventLiveStatusChanged,
		EventReport, EventHibernate, EventResume, EventUserTransition, EventReopen, EventCancel:
		return true
	}
	return false
}
