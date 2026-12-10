package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/roleshost"
	"github.com/nwverse/persona/server/internal/roleswire"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func (s *Service) loadRoles(graph *nodegraph.StoreAdapter, off []string) {
	s.roles = roleshost.New(rolesHost{s: s, graph: rolesGraph{GraphReader: graph, writer: graph}}, off)
	if s.roles == nil {
		return
	}
	s.roles.Routes(s.handle)
	for i, constraint := range s.roles.Constraints() {
		graph.RegisterConstraint(rolesConstraint{
			GraphConstraint: constraint,
			name:            fmt.Sprintf("%s:%d", roleshost.ModuleID, i),
		})
	}
	for _, subscriber := range s.roles.Subscribers() {
		graph.RegisterSubscriber(rolesSubscriber{subscriber})
	}
	for _, decorator := range s.roles.Decorators() {
		graph.RegisterDecorator(rolesDecorator{NodeDecorator: decorator, graph: graph})
	}
}

func (s *Service) rolesOn() bool { return s.roles != nil }

// RolesScopeClient exposes the optional roles integration for scope owners.
func (s *Service) RolesScopeClient() roleswire.ScopeClient {
	if s.roles == nil {
		return nil
	}
	return s.roles.ScopeClient()
}

func (s *Service) withRoleContext(ctx context.Context, machine, session, snapshot string) string {
	if s.roles == nil {
		return snapshot
	}
	section, ok := s.roles.ContextSection(ctx, machine, session)
	if !ok || strings.TrimSpace(section) == "" {
		return snapshot
	}
	return appendSnapshotSection(snapshot, prompts.ContextBody(section))
}

type rolesHost struct {
	s     *Service
	graph rolesGraph
}

var _ roleshost.Host = rolesHost{}

func (h rolesHost) Graph() roleshost.GraphPort { return h.graph }
func (h rolesHost) Full(r *http.Request) bool  { return fullRole(r) }

func (h rolesHost) StartRoleConversation(ctx context.Context, spec roleswire.RoleSpec) (string, string, error) {
	if err := roleswire.ValidateRoleWorkspace(spec); err != nil {
		return "", "", err
	}
	p := StartParams{Untitled: true, NewSessionID: newGuestSessionID(), PermissionMode: proto.ModePlan}
	if launch := spec.LaunchSettings; launch != nil {
		p.MachineID, p.Cwd = string(launch.MachineID), launch.Cwd
		p.Launcher, p.Model, p.Effort = launch.Launcher, launch.Model, launch.Effort
		p.RequireLauncher = launch.Launcher != ""
		if launch.PoolID != "" {
			if p.MachineID == "" {
				p.MachineID = h.s.leaderPoolMachine(ctx, *launch)
			}
			machine := cmp.Or(p.MachineID, h.s.settings(ctx).MachineID)
			resolved, _, err := h.s.leaderStartParams(ctx, *launch, machine, p.Cwd, nil)
			if err != nil {
				return "", "", err
			}
			p.MachineID, p.Launcher = resolved.MachineID, resolved.Launcher
			p.Model, p.Effort, p.ServiceTier = resolved.Model, resolved.Effort, resolved.ServiceTier
			p.RequireLauncher = resolved.RequireLauncher
		}
	}
	// Store the launch under the same machine identity used by the outbound gate.
	p.MachineID = h.s.canonical(cmp.Or(p.MachineID, h.s.settings(ctx).MachineID))
	session, err := h.s.Start(context.WithValue(ctx, roleStartKey{}, spec), p)
	return session.MachineID, session.SessionID, err
}

func (h rolesHost) SendRoleMessage(ctx context.Context, machine, session, text string) error {
	if err := h.s.conversationAvailable(ctx, machine, session); err != nil {
		return err
	}
	return h.s.sendToSession(ctx, machine, session, prompts.ProtectUserMessage(text))
}

// roleStartKey carries an internal launch policy to the boundary where the launcher and directory are final.
type roleStartKey struct{}

func (s *Service) registerRoleStart(ctx context.Context, machine, launcher, cwd, session string, spec roleswire.RoleSpec) error {
	// Claude's headless start uses the manager's ID, so the policy exists before the process can discover tools.
	if s.launcherAgent(withUnhidden(ctx, launcher), machine, launcher) != "claude" ||
		!s.startPermissionModeSupported(ctx, machine, launcher, proto.ModePlan) {
		return fmt.Errorf("launcher %q cannot start role %q with verified read-only permissions", launcher, spec.Slug)
	}
	policy := roleSessionPolicy(spec)
	_, err := s.hierarchy().Store().SessionTreeCreateRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: machine, SessionID: session, Title: spec.Name, Policy: &policy,
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: cwd},
	}, spec.Residency == roleswire.RoleResidencyResident)
	if err != nil {
		return fmt.Errorf("register session policy for role %q: %w", spec.Slug, err)
	}
	return nil
}

