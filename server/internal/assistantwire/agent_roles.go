package assistantwire

func init() {
	Routes = append(Routes,
		"GET /api/v1/roles",
		"POST /api/v1/roles",
		"DELETE /api/v1/roles/{id}",
	)
}
