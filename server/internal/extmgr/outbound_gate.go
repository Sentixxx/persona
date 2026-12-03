package extmgr

import (
	"context"

	"github.com/nwverse/persona/server/internal/outboundgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// sessionTreeReader is the read of the session tree the outbound gate needs; the shared database has it.
type sessionTreeReader interface {
	SessionTreeGet(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error)
	SessionTreeGetByHandle(ctx context.Context, machine, handle string) (*proto.SessionTreeNode, error)
}

// outboundGate is the outbound gate (docs/server/architecture.md "Outbound gate") as this manager runs it: the session
// tree from the shared database and the active outbound secret inventory.
func (h *Manager) outboundGate() outboundgate.Gate {
	if st, ok := h.store.(sessionTreeReader); ok && st != nil {
		lookup := func(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
			n, err := st.SessionTreeGet(ctx, machine, session)
			if err != nil || n != nil || !sessiontree.IsProjectSessionID(session) || machine == "assistant" {
				return n, err
			}
			return st.SessionTreeGet(ctx, "assistant", session)
		}
		return outboundgate.NewGate(lookup, h.KnownOutboundSecrets).WithResumeLookup(st.SessionTreeGetByHandle)
	}
	return outboundgate.NewGate(nil, h.KnownOutboundSecrets)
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
