package roles

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/roleswire"
)

// Service is the roles layer on one manager.
type Service struct {
	host Host
	// Serialize role writes and session starts. Subscribers run synchronously and use the graph directly.
	mu sync.Mutex
}

var (
	_ Layer                 = (*Service)(nil)
	_ roleswire.ScopeClient = (*Service)(nil)
)

// New constructs the layer for the given host.
func New(h Host) *Service { return &Service{host: h} }

// ScopeClient exposes this layer to scope owners.
func (s *Service) ScopeClient() roleswire.ScopeClient { return s }

// EnsureOrgSpace creates or updates a scope's organization space.
func (s *Service) EnsureOrgSpace(ctx context.Context, spec roleswire.OrgSpaceSpec) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return saveSpace(ctx, s.host.Graph(), spec)
}

// EnsureRootRole installs the initial root role and preserves subsequent edits on repeated calls.
func (s *Service) EnsureRootRole(ctx context.Context, spec roleswire.RoleSpec) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	spec = normalizeRoleSpec(spec)
	if spec.Status == "" {
		spec.Status = roleswire.RoleStatusActive
	}
	if spec.Residency == "" {
		spec.Residency = roleswire.RoleResidencyResident
	}
	spec.LockedRoot = true
	if err := roleswire.ValidateRoleSpec(spec); err != nil {
		return fmt.Errorf("%w: %s", errInvalidRole, err)
	}
	target, err := reportsToID(spec.ReportsTo, spec.ScopeID)
	if err != nil {
		return err
	}
	if target.Kind == roleswire.NodeKindRole {
		return fmt.Errorf("%w: a root role can only report to an anchor", errInvalidRole)
	}
	g := s.host.Graph()
	id := roleswire.RoleNodeID(string(spec.ScopeID), spec.Slug)
	node, err := g.GetNode(ctx, id)
	if err != nil {
		return err
	}
	if node != nil {
		meta, err := decodeRole(*node)
		if err != nil {
			return err
		}
		if meta.ScopeKind != spec.ScopeKind {
			return fmt.Errorf("%w: scope kind differs from the existing role", errInvalidRole)
		}
		next := meta.RoleSpec
		next.LockedRoot = true
		if !meta.LockedRoot {
			next.ReportsTo = spec.ReportsTo
		}
		if meta.Status == roleswire.RoleStatusArchived || spec.Status == roleswire.RoleStatusArchived {
			next.Status = spec.Status
		}
		if !meta.LockedRoot || next.Status != meta.Status {
			_, err := saveRole(ctx, g, next, node, func() error {
				return s.syncBindingResidency(ctx, g, id, roleResident(next))
			})
			return err
		}
		if meta.Status == roleswire.RoleStatusArchived {
			_, err := s.archiveRole(ctx, g, *node)
			return err
		}
		// The node can exist before all its links if a prior create was interrupted.
		space, err := ensureRoleSpace(ctx, g, meta.RoleSpec)
		if err != nil {
			return err
		}
		if err := setLink(ctx, g, id, roleswire.ConnRoleInSpace, space.ID, nodegraphwire.SourceRuntime); err != nil {
			return err
		}
		if meta.ReportsTo != "" {
			target, err := reportsToID(meta.ReportsTo, meta.ScopeID)
			if err != nil {
				return err
			}
			return setLink(ctx, g, id, roleswire.ConnRoleReportsTo, target, nodegraphwire.SourceRuntime)
		}
		return nil
	}
	_, err = saveRole(ctx, g, spec, nil, nil)
	return err
}

