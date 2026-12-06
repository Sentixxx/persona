package extmgr

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/outboundgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// sessionTreeReader is the read of the session tree the outbound gate needs; the shared database has it.
type sessionTreeReader interface {
	SessionTreeGet(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error)
	SessionTreeGetByHandle(ctx context.Context, machine, handle string) (*proto.SessionTreeNode, error)
}

type extmgrTreeBacking struct {
	st sessionTreeReader
}

func (b extmgrTreeBacking) GetSessionTreeNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	return b.st.SessionTreeGet(ctx, machine, session)
}

func (b extmgrTreeBacking) GetSessionTreeNodeByHandle(ctx context.Context, machine, handle string) (*proto.SessionTreeNode, error) {
	return b.st.SessionTreeGetByHandle(ctx, machine, handle)
}

func (extmgrTreeBacking) ListSessionTreeNodes(context.Context, int) ([]proto.SessionTreeNode, error) {
	return nil, nil
}
func (extmgrTreeBacking) UpsertSessionTreeNode(_ context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	return node, nil
}
func (extmgrTreeBacking) ReparentSessionTreeNode(context.Context, string, string, string, string) (proto.SessionTreeNode, error) {
	return proto.SessionTreeNode{}, nil
}
func (extmgrTreeBacking) GetProjectRoot(context.Context) (string, string, error) {
	return "", "", nil
}
func (extmgrTreeBacking) SetProjectRoot(context.Context, string, string) error { return nil }
func (extmgrTreeBacking) ListProjects(context.Context) ([]assistantwire.ProjectRecord, error) {
	return nil, nil
}
func (extmgrTreeBacking) ListProjectAssignments(context.Context) ([]assistantwire.ProjectAssignment, error) {
	return nil, nil
}
func (extmgrTreeBacking) ListLeaderIDs(context.Context) ([]string, error) { return nil, nil }
func (extmgrTreeBacking) ListReferenceEdges(context.Context, string, string) ([]nodegraphwire.Connection, error) {
	return nil, nil
}
func (extmgrTreeBacking) ListWorkLinks(context.Context) ([]nodegraphwire.Connection, error) {
	return nil, nil
}

// outboundGate is the outbound gate (docs/server/architecture.md "Outbound gate") as this manager runs it: the session
// tree from the shared database (via L0 nodegraph Can(ActionOutboundWrite)) and the active outbound secret inventory.
func (h *Manager) outboundGate() outboundgate.Gate {
	if d, ok := h.store.(*db.DB); ok && d != nil {
		eval := nodegraph.NewStoreAdapter(nodegraph.NewDBBackingWithIndex(
			func() nodegraph.TreeBacking { return d },
			nil,
			nil,
			func() nodegraph.GraphIndexBacking { return d.NodeGraph() },
		))
		return outboundgate.NewGraphGate(eval, h.KnownOutboundSecrets)
	}
	if st, ok := h.store.(sessionTreeReader); ok && st != nil {
		eval := nodegraph.NewStoreAdapter(extmgrTreeBacking{st: st})
		return outboundgate.NewGraphGate(eval, h.KnownOutboundSecrets)
	}
	return outboundgate.NewGraphGate(nil, h.KnownOutboundSecrets)
}

// KnownOutboundSecrets supplies the same active values to both outbound gates.
func (h *Manager) KnownOutboundSecrets() []string {
	var secrets []string
	if h.cfg != nil && h.cfg.Token != "" {
		secrets = append(secrets, h.cfg.Token)
	}
	if h.opts.OutboundSecrets != nil {
		secrets = append(secrets, h.opts.OutboundSecrets()...)
	}
	return secrets
}

// withCaller supplies the dispatch session when MCP did not supply a separate policy session.
func withCaller(ctx context.Context, by asker) context.Context {
	if outboundgate.CallerOf(ctx).Known() {
		return ctx
	}
	return outboundgate.WithCaller(ctx, outboundgate.NewCaller(by.machine, by.session))
}
