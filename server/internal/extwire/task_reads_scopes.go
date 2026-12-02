package extwire

func init() {
	addRouteScopes(map[string]string{
		"GET /api/v1/tasks":               ScopeTodosRead,
		"GET /api/v1/tasks/{id}":          ScopeTodosRead,
		"GET /api/v1/tasks/{id}/timeline": ScopeTodosRead,
	})
}
