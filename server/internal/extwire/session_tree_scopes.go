package extwire

func init() {
	addRouteScopes(map[string]string{
		"GET /api/v1/sessions/tree":           ScopeAgentsRead,
		"POST /api/v1/sessions/tree/roots":    ScopeAgentsControl,
		"POST /api/v1/sessions/tree/spawn":    ScopeAgentsControl,
		"POST /api/v1/sessions/tree/state":    ScopeAgentsControl,
		"PUT /api/v1/sessions/tree/config":    ScopeAgentsControl,
		"POST /api/v1/sessions/tree/reparent": ScopeAgentsControl,
		"POST /api/v1/sessions/tree/cancel":   ScopeAgentsControl,
	})
}
