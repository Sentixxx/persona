package roles

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/roleswire"
)

// TopologyDriver defines reporting and the neighborhood supplied to a role session.
type TopologyDriver interface {
	Kind() roleswire.TopologyKind
	ValidateEdge(ctx context.Context, g GraphReader, edge nodegraphwire.Connection) error
	ResolveReportTargets(ctx context.Context, g GraphReader, role nodegraphwire.NodeID) ([]nodegraphwire.NodeID, error)
	RenderNeighborhood(ctx context.Context, g GraphReader, role nodegraphwire.NodeID, block *roleswire.RoleContextBlock) error
}

func topologyDriver(kind roleswire.TopologyKind) (TopologyDriver, error) {
	driver := LeaderHierarchyDriver{}
	if kind == driver.Kind() {
		return driver, nil
	}
	return nil, fmt.Errorf("%w: unsupported topology %q", errInvalidRole, kind)
}

func reportsToID(raw roleswire.RoleID, scope roleswire.ScopeID) (nodegraphwire.NodeID, error) {
	target := string(raw)
	if target == "" {
		return nodegraphwire.NodeID{}, nil
	}
	if nodegraphwire.ValidName(target) {
		return roleswire.RoleNodeID(string(scope), target), nil
	}
	id, err := nodegraphwire.ParseNodeID(target)
	if err != nil || id.String() != target {
		return nodegraphwire.NodeID{}, fmt.Errorf("%w: invalid reporting target %q", errInvalidRole, target)
	}
	return id, nil
}
