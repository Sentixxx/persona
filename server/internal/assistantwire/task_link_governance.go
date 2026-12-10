package assistantwire

// TaskLinkState is a governed association's persisted lifecycle spelling.
// Unknown values from a newer peer grant no automation authority.
type TaskLinkState string

const (
	TaskLinkStateSuggested TaskLinkState = "suggested"
	TaskLinkStateConfirmed TaskLinkState = "confirmed"
	TaskLinkStateRejected  TaskLinkState = "rejected"
)

// TaskLinkSourceKind describes provenance; authority is derived by the manager.
type TaskLinkSourceKind string

// TaskLinkConfidence is optional classifier evidence, never an authorization.
type TaskLinkConfidence string
