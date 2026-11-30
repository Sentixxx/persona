package assistantwire

// RouteSpaceClose closes a whole space from its menu (#19120, docs/protocol/protocol.md "Close a space"): preview,
// confirm and undo on one route, answered by the manager that owns the machine.
const RouteSpaceClose = "POST /api/v1/machines/{mid}/spaces/close"

func init() { Routes = append(Routes, RouteSpaceClose) }
