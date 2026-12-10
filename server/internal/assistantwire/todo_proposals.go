package assistantwire

const (
	RouteTodoProposals      = "GET /api/v1/todos/{id}/proposals"
	RouteTodoProposalAction = "POST /api/v1/todos/{id}/proposals/{pid}/{action}"
)

func init() { Routes = append(Routes, RouteTodoProposals, RouteTodoProposalAction) }
