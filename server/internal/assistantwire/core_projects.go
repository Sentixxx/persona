package assistantwire

// Core Project routes: cross-machine directory groups (1 primary + 0..N secondary dirs per machine)
// optionally linked from homogeneous Session Tree nodes via project_id.
var coreProjectRoutes = []string{
	"GET /api/v1/projects",
	"GET /api/v1/projects/{id}",
	"PUT /api/v1/projects/{id}",
	"DELETE /api/v1/projects/{id}",
}

func init() { Routes = append(Routes, coreProjectRoutes...) }