func roleSessionPolicy(spec roleswire.RoleSpec) proto.SessionTreePolicy {
	// Role conversations launch in plan mode. Their tree policy also caps descendants at read-only.
	policy := proto.SessionTreePolicy{
		AllowOutbound: spec.Capabilities.AllowOutbound, MaxActiveChildren: spec.Capabilities.MaxActiveChildren,
	}
	if ceiling := spec.PolicyCeiling; ceiling != nil {
		policy.AllowOutbound = policy.AllowOutbound && ceiling.AllowOutbound
		policy.MaxDepth, policy.MaxTreeActive = ceiling.MaxDepth, ceiling.MaxTreeActive
		if ceiling.MaxActiveChildren != 0 {
			if policy.MaxActiveChildren == 0 {
				policy.MaxActiveChildren = ceiling.MaxActiveChildren
			} else {
				policy.MaxActiveChildren = min(policy.MaxActiveChildren, ceiling.MaxActiveChildren)
			}
		}
	}
	if !spec.Capabilities.CanSpawn && policy.MaxTreeActive >= 0 && policy.MaxTreeActive <= sessiontree.HardMaxTreeActive {
		// The active root occupies the sole slot, so the tree cannot admit a child.
		policy.MaxTreeActive = 1
	}
	return policy
}

func (h rolesHost) LiveSessionState(ctx context.Context, machine, session string) (roleswire.RuntimeState, roleswire.SessionAvailability) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if device, ok := h.s.device(ctx, machine); !ok || !device.Reachable {
		return roleswire.RuntimeOffline, roleswire.SessionUnavailable
	}
	if _, deleted, err := h.s.deletedConversation(ctx, machine, session); err != nil {
		return "", roleswire.SessionUnavailable
	} else if deleted {
		return "", roleswire.SessionGone
	}
	treeNode, err := h.s.hierarchy().Store().SessionTreeGet(ctx, machine, session)
	if err != nil {
		return "", roleswire.SessionUnavailable
	}
	if treeNode != nil && (treeNode.Hibernating || treeNode.Hibernated || treeNode.HandoverPending || treeNode.SuccessorRef != "") {
		return roleswire.RuntimeHibernated, roleswire.SessionUnavailable
	}
	// A failed inventory request and a successful lookup that finds no row have different meanings.
	var res struct {
		Session proto.Session `json:"session"`
		OK      bool          `json:"ok"`
	}
	params := map[string]string{"session_id": session}
	if err := h.s.call(ctx, machine, DeviceSessionGet, params, &res); err != nil {
		return "", roleswire.SessionUnavailable
	}
	if res.OK {
		row := res.Session
		switch {
		case row.IsDeleted():
			return "", roleswire.SessionGone
		case row.Archived || row.State == proto.StateOffline || row.Status == proto.StatusOffline ||
			row.Status == proto.StatusInterrupted || sessiontree.StoppedAgent(row):
			return roleswire.RuntimeOffline, roleswire.SessionUnavailable
		default:
			return roleswire.RuntimeState(row.State), roleswire.SessionLive
		}
	}
	if err := h.s.call(ctx, machine, "session.info", params, nil); sessionConfirmedMissing(err) {
		return "", roleswire.SessionGone
	}
	return "", roleswire.SessionUnavailable
}

func (h rolesHost) SyncRoleSessionResidency(ctx context.Context, machine, session string, resident bool) error {
	tree := h.s.hierarchy()
	return tree.WithLifecycle(func() error {
		st := tree.Store()
		node, err := st.SessionTreeGet(ctx, machine, session)
		if err != nil {
			return err
		}
		if node == nil && resident {
			// Older role bindings may predate session-tree registration. Keep their identity and register residency.
			registered, err := st.SessionTreeCreateRoot(ctx, proto.SessionTreeRootRequest{
				MachineID: machine, SessionID: session, Policy: &proto.SessionTreePolicy{MaxTreeActive: 1},
				Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO},
			}, true)
			if err != nil {
				return err
			}
			node = &registered
			tree.BroadcastChanged(ctx)
		}
		if node == nil || node.Resident == resident {
			return nil
		}
		_, err = st.SessionTreeUpdatePolicy(ctx, sessiontree.KeyOf(*node), nil, resident, node.UpdatedAt)
		if err == nil {
			tree.BroadcastChanged(ctx)
		}
		return err
	})
}

