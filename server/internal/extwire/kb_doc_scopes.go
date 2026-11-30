package extwire

func init() {
	addRouteScopes(map[string]string{
		"PUT /api/v1/kb/docs/{id}/content": ScopeKBWrite,
	})
}
