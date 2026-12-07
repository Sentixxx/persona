package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/roleshost"
	"github.com/nwverse/persona/server/internal/roleswire"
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
	p := StartParams{Untitled: true}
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
	session, err := h.s.Start(ctx, p)
	if err == nil && session.SessionID == "" {
		err = fmt.Errorf("the node returned no session for role %q", spec.Slug)
	}
	return session.MachineID, session.SessionID, err
}

func (h rolesHost) SendRoleMessage(ctx context.Context, machine, session, text string) error {
	if err := h.s.conversationAvailable(ctx, machine, session); err != nil {
		return err
	}
	return h.s.sendToSession(ctx, machine, session, prompts.ProtectUserMessage(text))
}

func (h rolesHost) LiveSessionState(ctx context.Context, machine, session string) (string, bool) {
	row, found := h.s.sessionTreeLiveSession(ctx, machine, session)
	if !found || row.IsDeleted() || row.Archived || row.Status == proto.StatusOffline {
		return "", false
	}
	return row.State, true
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
