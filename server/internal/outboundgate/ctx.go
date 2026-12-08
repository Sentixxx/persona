package outboundgate

import (
	"context"

	"github.com/nwverse/persona/server/internal/nodegraphwire"
)

type callerKey struct{}
type authorityKey struct{}

// WithCaller is ctx for work done on behalf of the Agent session c: the code that knows which session a tool call came
// from (the session of an MCP call, a channel's bound session) sets it, and every outbound seam below reads it
// with CallerOf. Tool arguments do not choose the caller.
func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// CallerOf is the Agent session ctx's work is done for (WithCaller); the zero Caller when none was set.
func CallerOf(ctx context.Context) Caller {
	c, _ := ctx.Value(callerKey{}).(Caller)
	return c
}

// WithAuthority carries the delegation bounds for an outbound write in ctx.
// A zero Authority preserves any authority already attached to ctx so callers cannot clear inherited restrictions.
func WithAuthority(ctx context.Context, auth nodegraphwire.Authority) context.Context {
	if !hasAuthority(auth) {
		return ctx
	}
	return context.WithValue(ctx, authorityKey{}, auth)
}

// AuthorityOf returns ctx's authority when it carries any delegation bounds.
func AuthorityOf(ctx context.Context) (nodegraphwire.Authority, bool) {
	auth, _ := ctx.Value(authorityKey{}).(nodegraphwire.Authority)
	return auth, hasAuthority(auth)
}

func hasAuthority(auth nodegraphwire.Authority) bool {
	return !auth.Principal.IsZero() || !auth.Target.IsZero() || auth.Action != "" ||
		len(auth.Chain) > 0 || len(auth.Perms) > 0 || !auth.ExpiresAt.IsZero()
}
