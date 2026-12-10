package supervisionshadow

// IsFormerMain retains the legacy membership predicate exactly. The assistant
// supplies only the stored session spelling; no tree identity changes its answer.
func IsFormerMain[T any](former []T, id string, session func(T) string) bool {
	if id == "" {
		return false
	}
	for _, f := range former {
		if session(f) == id {
			return true
		}
	}
	return false
}

// IsExplicitTransfer recognizes both persisted spellings of an explicit move.
// Blank and planning sources retain their existing meanings.
func IsExplicitTransfer(source string) bool {
	return source == "explicit" || source == "explicit_transfer"
}
