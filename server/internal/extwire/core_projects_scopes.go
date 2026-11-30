package extwire

func init() {
	addRouteScopes(map[string]string{
		"GET /api/v1/projects":         ScopeAgentsRead,
		"GET /api/v1/projects/{id}":    ScopeAgentsRead,
		"PUT /api/v1/projects/{id}":    ScopeAgentsControl,
		"DELETE /api/v1/projects/{id}": ScopeAgentsControl,
	})
}
