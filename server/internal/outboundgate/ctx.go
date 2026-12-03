package outboundgate

import "context"

type callerKey struct{}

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
