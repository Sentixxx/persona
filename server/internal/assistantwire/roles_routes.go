package assistantwire

// roleswire depends on this package for launch settings. Keep these patterns
// in sync with its route constants.
func init() {
	Routes = append(Routes,
		"GET /api/v1/roles",
		"POST /api/v1/roles",
		"GET /api/v1/roles/{scope}/{slug}",
		"PUT /api/v1/roles/{scope}/{slug}",
		"DELETE /api/v1/roles/{scope}/{slug}",
		"POST /api/v1/roles/{scope}/{slug}/open",
		"POST /api/v1/roles/{scope}/{slug}/message",
		"GET /api/v1/roles/topology",
	)
}
