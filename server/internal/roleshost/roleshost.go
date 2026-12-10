// Package roleshost defines the optional roles module's interfaces with the core.
//
//persona:layer application
package roleshost

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/roleswire"
)

// ModuleID is the id used by the runtime module switch.
const ModuleID = "roles"

// GraphReader reads nodes and connections from the shared graph.
type GraphReader = interface {
	GetNode(ctx context.Context, id nodegraphwire.NodeID) (*nodegraphwire.Node, error)
	ListNodes(ctx context.Context, filter nodegraphwire.NodeFilter) ([]nodegraphwire.Node, error)
	ListConnections(ctx context.Context, filter nodegraphwire.ConnFilter) ([]nodegraphwire.Connection, error)
}

// GraphWriter mutates nodes and connections in the shared graph.
type GraphWriter = interface {
	UpsertNode(ctx context.Context, node nodegraphwire.Node) (nodegraphwire.Node, error)
	DeleteNode(ctx context.Context, id nodegraphwire.NodeID) error
	PutConnection(ctx context.Context, conn nodegraphwire.Connection) (nodegraphwire.Connection, error)
	DeleteConnection(ctx context.Context, id nodegraphwire.ConnectionID) error
}

// GraphPort is the module's access to the shared graph.
type GraphPort = interface {
	GraphReader
	GraphWriter
}

// GraphConstraint validates connection writes for the kinds it names.
type GraphConstraint = interface {
	Kinds() []nodegraphwire.ConnectionKind
	ValidatePut(ctx context.Context, g GraphReader, next nodegraphwire.Connection) error
	ValidateDelete(ctx context.Context, g GraphReader, prev nodegraphwire.Connection) error
}

// GraphSubscriber receives committed graph events.
type GraphSubscriber = interface {
	Name() string
	OnEvent(ctx context.Context, ev nodegraphwire.Event)
}

// NodeDecorator supplies a keyed, JSON-serializable annotation for a node.
type NodeDecorator = interface {
	Key() string
	Decorate(ctx context.Context, g GraphReader, node nodegraphwire.Node) (any, bool)
}

// NodeCandidateFilter is optionally implemented by a NodeDecorator that can tell, with one read, which of many nodes it
// may decorate. Decorate is then called only for the returned nodes, so a node left out must never be decorated.
type NodeCandidateFilter = interface {
	DecorateCandidates(ctx context.Context, g GraphReader, ids []nodegraphwire.NodeID) (map[nodegraphwire.NodeID]bool, error)
}

// Host is what the roles module asks of the core.
type Host interface {
	Graph() GraphPort
	Full(r *http.Request) bool
	StartRoleConversation(ctx context.Context, spec roleswire.RoleSpec) (machineID, sessionID string, err error)
	SendRoleMessage(ctx context.Context, machineID, sessionID, text string) error
	LiveSessionState(ctx context.Context, machineID, sessionID string) (roleswire.RuntimeState, roleswire.SessionAvailability)
	UpdateRoleSessionPolicy(ctx context.Context, machineID, sessionID string, spec roleswire.RoleSpec, resident bool) (undo func(context.Context) error, err error)
	SyncRoleSessionResidency(ctx context.Context, machineID, sessionID string, resident bool) error
	RulebooksForRole(ctx context.Context, roleSlugs []string, project string) (string, error)
}

// Layer is what the core asks of the roles module.
type Layer interface {
	Routes(handle func(pattern string, fn http.HandlerFunc))
	ScopeClient() roleswire.ScopeClient
	// ContextSection returns a complete <role-context> section for a bound conversation.
	ContextSection(ctx context.Context, machineID, sessionID string) (string, bool)
	Constraints() []GraphConstraint
	Subscribers() []GraphSubscriber
	Decorators() []NodeDecorator
}

var port = moduleswitch.NewPort[func(Host) Layer]("roleshost")

// Provide registers the module's layer constructor during process initialization.
func Provide(id string, build func(Host) Layer) { port.Provide(id, build) }

// InBuild reports whether the roles provider was linked into the binary.
func InBuild() bool { return port.On(moduleswitch.Set{}) }

// New constructs the layer for h when the module is linked and enabled.
func New(h Host, off []string) Layer {
	build, ok := port.Get(moduleswitch.Off(off...))
	if !ok {
		return nil
	}
	return build(h)
}
