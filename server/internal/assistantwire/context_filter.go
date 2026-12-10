package assistantwire

// contextFilterRoutes are the context filter's routes, relayed like Routes.
var contextFilterRoutes = []string{
	"GET /api/v1/assistant/context-filter",
	"PUT /api/v1/assistant/context-filter",
}

func init() { Routes = append(Routes, contextFilterRoutes...) }
