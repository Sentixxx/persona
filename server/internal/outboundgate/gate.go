package outboundgate

import (
	"context"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Gate is the outbound gate as a service holds it: how to read the session tree, and the values the hub holds as
// secrets. The zero Gate checks payloads for well-known secrets only and lets every caller's policy through.
type Gate struct {
	lookup       Lookup          // reads the session tree by tree ID; nil: no tree
	lookupResume Lookup          // fallback for a caller whose runtime ID differs from its tree ID
	known        func() []string // the hub's secret values at the moment of the check; nil: none
}

// NewGate is the gate over lookup (nil: no session tree) that also refuses the values known returns (nil: none).
func NewGate(lookup Lookup, known func() []string) Gate {
	return Gate{lookup: lookup, known: known}
}

// WithResumeLookup adds a read-only fallback for the calling session. Parent links still use tree IDs.
func (g Gate) WithResumeLookup(lookup Lookup) Gate {
	g.lookupResume = lookup
	return g
}

// CheckAgentWrite is nil when the write named action, which sends payload an Agent or the model wrote, may go on for
// caller (the zero Caller when no session is known); else a *Denial (errors.Is ErrDenied). The policy is checked first:
// a session that may not write outward is told so before anything about its payload.
func (g Gate) CheckAgentWrite(ctx context.Context, caller Caller, action, payload string) error {
	if err := g.CheckPolicy(ctx, caller, action); err != nil {
		return err
	}
	if payload == "" {
		return nil
	}
	var known []string
	if g.known != nil {
		known = g.known()
	}
	if kind, found := ScanSecrets(payload, known); found {
		return &Denial{reason: reasonSecret, secret: kind, action: action}
	}
	return nil
}

// CheckPolicy is CheckAgentWrite without the payload scan: for a write whose content the user wrote themselves, or
// which carries none.
func (g Gate) CheckPolicy(ctx context.Context, caller Caller, action string) error {
	if !caller.Known() {
		return nil
	}
	v, err := g.effective(ctx, caller)
	if err != nil {
		if d, ok := AsDenial(err); ok {
			d.action = action
		}
		return err
	}
	if !v.allowed {
		return &Denial{reason: reasonPolicy, blocker: v.blocker, action: action}
	}
	return nil
}

// Text is the refusal as the Agent is told it, in l ("" is the hub's default). It names the action, the reason and
// what the Agent can do; it never quotes the payload.
func (d *Denial) Text(l i18n.Lang) string {
	action := d.action
	if action == "" {
		action = i18n.T(l, "outbound-gate.this_write")
	}
	switch d.reason {
	case reasonPolicy:
		return i18n.T(l, "outbound-gate.denied_policy", i18n.Args{"action": action, "machine": d.blocker.machine, "session": d.blocker.session})
	case reasonSecret:
		return i18n.T(l, "outbound-gate.denied_secret", i18n.Args{"action": action, "kind": i18n.T(l, "outbound-gate.kind_"+d.secret.name)})
	default:
		return i18n.T(l, "outbound-gate.denied_unverified", i18n.Args{"action": action})
	}
}
