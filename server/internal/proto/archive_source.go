package proto

// ArchiveSourceKind classifies who or what last archived or restored an Agent session.
type ArchiveSourceKind string

const (
	ArchiveSourceUser        ArchiveSourceKind = "user"         // manual archive / unarchive from a client or full-role API
	ArchiveSourceSpaceClose  ArchiveSourceKind = "space_close"  // Close Space (or its undo)
	ArchiveSourceAssistant   ArchiveSourceKind = "assistant"    // assistant MCP tool (agent_archive / agent_unarchive)
	ArchiveSourceIdleAPI     ArchiveSourceKind = "idle_api"     // guarded POST /api/v1/sessions/{mid}/{sid}/archive-idle
	ArchiveSourceAutoClosed  ArchiveSourceKind = "auto_closed"  // automatic archive of closed sessions (archive_closed_days)
	ArchiveSourceTaskRetired ArchiveSourceKind = "task_retired" // automatic retirement of a completed task's agent
	ArchiveSourceAutoActive  ArchiveSourceKind = "auto_active"  // automatic restore when new session activity is observed
)

// Valid reports whether k is one of the known archive source kinds.
func (k ArchiveSourceKind) Valid() bool {
	switch k {
	case ArchiveSourceUser, ArchiveSourceSpaceClose, ArchiveSourceAssistant, ArchiveSourceIdleAPI,
		ArchiveSourceAutoClosed, ArchiveSourceTaskRetired, ArchiveSourceAutoActive:
		return true
	}
	return false
}

// ArchiveSourceAction records the concrete operation within an ArchiveSource.Kind.
type ArchiveSourceAction string

const (
	ArchiveActionArchive         ArchiveSourceAction = "archive"
	ArchiveActionArchiveClose    ArchiveSourceAction = "archive_close"
	ArchiveActionForceArchive    ArchiveSourceAction = "force_archive"
	ArchiveActionUnarchive       ArchiveSourceAction = "unarchive"
	ArchiveActionSpaceClose      ArchiveSourceAction = "space_close"
	ArchiveActionSpaceCloseUndo  ArchiveSourceAction = "space_close_undo"
	ArchiveActionIdleArchive     ArchiveSourceAction = "archive_idle"
	ArchiveActionIdleClose       ArchiveSourceAction = "archive_idle_close"
	ArchiveActionAutoClosed      ArchiveSourceAction = "auto_closed"
	ArchiveActionTaskRetired     ArchiveSourceAction = "task_retired"
	ArchiveActionActivityRestore ArchiveSourceAction = "activity_restore"
)

// ArchiveSessionID identifies the assistant conversation that invoked an archive tool.
type ArchiveSessionID string

// ArchiveTodoID identifies the completed to-do whose retired agent was archived.
type ArchiveTodoID string

// ArchiveSource records who or what last changed an Agent session's archive state.
// Stored in SessionHierarchy so ordinary Session rows stay inside their allocation size class;
// encoded as the top-level "archive_source" wire key when present.
type ArchiveSource struct {
	Kind      ArchiveSourceKind   `json:"kind"`
	Action    ArchiveSourceAction `json:"action,omitempty"`
	Client    string              `json:"client,omitempty"`
	Device    string              `json:"device,omitempty"`
	Tool      string              `json:"tool,omitempty"`
	Extension string              `json:"extension,omitempty"`
	SessionID ArchiveSessionID    `json:"session_id,omitempty"`
	TodoID    ArchiveTodoID       `json:"todo_id,omitempty"`
	Reason    string              `json:"reason,omitempty"`
}

// Empty reports whether s carries no archive provenance fields.
func (s *ArchiveSource) Empty() bool {
	return s == nil || *s == (ArchiveSource{})
}

// Clone returns a shallow copy of s, or nil when s is empty.
func (s *ArchiveSource) Clone() *ArchiveSource {
	if s.Empty() {
		return nil
	}
	cp := *s
	return &cp
}

// Equal reports whether a and b describe the same archive source.
func (a *ArchiveSource) Equal(b *ArchiveSource) bool {
	if a.Empty() && b.Empty() {
		return true
	}
	if a.Empty() || b.Empty() {
		return false
	}
	return *a == *b
}

// ArchiveSource returns who or what archived this session, or nil when unknown or absent.
// Shared with the row's other copies: not to be modified in place.
func (s *Session) ArchiveSource() *ArchiveSource {
	if s.Hierarchy == nil {
		return nil
	}
	return s.Hierarchy.ArchiveSource
}

// SetArchiveSource replaces the session's archive source without mutating shared copies of the row.
func (s *Session) SetArchiveSource(src *ArchiveSource) {
	if s.ArchiveSource().Equal(src) {
		return
	}
	h := s.hierarchy()
	h.ArchiveSource = src.Clone()
	s.setHierarchy(h)
}
