package assistantwire

// Hierarchical Session Tree routes:
// Every node is a homogeneous Session entity; parent/root links, workspace bindings,
// and monotonically attenuated capability budgets are enforced by the Core kernel.
var sessionTreeRoutes = []string{
	"GET /api/v1/sessions/tree",
	"POST /api/v1/sessions/tree/roots",
	"POST /api/v1/sessions/tree/spawn",
	"POST /api/v1/sessions/tree/state",
	"POST /api/v1/sessions/tree/cancel",
}

func init() { Routes = append(Routes, sessionTreeRoutes...) }
