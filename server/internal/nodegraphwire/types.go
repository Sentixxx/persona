package nodegraphwire

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// NodeKind classifies the entity represented by a graph Node.
type NodeKind string

const (
	KindSession   NodeKind = "session"
	KindProject   NodeKind = "project"
	KindWorktree  NodeKind = "worktree"
	KindRepo      NodeKind = "repo"
	KindMachine   NodeKind = "machine"
	KindPool      NodeKind = "pool"
	KindTodo      NodeKind = "todo"
	KindInboxItem NodeKind = "inbox_item"
	KindKBDoc     NodeKind = "kb_doc"
	KindChannel   NodeKind = "channel"
)

// ScopeID identifies a node's scope (e.g. a canonical machine ID for a session node).
type ScopeID string

// EntityID identifies an entity within its kind and scope.
type EntityID string

// ConnectionID uniquely identifies a directed Connection edge in the graph.
type ConnectionID string

// EventID uniquely identifies an emitted graph Event.
type EventID string

// NodeID is the canonical, comparable identifier of any Node in the graph.
type NodeID struct {
	Kind   NodeKind `json:"kind"`
	Scope  ScopeID  `json:"scope,omitempty"`
	Entity EntityID `json:"entity"`
}

// NewNodeID constructs a NodeID from its kind, scope, and entity identifier.
func NewNodeID(kind NodeKind, scope ScopeID, entity EntityID) NodeID {
	return NodeID{Kind: kind, Scope: scope, Entity: entity}
}

// SessionNodeID builds the canonical NodeID for a session on machine.
func SessionNodeID(machine, session string) NodeID {
	return NodeID{
		Kind:   KindSession,
		Scope:  ScopeID(strings.TrimSpace(machine)),
		Entity: EntityID(strings.TrimSpace(session)),
	}
}

// ProjectNodeID builds the canonical NodeID for a project catalog record.
func ProjectNodeID(projectID string) NodeID {
	return NodeID{
		Kind:   KindProject,
		Entity: EntityID(strings.TrimSpace(projectID)),
	}
}

// PoolNodeID builds the canonical NodeID for an execution pool.
func PoolNodeID(poolID string) NodeID {
	return NodeID{
		Kind:   KindPool,
		Entity: EntityID(strings.TrimSpace(poolID)),
	}
}

// TodoNodeID builds the canonical NodeID for a to-do item.
func TodoNodeID(todoID string) NodeID {
	return NodeID{
		Kind:   KindTodo,
		Entity: EntityID(strings.TrimSpace(todoID)),
	}
}

// MachineNodeID builds the canonical NodeID for a physical or logical machine.
func MachineNodeID(machineID string) NodeID {
	return NodeID{
		Kind:   KindMachine,
		Entity: EntityID(strings.TrimSpace(machineID)),
	}
}

// RepoNodeID builds the canonical NodeID for a directory/repo pattern scope.
func RepoNodeID(machine, pattern string) NodeID {
	return NodeID{
		Kind:   KindRepo,
		Scope:  ScopeID(strings.TrimSpace(machine)),
		Entity: EntityID(strings.TrimSpace(pattern)),
	}
}

// WorktreeNodeID builds the canonical NodeID for a workspace/worktree path on machine.
func WorktreeNodeID(machine, path string) NodeID {
	return NodeID{
		Kind:   KindWorktree,
		Scope:  ScopeID(strings.TrimSpace(machine)),
		Entity: EntityID(strings.TrimSpace(path)),
	}
}

// InboxItemNodeID builds the canonical NodeID for an inbox item.
func InboxItemNodeID(itemID string) NodeID {
	return NodeID{
		Kind:   KindInboxItem,
		Entity: EntityID(strings.TrimSpace(itemID)),
	}
}

// ChannelNodeID builds the canonical NodeID for an external channel reference.
func ChannelNodeID(channelKind, externalRef string) NodeID {
	return NodeID{
		Kind:   KindChannel,
		Scope:  ScopeID(strings.TrimSpace(channelKind)),
		Entity: EntityID(strings.TrimSpace(externalRef)),
	}
}

// ExternalNodeID returns the sentinel NodeID representing external outbound targets.
func ExternalNodeID() NodeID {
	return NodeID{
		Kind:   KindChannel,
		Entity: "external",
	}
}

// IsZero reports whether the NodeID has no kind or entity.
func (id NodeID) IsZero() bool {
	return id.Kind == "" && id.Scope == "" && id.Entity == ""
}

// String formats id as "<kind>:<scope>:<entity>".
func (id NodeID) String() string {
	return string(id.Kind) + ":" + string(id.Scope) + ":" + string(id.Entity)
}

// ParseNodeID parses a canonical "<kind>:<scope>:<entity>" NodeID string.
func ParseNodeID(raw string) (NodeID, error) {
	kindStr, rest, ok := strings.Cut(raw, ":")
	if !ok || kindStr == "" {
		return NodeID{}, fmt.Errorf("invalid node id %q", raw)
	}
	scopeStr, entityStr, ok := strings.Cut(rest, ":")
	if !ok || entityStr == "" {
		return NodeID{}, fmt.Errorf("invalid node id %q", raw)
	}
	return NodeID{
		Kind:   NodeKind(kindStr),
		Scope:  ScopeID(scopeStr),
		Entity: EntityID(entityStr),
	}, nil
}

// NodeState represents the lifecycle state of a graph Node.
type NodeState string

const (
	StateDormant    NodeState = "dormant"
	StateStarting   NodeState = "starting"
	StateLive       NodeState = "live"
	StateHibernated NodeState = "hibernated"
	StateTerminal   NodeState = "terminal"
	StateActive     NodeState = "active"
)