func (h rolesHost) UpdateRoleSessionPolicy(ctx context.Context, machine, session string, spec roleswire.RoleSpec, resident bool) (func(context.Context) error, error) {
	tree := h.s.hierarchy()
	var undo func(context.Context) error
	err := tree.WithLifecycle(func() error {
		st := tree.Store()
		node, err := st.SessionTreeGet(ctx, machine, session)
		if err != nil {
			return err
		}
		if node == nil {
			return fmt.Errorf("the bound session %s/%s has no registered session tree policy", machine, session)
		}
		key := sessiontree.KeyOf(*node)
		policy := roleSessionPolicy(spec)
		updated, err := st.SessionTreeUpdatePolicy(ctx, key, &policy, resident, node.UpdatedAt)
		if err != nil {
			return err
		}
		if updated.Policy == node.Policy && updated.Resident == node.Resident {
			return nil
		}
		tree.BroadcastChanged(ctx)
		undo = func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			return tree.WithLifecycle(func() error {
				_, err := st.SessionTreeUpdatePolicy(ctx, key, &node.Policy, node.Resident, updated.UpdatedAt)
				if err == nil {
					tree.BroadcastChanged(ctx)
				}
				return err
			})
		}
		return nil
	})
	return undo, err
}

func (h rolesHost) RulebooksForRole(ctx context.Context, roleSlugs []string, project string) (string, error) {
	return h.s.rulebooksForRole(ctx, roleSlugs, project)
}

type rolesGraph struct {
	roleshost.GraphReader
	writer nodegraph.Writer
}

func (g rolesGraph) UpsertNode(ctx context.Context, node nodegraphwire.Node) (nodegraphwire.Node, error) {
	return g.writer.UpsertNode(ctx, node)
}

func (g rolesGraph) DeleteNode(context.Context, nodegraphwire.NodeID) error {
	// The graph has no node removal operation.
	return nodegraph.ErrUnsupported
}

func (g rolesGraph) PutConnection(ctx context.Context, conn nodegraphwire.Connection) (nodegraphwire.Connection, error) {
	return g.writer.PutConnection(ctx, conn)
}

func (g rolesGraph) DeleteConnection(ctx context.Context, id nodegraphwire.ConnectionID) error {
	return g.writer.RemoveConnection(ctx, id)
}

type rolesConstraint struct {
	roleshost.GraphConstraint
	name string
}

// Name keeps the graph from deduplicating different constraints by adapter type.
func (c rolesConstraint) Name() string { return c.name }

func (c rolesConstraint) ValidatePut(ctx context.Context, g nodegraph.Reader, next nodegraphwire.Connection) error {
	return c.GraphConstraint.ValidatePut(ctx, g, next)
}

func (c rolesConstraint) ValidateRemove(ctx context.Context, g nodegraph.Reader, prev nodegraphwire.Connection) error {
	return c.ValidateDelete(ctx, g, prev)
}

type rolesSubscriber struct{ roleshost.GraphSubscriber }

func (s rolesSubscriber) OnGraphEvent(ctx context.Context, ev nodegraphwire.Event) {
	s.OnEvent(ctx, ev)
}

type rolesDecorator struct {
	roleshost.NodeDecorator
	graph roleshost.GraphReader
}

func (d rolesDecorator) DecorateNodes(ctx context.Context, ids []nodegraphwire.NodeID) (map[nodegraphwire.NodeID]json.RawMessage, error) {
	out := make(map[nodegraphwire.NodeID]json.RawMessage)
	// A projection decorates thousands of nodes at once; read only the ones the decorator can annotate.
	if filter, ok := d.NodeDecorator.(roleshost.NodeCandidateFilter); ok && len(ids) > 1 {
		// On a failed read keep the per-node path, which only omits the annotations it cannot resolve.
		if candidates, err := filter.DecorateCandidates(ctx, d.graph, ids); err == nil {
			ids = slices.DeleteFunc(slices.Clone(ids), func(id nodegraphwire.NodeID) bool { return !candidates[id] })
		}
	}
	for _, id := range ids {
		node, err := d.graph.GetNode(ctx, id)
		if err != nil {
			return nil, err
		}
		if node == nil {
			continue
		}
		if value, ok := d.Decorate(ctx, d.graph, *node); ok {
			payload, err := json.Marshal(value)
			if err != nil {
				return nil, err
			}
			out[id] = payload
		}
	}
	return out, nil
}
