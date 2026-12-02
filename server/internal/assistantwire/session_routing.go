package assistantwire

func init() {
	Routes = append(Routes,
		"GET /api/v1/assistant/routing",
		"PUT /api/v1/assistant/routing",
		"GET /api/v1/assistant/routing/sessions",
		"POST /api/v1/assistant/routing/triage",
	)
}