// ListRolesByScope returns the roles and their current bindings in a scope.
func (s *Service) ListRolesByScope(ctx context.Context, scopeKind roleswire.ScopeKind, scopeID roleswire.ScopeID) ([]roleswire.RoleRecord, error) {
	nodes, err := scopedNodes(ctx, s.host.Graph(), roleswire.NodeKindRole, scopeKind, scopeID)
	if err != nil {
		return nil, err
	}
	records := make([]roleswire.RoleRecord, 0, len(nodes))
	for _, node := range nodes {
		record, err := s.record(ctx, node)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, nil
}

// RetireScopeRoles archives every role in the scope and hands off its reports.
func (s *Service) RetireScopeRoles(ctx context.Context, scopeKind roleswire.ScopeKind, scopeID roleswire.ScopeID) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !nodegraphwire.ValidName(string(scopeKind)) || !nodegraphwire.ValidName(string(scopeID)) {
		return fmt.Errorf("%w: a scope kind and id are required to retire roles", errInvalidRole)
	}
	g := s.host.Graph()
	nodes, err := scopedNodes(ctx, g, roleswire.NodeKindRole, scopeKind, scopeID)
	if err != nil {
		return err
	}
	for _, node := range nodes {
		current, err := getRole(ctx, g, node.ID)
		if err != nil {
			return err
		}
		if _, err := s.archiveRole(ctx, g, *current); err != nil {
			return err
		}
	}
	return nil
}

func normalizeRoleSpec(spec roleswire.RoleSpec) roleswire.RoleSpec {
	spec.ScopeKind = roleswire.ScopeKind(strings.TrimSpace(string(spec.ScopeKind)))
	spec.ScopeID = roleswire.ScopeID(strings.TrimSpace(string(spec.ScopeID)))
	spec.Slug = strings.TrimSpace(spec.Slug)
	spec.Name = strings.TrimSpace(spec.Name)
	spec.ReportsTo = roleswire.RoleID(strings.TrimSpace(string(spec.ReportsTo)))
	spec.SpaceID = roleswire.SpaceID(strings.TrimSpace(string(spec.SpaceID)))
	return spec
}

func ensureRoleSpace(ctx context.Context, g GraphPort, spec roleswire.RoleSpec) (nodegraphwire.Node, error) {
	id := roleswire.OrgSpaceNodeID(spec.ScopeKind, string(spec.ScopeID))
	if spec.SpaceID != "" && string(spec.SpaceID) != id.String() {
		return nodegraphwire.Node{}, fmt.Errorf("%w: role must belong to its scope's organization space", errInvalidRole)
	}
	space, err := g.GetNode(ctx, id)
	if err != nil {
		return nodegraphwire.Node{}, err
	}
	if space != nil {
		return *space, nil
	}
	if err := saveSpace(ctx, g, roleswire.OrgSpaceSpec{
		ScopeKind: spec.ScopeKind, ScopeID: spec.ScopeID, Name: string(spec.ScopeID), Topology: roleswire.TopologyHierarchy,
	}); err != nil {
		return nodegraphwire.Node{}, err
	}
	space, err = g.GetNode(ctx, id)
	if err == nil && space == nil {
		err = fmt.Errorf("organization space %s was not stored", id)
	}
	if err != nil {
		return nodegraphwire.Node{}, err
	}
	return *space, nil
}

