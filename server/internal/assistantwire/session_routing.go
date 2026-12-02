package assistantwire

func init() {
	Routes = append(Routes,
		"GET /api/v1/assistant/routing",
		"PUT /api/v1/assistant/routing",
		"POST /api/v1/assistant/routing/masters",
		"GET /api/v1/assistant/routing/sessions",
		"POST /api/v1/assistant/routing/triage",
	)
}
