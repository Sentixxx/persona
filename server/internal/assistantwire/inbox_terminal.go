package assistantwire

// InboxTerminalState is internal filing evidence, persisted with the Inbox row
// and omitted from listed/shown app responses. Progress/source receipts never share these keys.
type InboxTerminalState struct {
	Archived        map[string]bool `json:"archived,omitempty"`
	OwnerUnarchived bool            `json:"owner_unarchived,omitempty"`
	OwnerUnarchive  string          `json:"owner_unarchive,omitempty"`
}