func saveRole(ctx context.Context, g GraphPort, spec roleswire.RoleSpec, prev *nodegraphwire.Node, beforeWrite func() error) (nodegraphwire.Node, error) {
	if err := roleswire.ValidateRoleSpec(spec); err != nil {
		return nodegraphwire.Node{}, fmt.Errorf("%w: %s", errInvalidRole, err)
	}
	id := roleswire.RoleNodeID(string(spec.ScopeID), spec.Slug)
	if prev != nil && prev.Labels[roleswire.LabelScopeKind] != string(spec.ScopeKind) {
		return nodegraphwire.Node{}, fmt.Errorf("%w: scope kind cannot change", errInvalidRole)
	}
	target, err := reportsToID(spec.ReportsTo, spec.ScopeID)
	if err != nil {
		return nodegraphwire.Node{}, err
	}
	// Validate before creating the space or updating the role.
	if !target.IsZero() {
		if err := (LeaderHierarchyDriver{}).ValidateEdge(ctx, g, nodegraphwire.Connection{Src: id, Dst: target, Kind: roleswire.ConnRoleReportsTo}); err != nil {
			return nodegraphwire.Node{}, err
		}
		spec.ReportsTo = roleswire.RoleID(target.String())
	}
	space, err := ensureRoleSpace(ctx, g, spec)
	if err != nil {
		return nodegraphwire.Node{}, err
	}
	spec.SpaceID = roleswire.SpaceID(space.ID.String())
	topology := roleswire.TopologyKind(space.Labels[roleswire.LabelTopology])
	node, err := roleNode(id, roleMetadata{RoleSpec: spec, Topology: topology})
	if err != nil {
		return nodegraphwire.Node{}, err
	}
	if beforeWrite != nil {
		if err := beforeWrite(); err != nil {
			return nodegraphwire.Node{}, err
		}
	}

	if prev == nil {
		// Graph implementations may require the source node to exist before adding an edge.
		node, err = g.UpsertNode(ctx, node)
		if err != nil {
			return nodegraphwire.Node{}, err
		}
	}
	if err := setLink(ctx, g, id, roleswire.ConnRoleInSpace, space.ID, nodegraphwire.SourceRuntime); err != nil {
		return nodegraphwire.Node{}, err
	}
	if err := setLink(ctx, g, id, roleswire.ConnRoleReportsTo, target, nodegraphwire.SourceUser); err != nil {
		return nodegraphwire.Node{}, err
	}
	if prev != nil {
		// The archive subscriber reads these links as soon as the new state is committed.
		node, err = g.UpsertNode(ctx, node)
		if err != nil {
			return nodegraphwire.Node{}, err
		}
	}
	if spec.Status == roleswire.RoleStatusArchived {
		err = handoffReports(ctx, g, id)
	}
	return node, err
}

func (s *Service) syncBindingPolicy(ctx context.Context, g GraphReader, role nodegraphwire.NodeID, spec roleswire.RoleSpec) (func(context.Context) error, error) {
	links, err := linksFrom(ctx, g, role, roleswire.ConnRoleBindsSession)
	if err != nil {
		return nil, err
	}
	current := newestLink(links)
	if current.IsZero() {
		return nil, nil
	}
	for _, link := range links {
		if link.Dst != current {
			if err := s.syncSessionResidency(ctx, link.Dst, false); err != nil {
				return nil, fmt.Errorf("%w: %v", errSessionPolicy, err)
			}
		}
	}
	undo, err := s.host.UpdateRoleSessionPolicy(ctx, string(current.Scope), string(current.Entity), spec, roleResident(spec))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errSessionPolicy, err)
	}
	return undo, nil
}

func (s *Service) archiveRole(ctx context.Context, g GraphPort, node nodegraphwire.Node) (nodegraphwire.Node, error) {
	meta, err := decodeRole(node)
	if err != nil {
		return nodegraphwire.Node{}, err
	}
	lockCoordinator := isProjectCoordinator(meta.RoleSpec) && !meta.LockedRoot
	if meta.Status != roleswire.RoleStatusArchived || lockCoordinator {
		meta.Status = roleswire.RoleStatusArchived
		if lockCoordinator {
			meta.LockedRoot = true
			meta.ReportsTo = ""
		}
		next, err := roleNode(node.ID, meta)
		if err != nil {
			return nodegraphwire.Node{}, err
		}
		node, err = g.UpsertNode(ctx, next)
		if err != nil {
			return nodegraphwire.Node{}, err
		}
	}
	// A scope owner or HTTP caller can retry the handoff if a graph hook write failed.
	if err := s.syncBindingResidency(ctx, g, node.ID, false); err != nil {
		return node, err
	}
	return node, handoffReports(ctx, g, node.ID)
}

func (s *Service) record(ctx context.Context, node nodegraphwire.Node) (roleswire.RoleRecord, error) {
	record, err := roleRecord(ctx, s.host.Graph(), node)
	if err == nil && record.BoundSessionID != "" {
		record.RuntimeState, _ = s.host.LiveSessionState(ctx, string(record.BoundMachineID), string(record.BoundSessionID))
	}
	return record, err
}

