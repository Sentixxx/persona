package roles

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/roleswire"
)

// Constraints returns the graph constraint for reporting edges.
func (*Service) Constraints() []GraphConstraint { return []GraphConstraint{reportingConstraint{}} }

type reportingConstraint struct{}

func (reportingConstraint) Kinds() []nodegraphwire.ConnectionKind {
	return []nodegraphwire.ConnectionKind{roleswire.ConnRoleReportsTo}
}

func (reportingConstraint) ValidatePut(ctx context.Context, g GraphReader, next nodegraphwire.Connection) error {
	return (LeaderHierarchyDriver{}).ValidateEdge(ctx, g, next)
}

func (reportingConstraint) ValidateDelete(context.Context, GraphReader, nodegraphwire.Connection) error {
	return nil
}

// Subscribers returns the hook that hands off reports after a role is archived.
func (s *Service) Subscribers() []GraphSubscriber {
	return []GraphSubscriber{archiveSubscriber{s.host}}
}

type archiveSubscriber struct{ host Host }

func (archiveSubscriber) Name() string { return "roles.archive" }

func (s archiveSubscriber) OnEvent(ctx context.Context, ev nodegraphwire.Event) {
	if ev.NodeID.Kind != roleswire.NodeKindRole ||
		(ev.Kind != nodegraphwire.NodeStateChanged && ev.Kind != nodegraphwire.NodeUpserted) {
		return
	}
	g := s.host.Graph()
	node, err := g.GetNode(ctx, ev.NodeID)
	if err == nil && node != nil && roleStatus(*node) == roleswire.RoleStatusArchived {
		err = handoffReports(ctx, g, node.ID)
	}
	if err != nil {
		slog.ErrorContext(ctx, "Role archive handoff failed", "role", ev.NodeID.String(), "error", err)
	}
}

func handoffReports(ctx context.Context, g GraphPort, archived nodegraphwire.NodeID) error {
	children, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Dst: &archived, Kind: roleswire.ConnRoleReportsTo})
	if err != nil || len(children) == 0 {
		return err
	}
	superior, err := survivingSuperior(ctx, g, archived)
	if err != nil {
		return err
	}
	var failed error
	for _, edge := range children {
		failed = errors.Join(failed, handoffReport(ctx, g, edge, superior))
	}
	return failed
}

func survivingSuperior(ctx context.Context, g GraphReader, archived nodegraphwire.NodeID) (nodegraphwire.NodeID, error) {
	seen := map[nodegraphwire.NodeID]bool{archived: true}
	for id := archived; ; {
		links, err := linksFrom(ctx, g, id, roleswire.ConnRoleReportsTo)
		if err != nil {
			return nodegraphwire.NodeID{}, err
		}
		target := newestLink(links)
		if target.IsZero() || seen[target] {
			return nodegraphwire.NodeID{}, nil
		}
		node, err := g.GetNode(ctx, target)
		if err != nil || node == nil {
			return nodegraphwire.NodeID{}, err
		}
		if target.Kind != roleswire.NodeKindRole || roleStatus(*node) != roleswire.RoleStatusArchived {
			return target, nil
		}
		seen[target] = true
		id = target
	}
}

func handoffReport(ctx context.Context, g GraphPort, old nodegraphwire.Connection, target nodegraphwire.NodeID) error {
	links, err := linksFrom(ctx, g, old.Src, roleswire.ConnRoleReportsTo)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(links, func(link nodegraphwire.Connection) bool { return link.ID == old.ID }) {
		return nil
	}
	if newestLink(links) != old.Dst {
		return g.DeleteConnection(ctx, old.ID)
	}
	child, err := g.GetNode(ctx, old.Src)
	if err != nil {
		return err
	}
	if child == nil {
		return g.DeleteConnection(ctx, old.ID)
	}
	meta, err := decodeRole(*child)
	if err != nil {
		return err
	}
	meta.ReportsTo = ""
	if !target.IsZero() {
		meta.ReportsTo = roleswire.RoleID(target.String())
	}
	next, err := roleNode(child.ID, meta)
	if err != nil {
		return err
	}
	if _, err := g.UpsertNode(ctx, next); err != nil {
		return err
	}
	return setLink(ctx, g, old.Src, roleswire.ConnRoleReportsTo, target, nodegraphwire.SourceRuntime)
}

// Decorators returns the role annotation for bound session nodes.
func (*Service) Decorators() []NodeDecorator { return []NodeDecorator{sessionRoleDecorator{}} }

type sessionRoleDecorator struct{}

func (sessionRoleDecorator) Key() string { return "role" }

// DecorateCandidates reads every role-to-session binding once and keeps the sessions among ids that have one.
// Decorate finds no role for a session without such a binding, so the others need no per-node reads. IDs are
// compared trimmed, as node reads resolve them, and returned as requested.
func (sessionRoleDecorator) DecorateCandidates(ctx context.Context, g GraphReader, ids []nodegraphwire.NodeID) (map[nodegraphwire.NodeID]bool, error) {
	want := make(map[nodegraphwire.NodeID][]nodegraphwire.NodeID, len(ids))
	for _, id := range ids {
		if id.Kind == nodegraphwire.KindSession {
			key := trimmedNodeID(id)
			want[key] = append(want[key], id)
		}
	}
	out := make(map[nodegraphwire.NodeID]bool)
	if len(want) == 0 {
		return out, nil
	}
	links, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: roleswire.ConnRoleBindsSession})
	if err != nil {
		return nil, err
	}
	for _, link := range links {
		if link.Src.Kind != roleswire.NodeKindRole {
			continue
		}
		for _, id := range want[trimmedNodeID(link.Dst)] {
			out[id] = true
		}
	}
	return out, nil
}

func trimmedNodeID(id nodegraphwire.NodeID) nodegraphwire.NodeID {
	id.Scope = nodegraphwire.ScopeID(strings.TrimSpace(string(id.Scope)))
	id.Entity = nodegraphwire.EntityID(strings.TrimSpace(string(id.Entity)))
	return id
}

func (sessionRoleDecorator) Decorate(ctx context.Context, g GraphReader, node nodegraphwire.Node) (any, bool) {
	if node.ID.Kind != nodegraphwire.KindSession {
		return nil, false
	}
	role, meta, err := roleForSession(ctx, g, node.ID)
	if err != nil || role == nil {
		return nil, false
	}
	return map[string]any{
		"role_id": roleswire.RoleID(role.ID.String()), "slug": meta.Slug, "name": meta.Name,
		"scope_kind": meta.ScopeKind, "scope_id": meta.ScopeID, "residency": meta.Residency, "status": meta.Status,
	}, true
}
