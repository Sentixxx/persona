package prompts

// SnapshotRoutedMaster summarizes routine sessions delegated to one Project Master
// (Direction Lead) when hidden from the Main conversation's flat agent lists.
type SnapshotRoutedMaster struct {
	ID, Name               string
	Needs, Working, Unread int
	Total                  int
}
