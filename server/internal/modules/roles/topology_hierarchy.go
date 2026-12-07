package roles

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/roleswire"
)

// LeaderHierarchyDriver implements direct reporting, subordinate, and peer relationships.
type LeaderHierarchyDriver struct{}

// Kind identifies the hierarchy topology.
func (LeaderHierarchyDriver) Kind() roleswire.TopologyKind { return roleswire.TopologyHierarchy }

// ValidateEdge checks that the proposed target exists, accepts reports, and cannot reach the source.
func (LeaderHierarchyDriver) ValidateEdge(ctx context.Context, g GraphReader, edge nodegraphwire.Connection) error {
	if edge.Src.Kind != roleswire.NodeKindRole || edge.Dst.Kind == roleswire.NodeKindOrgSpace {
		return fmt.Errorf("%w: a reporting edge must go from a role to a role or an anchor", errInvalidRole)
	}
	if edge.Src == edge.Dst {
		return fmt.Errorf("%w: a role cannot report to itself", errInvalidRole)
	}
	target, err := g.GetNode(ctx, edge.Dst)
	if err != nil {
		return err
	}
	if target == nil {
		return fmt.Errorf("%w: reporting target %s does not exist", errInvalidRole, edge.Dst)
	}
	if edge.Dst.Kind != roleswire.NodeKindRole {
		return nil
	}
	if roleStatus(*target) == roleswire.RoleStatusArchived {
		return fmt.Errorf("%w: reporting target %s is archived", errInvalidRole, edge.Dst)
	}

	seen := make(map[nodegraphwire.NodeID]bool)
	pending := []nodegraphwire.NodeID{edge.Dst}
	for len(pending) > 0 {
		id := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if id == edge.Src {
			return fmt.Errorf("%w: reporting to %s would create a cycle", errInvalidRole, edge.Dst)
		}
		if id.Kind != roleswire.NodeKindRole || seen[id] {
			continue
		}
		seen[id] = true
		links, err := linksFrom(ctx, g, id, roleswire.ConnRoleReportsTo)
		if err != nil {
			return err
		}
		for _, link := range links {
			pending = append(pending, link.Dst)
		}
	}
	return nil
}

// ResolveReportTargets returns the role's current direct reporting target, if any.
func (LeaderHierarchyDriver) ResolveReportTargets(ctx context.Context, g GraphReader, role nodegraphwire.NodeID) ([]nodegraphwire.NodeID, error) {
	links, err := linksFrom(ctx, g, role, roleswire.ConnRoleReportsTo)
	if target := newestLink(links); err == nil && !target.IsZero() {
		return []nodegraphwire.NodeID{target}, nil
	}
	return nil, err
}

// RenderNeighborhood fills the hierarchy portion of a role context block.
func (driver LeaderHierarchyDriver) RenderNeighborhood(ctx context.Context, g GraphReader, role nodegraphwire.NodeID, block *roleswire.RoleContextBlock) error {
	var err error
	block.Subordinates, err = reportingRoster(ctx, g, role, nodegraphwire.NodeID{})
	if err != nil {
		return err
	}
	targets, err := driver.ResolveReportTargets(ctx, g, role)
	if err != nil || len(targets) == 0 {
		return err
	}
	block.Superior, err = contextRef(ctx, g, targets[0])
	if err != nil {
		return err
	}
	block.Peers, err = reportingRoster(ctx, g, targets[0], role)
	return err
}

func reportingRoster(ctx context.Context, g GraphReader, superior, except nodegraphwire.NodeID) ([]roleswire.RoleRef, error) {
	edges, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Dst: &superior, Kind: roleswire.ConnRoleReportsTo})
	if err != nil {
		return nil, err
	}
	var roster []roleswire.RoleRef
	for _, edge := range edges {
		if edge.Src == except || edge.Src.Kind != roleswire.NodeKindRole {
			continue
		}
		ref, err := contextRef(ctx, g, edge.Src)
		if err != nil {
			return nil, err
		}
		if ref != nil {
			roster = append(roster, *ref)
		}
	}
	slices.SortFunc(roster, func(a, b roleswire.RoleRef) int { return cmp.Compare(a.ID, b.ID) })
	return roster, nil
}

func contextRef(ctx context.Context, g GraphReader, id nodegraphwire.NodeID) (*roleswire.RoleRef, error) {
	node, err := g.GetNode(ctx, id)
	if err != nil || node == nil {
		return nil, err
	}
	if id.Kind != roleswire.NodeKindRole {
		return &roleswire.RoleRef{ID: roleswire.RoleID(id.String()), Slug: string(id.Entity), Name: cmp.Or(node.Labels["name"], string(id.Entity))}, nil
	}
	if roleStatus(*node) == roleswire.RoleStatusArchived {
		return nil, nil
	}
	meta, err := decodeRole(*node)
	if err != nil {
		return nil, err
	}
	return &roleswire.RoleRef{
		ID: roleswire.RoleID(id.String()), Slug: meta.Slug, Name: meta.Name, Residency: meta.Residency, Status: meta.Status,
	}, nil
}
