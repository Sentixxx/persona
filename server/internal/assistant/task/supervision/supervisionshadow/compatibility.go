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
