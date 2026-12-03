package connector

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/outboundgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// SetOutbound sets the outbound gate every AI-initiated connector write passes before the write gate's rules
// (docs/server/architecture.md "Outbound gate"): the calling session's session-tree policy and a secret scan of the
// arguments. The zero Gate (the default) scans for well-known secrets only.
func (r *Registry) SetOutbound(g outboundgate.Gate) {
	r.mu.Lock()
	r.outbound = g
	r.mu.Unlock()
}

// outboundCheck is the outbound gate's refusal of the action name of c with args, nil when it may go on to the write
// gate. The caller is the session ctx says the call is made for (outboundgate.WithCaller); the arguments are the
// model's, so they are always scanned.
func (r *Registry) outboundCheck(ctx context.Context, c Connector, name string, args json.RawMessage) *proto.ToolResult {
	r.mu.RLock()
	g := r.outbound
	r.mu.RUnlock()
	err := g.CheckAgentWrite(ctx, outboundgate.CallerOf(ctx), c.Name()+" · "+name, string(args))
	d, ok := outboundgate.AsDenial(err)
	if !ok {
		return nil
	}
	res := proto.ErrorResult(proto.ToolErrorDeclined, d.Text(i18n.From(ctx)), 0)
	return &res
}
