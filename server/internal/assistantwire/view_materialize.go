package assistantwire

// MethodViewMaterialize is the node method the manager calls to write a managed rulebook's rendered view into a file
// on that computer. The request names a target only by its slug: which files the slug writes is the node's own
// configuration (view-targets.json in its data folder), never the manager's, so no path ever crosses the wire.
const MethodViewMaterialize = "assistant.view_materialize"

// Error codes a node answers assistant.view_materialize with.
const (
	CodeViewTargetNotAllowed = "target_not_allowed" // the slug is not in the node's view_targets
	CodeViewBadDigest        = "bad_digest"         // active_sha256 does not match active_markdown
	CodeViewUnsafePath       = "unsafe_path"        // a target file is a symbolic link, or its folder cannot be opened
)

// ViewMaterializeRequest is one rendered view to write. ActiveSHA256 is the lowercase hex SHA-256 of ActiveMarkdown's
// bytes. HistoryMarkdown, when set, replaces the managed region of the target's history file.
type ViewMaterializeRequest struct {
	TargetSlug      string `json:"target_slug"`
	Rev             int64  `json:"rev"`
	ActiveMarkdown  string `json:"active_markdown"`
	ActiveSHA256    string `json:"active_sha256"`
	HistoryMarkdown string `json:"history_markdown,omitempty"`
	Reason          string `json:"reason,omitempty"`
}

// ViewMaterializeResponse says what the node did. Paths in it are file names relative to the target's folder.
type ViewMaterializeResponse struct {
	TargetSlug            string `json:"target_slug"`
	Rev                   int64  `json:"rev"`
	ActiveWritten         bool   `json:"active_written"`
	HistoryWritten        bool   `json:"history_written"`
	ManualEditOverwritten bool   `json:"manual_edit_overwritten,omitempty"`
	BackupPath            string `json:"backup_path,omitempty"`
	GitCommitted          bool   `json:"git_committed,omitempty"`
	GitCommit             string `json:"git_commit,omitempty"`
	GitError              string `json:"git_error,omitempty"`
}
