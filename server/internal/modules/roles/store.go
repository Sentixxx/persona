package roles

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/roleswire"
)

var (
	errInvalidRole        = errors.New("invalid role")
	errRoleMissing        = errors.New("role not found")
	errRoleClosed         = errors.New("role is not active")
	errRoleExists         = errors.New("a role with this scope and slug already exists")
	errStaleRevision      = errors.New("stale role revision")
	errReservedRole       = errors.New("project-manager is reserved for the managed project coordinator")
	errLockedRoot         = errors.New("the scope owner controls this root role")
	errSessionUnavailable = errors.New("the role's bound session is currently unavailable")
	errSessionPolicy      = errors.New("cannot update the bound session policy")
)

type roleMetadata struct {
	roleswire.RoleSpec
	Topology roleswire.TopologyKind `json:"topology"`
}

type spaceRecord struct {
	ID roleswire.SpaceID `json:"id"`
	roleswire.OrgSpaceSpec
}

func roleStatus(node nodegraphwire.Node) roleswire.RoleStatus {
	if status := roleswire.RoleStatus(node.State); status.Valid() {
		return status
	}
	return roleswire.RoleStatus(node.Labels[roleswire.LabelStatus])
}

func decodeRole(node nodegraphwire.Node) (roleMetadata, error) {
	var meta roleMetadata
	if err := json.Unmarshal(node.Meta, &meta); err != nil {
		return roleMetadata{}, fmt.Errorf("read role %s: %w", node.ID, err)
	}
	if status := roleStatus(node); status.Valid() {
		meta.Status = status
	}
	return meta, nil
}

func roleNode(id nodegraphwire.NodeID, meta roleMetadata) (nodegraphwire.Node, error) {
	raw, err := json.Marshal(meta)
	if err != nil {
		return nodegraphwire.Node{}, err
	}
	labels := scopeLabels(meta.ScopeKind, meta.ScopeID)
	labels[roleswire.LabelSlug] = meta.Slug
	labels[roleswire.LabelResidency] = string(meta.Residency)
	labels[roleswire.LabelTopology] = string(meta.Topology)
	labels[roleswire.LabelStatus] = string(meta.Status)
	if roleResident(meta.RoleSpec) {
		labels[roleswire.LabelResident] = "true"
	}
	return nodegraphwire.Node{
		ID: id, Kind: id.Kind, State: nodegraphwire.NodeState(meta.Status), Labels: labels, Meta: raw,
	}, nil
}

func roleResident(spec roleswire.RoleSpec) bool {
	return spec.Status != roleswire.RoleStatusArchived && spec.Residency == roleswire.RoleResidencyResident
}

func isProjectCoordinator(spec roleswire.RoleSpec) bool {
	return spec.ScopeKind == roleswire.ScopeKindProject && spec.Slug == roleswire.ProjectManagerRoleSlug
}

func scopeLabels(kind roleswire.ScopeKind, id roleswire.ScopeID) map[string]string {
	labels := make(map[string]string, 2)
	if kind != "" {
		labels[roleswire.LabelScopeKind] = string(kind)
	}
	if id != "" {
		labels[roleswire.LabelScopeID] = string(id)
	}
	return labels
}

func scopedNodes(ctx context.Context, g GraphReader, kind nodegraphwire.NodeKind, scopeKind roleswire.ScopeKind, scopeID roleswire.ScopeID) ([]nodegraphwire.Node, error) {
	nodes, err := g.ListNodes(ctx, nodegraphwire.NodeFilter{Kind: kind, Labels: scopeLabels(scopeKind, scopeID)})
	slices.SortFunc(nodes, func(a, b nodegraphwire.Node) int { return cmp.Compare(a.ID.String(), b.ID.String()) })
	return nodes, err
}

func getRole(ctx context.Context, g GraphReader, id nodegraphwire.NodeID) (*nodegraphwire.Node, error) {
	node, err := g.GetNode(ctx, id)
	if err == nil && node == nil {
		err = errRoleMissing
	}
	return node, err
}

func linksFrom(ctx context.Context, g GraphReader, src nodegraphwire.NodeID, kind nodegraphwire.ConnectionKind) ([]nodegraphwire.Connection, error) {
	return g.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &src, Kind: kind})
}

func newestLink(links []nodegraphwire.Connection) nodegraphwire.NodeID {
	if len(links) == 0 {
		return nodegraphwire.NodeID{}
	}
	return slices.MaxFunc(links, func(a, b nodegraphwire.Connection) int {
		return cmp.Or(a.UpdatedAt.Compare(b.UpdatedAt), cmp.Compare(a.ID, b.ID))
	}).Dst
}