// ConnectionKind classifies a directed Connection between two Nodes.
type ConnectionKind string

const (
	ConnParent       ConnectionKind = "parent"
	ConnSiblingShare ConnectionKind = "sibling_share"
	ConnQuoteGrant   ConnectionKind = "quote_grant"
	ConnManages      ConnectionKind = "manages"
	ConnBelongsTo    ConnectionKind = "belongs_to"
	ConnWorkspace    ConnectionKind = "workspace"
	ConnRunsOn       ConnectionKind = "runs_on"
	ConnLease        ConnectionKind = "lease"
	ConnContinues    ConnectionKind = "continues"
	ConnWorksOn      ConnectionKind = "works_on"
	ConnAttachedTo   ConnectionKind = "attached_to"
)

// Perm represents a permission carried on a Connection edge.
type Perm string

const (
	PermRead     Perm = "read"
	PermWrite    Perm = "write"
	PermMessage  Perm = "message"
	PermManage   Perm = "manage"
	PermOutbound Perm = "outbound"
)

// EdgeSource records what authority created or locked a Connection edge.
type EdgeSource string

const (
	SourceUser            EdgeSource = "user"
	SourceOwnerLock       EdgeSource = "owner_lock"
	SourceExplicitBinding EdgeSource = "explicit_binding"
	SourceRule            EdgeSource = "rule"
	SourceModel           EdgeSource = "model"
	SourceRuntime         EdgeSource = "runtime"
	SourceImport          EdgeSource = "import"
)

// Action names a graph authorization action evaluated by Port.Can.
type Action string

const (
	ActionRead           Action = "read"
	ActionMessage        Action = "message"
	ActionSpawn          Action = "spawn"
	ActionReport         Action = "report"
	ActionWorkspaceWrite Action = "workspace_write"
	ActionOutboundWrite  Action = "outbound_write"
	ActionManage         Action = "manage"
)

// EventKind classifies an Event emitted by the graph.
type EventKind string

const (
	NodeUpserted               EventKind = "node_upserted"
	NodeStateChanged           EventKind = "node_state_changed"
	ConnectionPut              EventKind = "connection_put"
	ConnectionRemoved          EventKind = "connection_removed"
	TurnSettled                EventKind = "turn_settled"
	HandoverCompleted          EventKind = "handover_completed"
	ReportSubmitted            EventKind = "report_submitted"
	ObservedDiscoveryRequested EventKind = "observed_discovery_requested"
	ProjectTreeInitRequested   EventKind = "project_tree_init_requested"
	TreeChanged                EventKind = "tree_changed"
	FoldLinkSyncRequested      EventKind = "fold_link_sync_requested"
	TreeEventRecorded          EventKind = "tree_event_recorded"
	UserMentionsSubmitted      EventKind = "user_mentions_submitted"
	LaunchesFailRequested      EventKind = "launches_fail_requested"
)

// Node is a vertex in the L0 graph.
type Node struct {
	ID        NodeID            `json:"id"`
	Kind      NodeKind          `json:"kind"`
	State     NodeState         `json:"state"`
	Labels    map[string]string `json:"labels,omitempty"`
	Meta      json.RawMessage   `json:"meta,omitempty"`
	Revision  int64             `json:"revision,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
}

// Connection is a directed, typed, permission-carrying edge in the L0 graph.
type Connection struct {
	ID        ConnectionID    `json:"id"`
	Src       NodeID          `json:"src"`
	Dst       NodeID          `json:"dst"`
	Kind      ConnectionKind  `json:"kind"`
	Perms     []Perm          `json:"perms,omitempty"`
	Source    EdgeSource      `json:"source"`
	Locked    bool            `json:"locked,omitempty"`
	Meta      json.RawMessage `json:"meta,omitempty"`
	Revision  int64           `json:"revision"`
	Epoch     int64           `json:"epoch,omitempty"`
	ExpiresAt *time.Time      `json:"expires_at,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// Decision is the result of a graph Can(src, dst, action) or Verify(authority) evaluation.
type Decision struct {
	Allowed   bool       `json:"allowed"`
	Reason    string     `json:"reason,omitempty"`
	Blocker   *NodeID    `json:"blocker,omitempty"`
	Code      string     `json:"code,omitempty"`
	Authority *Authority `json:"authority,omitempty"`
}

// Event is an immutable graph mutation or domain notification emitted by Writer.Emit or mutations.
type Event struct {
	ID        EventID         `json:"id"`
	Kind      EventKind       `json:"kind"`
	Seq       int64           `json:"seq"`
	Timestamp time.Time       `json:"timestamp"`
	NodeID    NodeID          `json:"node_id,omitempty"`
	Conn      *Connection     `json:"conn,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

// NodeFilter selects nodes matching non-zero fields.
type NodeFilter struct {
	Kind   NodeKind          `json:"kind,omitempty"`
	Scope  ScopeID           `json:"scope,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
}

// ConnFilter selects connections matching non-zero fields.
type ConnFilter struct {
	Src            *NodeID        `json:"src,omitempty"`
	Dst            *NodeID        `json:"dst,omitempty"`
	Kind           ConnectionKind `json:"kind,omitempty"`
	IncludeExpired bool           `json:"include_expired,omitempty"`
	MinEpoch       int64          `json:"min_epoch,omitempty"`
}

// NodeDecoration is a typed component-contributed annotation attached to a Node via NodeDecorator.
type NodeDecoration struct {
	Key     string          `json:"key"`
	Payload json.RawMessage `json:"payload,omitempty"`
}
