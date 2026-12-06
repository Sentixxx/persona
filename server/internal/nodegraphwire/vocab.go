package nodegraphwire

import "strings"

// The names Persona's own components write into the graph today, and the NodeIDs they build from them. None of the
// lists below is a closed set: the graph accepts any well-formed name (ValidName), and a component with a kind of its
// own names it where it lives and builds its IDs with NewNodeID.

// Node kinds.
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

// Node states.
const (
	StateDormant    NodeState = "dormant"
	StateStarting   NodeState = "starting"
	StateLive       NodeState = "live"
	StateHibernated NodeState = "hibernated"
	StateTerminal   NodeState = "terminal"
	StateActive     NodeState = "active"
)

// Connection kinds.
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

// Edge sources.
const (
	SourceUser            EdgeSource = "user"
	SourceOwnerLock       EdgeSource = "owner_lock"
	SourceExplicitBinding EdgeSource = "explicit_binding"
	SourceRule            EdgeSource = "rule"
	SourceModel           EdgeSource = "model"
	SourceRuntime         EdgeSource = "runtime"
	SourceImport          EdgeSource = "import"
)

// Signal kinds.
const (
	SignalRetryDue         SignalKind = "retry_due"
	SignalHibernateDue     SignalKind = "hibernate_due"
	SignalHandoverPrompt   SignalKind = "handover_prompt"
	SignalHandoverFinish   SignalKind = "handover_finish"
	SignalReportDeliver    SignalKind = "report_deliver"
	SignalOutboundDispatch SignalKind = "outbound_dispatch"
	SignalNodeWake         SignalKind = "node_wake"
)

// Event kinds components emit through Writer.Emit.
const (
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