// setLink installs the new target before removing old links so a failed put preserves the old target.
// Retrying the same write also removes links left by an interrupted cleanup.
func setLink(ctx context.Context, g GraphPort, src nodegraphwire.NodeID, kind nodegraphwire.ConnectionKind, dst nodegraphwire.NodeID, source nodegraphwire.EdgeSource) error {
	links, err := linksFrom(ctx, g, src, kind)
	if err != nil {
		return err
	}
	if !dst.IsZero() && !slices.ContainsFunc(links, func(link nodegraphwire.Connection) bool { return link.Dst == dst }) {
		if _, err := g.PutConnection(ctx, nodegraphwire.Connection{Src: src, Dst: dst, Kind: kind, Source: source}); err != nil {
			return err
		}
	}
	for _, link := range links {
		if link.Dst != dst {
			if err := g.DeleteConnection(ctx, link.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func roleRecord(ctx context.Context, g GraphReader, node nodegraphwire.Node) (roleswire.RoleRecord, error) {
	meta, err := decodeRole(node)
	if err != nil {
		return roleswire.RoleRecord{}, err
	}
	reporting, err := linksFrom(ctx, g, node.ID, roleswire.ConnRoleReportsTo)
	if err != nil {
		return roleswire.RoleRecord{}, err
	}
	membership, err := linksFrom(ctx, g, node.ID, roleswire.ConnRoleInSpace)
	if err != nil {
		return roleswire.RoleRecord{}, err
	}
	bindings, err := linksFrom(ctx, g, node.ID, roleswire.ConnRoleBindsSession)
	if err != nil {
		return roleswire.RoleRecord{}, err
	}
	target, space, session := newestLink(reporting), newestLink(membership), newestLink(bindings)
	meta.ReportsTo, meta.SpaceID = "", ""
	if !target.IsZero() {
		meta.ReportsTo = roleswire.RoleID(target.String())
	}
	if !space.IsZero() {
		meta.SpaceID = roleswire.SpaceID(space.String())
	}

	record := roleswire.RoleRecord{
		ID: roleswire.RoleID(node.ID.String()), Spec: meta.RoleSpec,
		Revision: node.Revision, CreatedAt: node.CreatedAt, UpdatedAt: node.UpdatedAt,
	}
	if session.Kind == nodegraphwire.KindSession {
		record.BoundSessionKey = string(session.Scope) + "/" + string(session.Entity)
		record.BoundMachineID = roleswire.MachineID(session.Scope)
		record.BoundSessionID = roleswire.SessionID(session.Entity)
	}
	return record, nil
}

func spaceAnchor(ctx context.Context, g GraphReader, spec roleswire.OrgSpaceSpec) (nodegraphwire.NodeID, error) {
	var id nodegraphwire.NodeID
	if spec.ExternalScopeRef != "" {
		var err error
		id, err = nodegraphwire.ParseNodeID(spec.ExternalScopeRef)
		if err != nil || id.Kind == roleswire.NodeKindRole || id.Kind == roleswire.NodeKindOrgSpace {
			return nodegraphwire.NodeID{}, fmt.Errorf("%w: invalid organization space anchor", errInvalidRole)
		}
	} else if spec.ScopeKind == roleswire.ScopeKindProject {
		id = nodegraphwire.ProjectNodeID(string(spec.ScopeID))
	} else {
		return id, nil
	}
	node, err := g.GetNode(ctx, id)
	if err != nil {
		return nodegraphwire.NodeID{}, err
	}
	if node == nil {
		if spec.ExternalScopeRef != "" {
			return nodegraphwire.NodeID{}, fmt.Errorf("%w: organization space anchor %s does not exist", errInvalidRole, id)
		}
		return nodegraphwire.NodeID{}, nil
	}
	return id, nil
}

func saveSpace(ctx context.Context, g GraphPort, spec roleswire.OrgSpaceSpec) error {
	spec.ScopeKind = roleswire.ScopeKind(strings.TrimSpace(string(spec.ScopeKind)))
	spec.ScopeID = roleswire.ScopeID(strings.TrimSpace(string(spec.ScopeID)))
	spec.Name = strings.TrimSpace(spec.Name)
	spec.ExternalScopeRef = strings.TrimSpace(spec.ExternalScopeRef)
	if spec.Topology == "" {
		spec.Topology = roleswire.TopologyHierarchy
	}
	if !nodegraphwire.ValidName(string(spec.ScopeKind)) || !nodegraphwire.ValidName(string(spec.ScopeID)) || spec.Name == "" {
		return fmt.Errorf("%w: an organization space needs a valid scope and name", errInvalidRole)
	}
	if _, err := topologyDriver(spec.Topology); err != nil {
		return err
	}
	anchor, err := spaceAnchor(ctx, g, spec)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	id := roleswire.OrgSpaceNodeID(spec.ScopeKind, string(spec.ScopeID))
	labels := scopeLabels(spec.ScopeKind, spec.ScopeID)
	labels[roleswire.LabelTopology] = string(spec.Topology)
	if _, err := g.UpsertNode(ctx, nodegraphwire.Node{
		ID: id, Kind: id.Kind, State: nodegraphwire.StateActive, Labels: labels, Meta: raw,
	}); err != nil {
		return err
	}
	return setLink(ctx, g, id, roleswire.ConnSpaceAttachedTo, anchor, nodegraphwire.SourceRuntime)
}