// OpenRole opens the registered role and returns its admitted session binding.
func (s *Service) OpenRole(ctx context.Context, id roleswire.RoleID) (roleswire.RoleRecord, error) {
	key, err := nodegraphwire.ParseNodeID(string(id))
	if err != nil {
		return roleswire.RoleRecord{}, err
	}
	return s.open(ctx, key)
}

func (s *Service) open(ctx context.Context, id nodegraphwire.NodeID) (roleswire.RoleRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	g := s.host.Graph()
	node, err := getRole(ctx, g, id)
	if err != nil {
		return roleswire.RoleRecord{}, err
	}
	record, err := roleRecord(ctx, g, *node)
	if err != nil {
		return roleswire.RoleRecord{}, err
	}
	if record.Spec.Status != roleswire.RoleStatusActive {
		return roleswire.RoleRecord{}, errRoleClosed
	}
	if record.BoundSessionID != "" {
		machine, session := string(record.BoundMachineID), string(record.BoundSessionID)
		state, availability := s.host.LiveSessionState(ctx, machine, session)
		switch availability {
		case roleswire.SessionLive:
			if err := s.setBinding(ctx, g, id, nodegraphwire.SessionNodeID(machine, session), roleResident(record.Spec)); err != nil {
				return roleswire.RoleRecord{}, err
			}
			record.RuntimeState = state
			return record, nil
		case roleswire.SessionGone:
			// A deleted session can be replaced.
		default:
			return roleswire.RoleRecord{}, errSessionUnavailable
		}
	}
	machine, session, err := s.host.StartRoleConversation(ctx, record.Spec)
	if err != nil {
		return roleswire.RoleRecord{}, err
	}
	binding := nodegraphwire.SessionNodeID(machine, session)
	if binding.Scope == "" || binding.Entity == "" {
		return roleswire.RoleRecord{}, fmt.Errorf("role launch returned an incomplete session identity")
	}
	if err := s.setBinding(ctx, g, id, binding, roleResident(record.Spec)); err != nil {
		return roleswire.RoleRecord{}, err
	}
	out, err := roleRecord(ctx, g, *node)
	if err == nil {
		state, availability := s.host.LiveSessionState(ctx, machine, session)
		out.RuntimeState = roleswire.RuntimeStarting
		if availability == roleswire.SessionLive && state != "" {
			out.RuntimeState = state
		}
	}
	return out, err
}

// syncBindingResidency reconciles the selected binding and clears any stale ones left by interrupted cleanup.
func (s *Service) syncBindingResidency(ctx context.Context, g GraphReader, role nodegraphwire.NodeID, resident bool) error {
	links, err := linksFrom(ctx, g, role, roleswire.ConnRoleBindsSession)
	if err != nil {
		return err
	}
	current := newestLink(links)
	for _, link := range links {
		if err := s.syncSessionResidency(ctx, link.Dst, resident && link.Dst == current); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) syncSessionResidency(ctx context.Context, session nodegraphwire.NodeID, resident bool) error {
	return s.host.SyncRoleSessionResidency(ctx, string(session.Scope), string(session.Entity), resident)
}

// setBinding writes the replacement before pruning old links. An interrupted prune can be retried on the next open.
func (s *Service) setBinding(ctx context.Context, g GraphPort, role, session nodegraphwire.NodeID, resident bool) error {
	links, err := linksFrom(ctx, g, role, roleswire.ConnRoleBindsSession)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(links, func(link nodegraphwire.Connection) bool { return link.Dst == session }) {
		if _, err := g.PutConnection(ctx, nodegraphwire.Connection{
			Src: role, Dst: session, Kind: roleswire.ConnRoleBindsSession, Source: nodegraphwire.SourceRuntime,
		}); err != nil {
			return err
		}
	}
	if err := s.syncSessionResidency(ctx, session, resident); err != nil {
		return err
	}
	for _, link := range links {
		if link.Dst != session {
			if err := s.syncSessionResidency(ctx, link.Dst, false); err != nil {
				return err
			}
			if err := g.DeleteConnection(ctx, link.ID); err != nil {
				return err
			}
		}
	}
	return nil
}
