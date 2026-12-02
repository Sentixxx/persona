package assistantwire

// Hierarchical Session Tree routes:
// Every node is a homogeneous Session entity; parent/root links, optional directory groups,
// workspace bindings, reparenting, and monotonically attenuated capability budgets are enforced by the Core kernel.
var sessionTreeRoutes = []string{
	"GET /api/v1/sessions/tree",
	"POST /api/v1/sessions/tree/roots",
	"POST /api/v1/sessions/tree/spawn",
	"POST /api/v1/sessions/tree/state",
	"PUT /api/v1/sessions/tree/config",
	"POST /api/v1/sessions/tree/reparent",
	"POST /api/v1/sessions/tree/cancel",
	"POST /api/v1/sessions/tree/resume",
	"POST /api/v1/sessions/tree/handover",
	"GET /api/v1/sessions/tree/events",
	"GET /api/v1/sessions/tree/settings",
	"PUT /api/v1/sessions/tree/settings",
}

func init() { Routes = append(Routes, sessionTreeRoutes...) }
