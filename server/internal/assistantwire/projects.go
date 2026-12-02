package assistantwire

func init() {
	Routes = append(Routes,
		"GET /api/v1/projects",
		"GET /api/v1/projects/{id}/workspace",
		"POST /api/v1/projects/{id}/issues",
		"PATCH /api/v1/projects/{id}/issues/{issue_id}",
		"DELETE /api/v1/projects/{id}/issues/{issue_id}",
		"POST /api/v1/projects/{id}/issues/{issue_id}/assign",
		"POST /api/v1/projects/{id}/issues/{issue_id}/comment",
		"POST /api/v1/projects/{id}/sessions/{mid}/{sid}/move",
		"POST /api/v1/projects/{id}/sessions/{mid}/{sid}/promote",
	)
}
