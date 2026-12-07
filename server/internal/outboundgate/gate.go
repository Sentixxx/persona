package outboundgate

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// GraphEvaluator evaluates L0 graph authorization queries (structurally satisfied by nodegraph.Port / nodegraph.Reader).
type GraphEvaluator interface {
	Can(ctx context.Context, src, dst nodegraphwire.NodeID, action nodegraphwire.Action) (nodegraphwire.Decision, error)
}

// Gate is the outbound gate as a service holds it: how to read the session tree, and the values the hub holds as
// secrets. The zero Gate checks payloads for well-known secrets only and lets every caller's policy through.
type Gate struct {
	lookup       Lookup          // reads the session tree by tree ID; nil: no tree
	lookupResume Lookup          // fallback for a caller whose runtime ID differs from its tree ID
	eval         GraphEvaluator  // unified L0 graph evaluator (ActionOutboundWrite)
	known        func() []string // the hub's secret values at the moment of the check; nil: none
}

// NewGraphGate builds a Gate backed by an L0 nodegraph.Reader/Port evaluator for ActionOutboundWrite.
func NewGraphGate(eval GraphEvaluator, known func() []string) Gate {
	return Gate{eval: eval, known: known}
}

// NewProjectFallbackLookup wraps lookup so a project session ID not found under the caller's
// runtime machine falls back to the synthetic "assistant" machine where project nodes are rooted.
// A nil lookup returns nil.
func NewProjectFallbackLookup(lookup Lookup) Lookup {
	if lookup == nil {
		return nil
	}
	return func(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
		n, err := lookup(ctx, machine, session)
		if err != nil || n != nil || !sessiontree.IsProjectSessionID(session) || machine == "assistant" {
			return n, err
		}
		return lookup(ctx, "assistant", session)
	}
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

// CheckAgentWriteWithAuthority checks auth's delegation bounds before scanning the Agent's payload for secrets.
// A zero auth keeps any authority already carried by ctx.
func (g Gate) CheckAgentWriteWithAuthority(ctx context.Context, caller Caller, auth nodegraphwire.Authority, action, payload string) error {
	if hasAuthority(auth) {
		ctx = WithAuthority(ctx, auth)
	}
	return g.CheckAgentWrite(ctx, caller, action, payload)
}

// CheckAuthority checks auth for an outbound write, using ctx's caller when known and otherwise its session
// principal. A zero auth keeps any authority already carried by ctx and otherwise uses the legacy policy check.
func (g Gate) CheckAuthority(ctx context.Context, auth nodegraphwire.Authority, action string) error {
	if hasAuthority(auth) {
		ctx = WithAuthority(ctx, auth)
	} else {
		auth, _ = AuthorityOf(ctx)
	}
	caller := CallerOf(ctx)
	if !caller.Known() {
		caller = sessionCaller(auth.Principal)
	}
	return g.CheckPolicy(ctx, caller, action)
}

// CheckPolicy is CheckAgentWrite without the payload scan: for a write whose content the user wrote themselves, or
// which carries none.
func (g Gate) CheckPolicy(ctx context.Context, caller Caller, action string) error {
	if auth, ok := AuthorityOf(ctx); ok {
		if !caller.Known() {
			caller = sessionCaller(auth.Principal)
		}
		if verifier, ok := g.authorityVerifier(); ok {
			return g.checkAuthority(ctx, verifier, caller, auth, action)
		}
		if err := g.checkAuthorityWithoutVerifier(caller, auth, action); err != nil {
			return err
		}
	}
	if !caller.Known() {
		return nil
	}
	if g.eval != nil {
		dec, err := g.eval.Can(ctx, nodegraphwire.SessionNodeID(caller.Machine(), caller.Session()), nodegraphwire.ExternalNodeID(), nodegraphwire.ActionOutboundWrite)
		if err != nil {
			return &Denial{reason: reasonUnverified, blocker: caller, action: action}
		}
		if !dec.Allowed {
			d := decisionDenial(dec, caller, action)
			if dec.Code == "unverified" || dec.Reason == "unverified" {
				d.reason = reasonUnverified
			}
			return d
		}
		if dec.Authority != nil && hasAuthority(*dec.Authority) {
			if verifier, ok := g.authorityVerifier(); ok {
				return g.checkAuthority(ctx, verifier, caller, *dec.Authority, action)
			}
			return g.checkAuthorityWithoutVerifier(caller, *dec.Authority, action)
		}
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

func (g Gate) checkAuthorityWithoutVerifier(caller Caller, auth nodegraphwire.Authority, action string) error {
	if err := g.checkAuthorityBounds(caller, auth, action); err != nil {
		return err
	}
	if !auth.ExpiresAt.IsZero() {
		if provider, ok := g.eval.(nodegraph.ClockProvider); ok {
			if clk := provider.Clock(); clk != nil {
				if !clk.Now().Stamp().Before(instant.At(auth.ExpiresAt)) {
					return &Denial{reason: reasonExpired, blocker: caller, action: action, code: "expired", detail: "authority expired"}
				}
			} else {
				return &Denial{reason: reasonUnverified, blocker: caller, action: action, code: "unverified", detail: "authority expiry cannot be verified without a graph clock"}
			}
		} else {
			return &Denial{reason: reasonUnverified, blocker: caller, action: action, code: "unverified", detail: "authority expiry cannot be verified without a graph verifier"}
		}
	}
	if len(auth.Chain) > 0 {
		return &Denial{reason: reasonUnverified, blocker: caller, action: action, code: "unverified", detail: "authority chain cannot be verified without a graph verifier"}
	}
	if !caller.Known() {
		return &Denial{reason: reasonUnverified, blocker: caller, action: action, code: "unverified", detail: "authority principal could not be verified"}
	}
	return nil
}

// authorityVerifier uses the full kernel when available, while supporting evaluators that expose verification
// without implementing the other kernel operations.
func (g Gate) authorityVerifier() (nodegraph.AuthorityVerifier, bool) {
	if port, ok := g.eval.(nodegraph.Port); ok {
		if kernel, ok := nodegraph.AsKernel(port); ok {
			return kernel, true
		}
	}
	verifier, ok := g.eval.(nodegraph.AuthorityVerifier)
	return verifier, ok
}

func sessionCaller(id nodegraphwire.NodeID) Caller {
	if id.Kind != nodegraphwire.KindSession {
		return Caller{}
	}
	return NewCaller(string(id.Scope), string(id.Entity))
}

func decisionDenial(dec nodegraphwire.Decision, caller Caller, action string) *Denial {
	if dec.Blocker != nil {
		if b := sessionCaller(*dec.Blocker); b.Known() {
			caller = b
		}
	}
	return &Denial{reason: reasonPolicy, blocker: caller, action: action, code: dec.Code, detail: dec.Reason}
}

func (g Gate) checkAuthorityBounds(caller Caller, auth nodegraphwire.Authority, action string) error {
	if auth.Action != "" && auth.Action != nodegraphwire.ActionOutboundWrite {
		return &Denial{reason: reasonPolicy, blocker: caller, action: action, code: "action_mismatch", detail: "authority does not allow outbound writes"}
	}
	if !auth.Target.IsZero() && auth.Target != nodegraphwire.ExternalNodeID() {
		return &Denial{reason: reasonPolicy, blocker: caller, action: action, code: "target_mismatch", detail: "authority does not authorize external outbound writes"}
	}
	if len(auth.Perms) > 0 && !slices.Contains(auth.Perms, nodegraphwire.PermOutbound) {
		return &Denial{reason: reasonPolicy, blocker: caller, action: action, code: "missing_outbound_perm", detail: "authority lacks outbound permission"}
	}
	return nil
}

func (g Gate) checkAuthority(ctx context.Context, verifier nodegraph.AuthorityVerifier, caller Caller, auth nodegraphwire.Authority, action string) error {
	if err := g.checkAuthorityBounds(caller, auth, action); err != nil {
		return err
	}
	if auth.Action == "" {
		auth.Action = nodegraphwire.ActionOutboundWrite
	}
	if auth.Target.IsZero() {
		auth.Target = nodegraphwire.ExternalNodeID()
	}
	if auth.Principal.IsZero() && caller.Known() {
		auth.Principal = nodegraphwire.SessionNodeID(caller.Machine(), caller.Session())
	}
	dec, err := verifier.Verify(ctx, auth)
	if err != nil {
		d := decisionDenial(dec, caller, action)
		switch {
		case errors.Is(err, nodegraph.ErrExpired):
			d.reason, d.code, d.detail = reasonExpired, "expired", "authority expired"
		case errors.Is(err, nodegraph.ErrFenced):
			d.reason, d.code, d.detail = reasonFenced, "fenced", "authority epoch fenced"
		case errors.Is(err, nodegraph.ErrNotFound):
			d.reason, d.code, d.detail = reasonFenced, "revoked", "authority revoked"
		default:
			d.reason, d.code, d.detail = reasonUnverified, "unverified", "authority could not be verified"
		}
		return d
	}
	if !dec.Allowed {
		d := decisionDenial(dec, caller, action)
		code, detail := strings.ToLower(dec.Code), strings.ToLower(dec.Reason)
		switch {
		case strings.Contains(code, "expired") || strings.Contains(detail, "expired"):
			d.reason = reasonExpired
			if d.code == "" {
				d.code = "expired"
			}
		case strings.Contains(code, "fenced") || strings.Contains(detail, "fenced") ||
			strings.Contains(code, "revoked") || strings.Contains(detail, "revoked") ||
			strings.Contains(code, "epoch") || strings.Contains(detail, "epoch"):
			d.reason = reasonFenced
			if d.code == "" {
				d.code = "fenced"
				if strings.Contains(detail, "revoked") {
					d.code = "revoked"
				}
			}
		case strings.Contains(code, "unverified") || strings.Contains(detail, "unverified"):
			d.reason = reasonUnverified
			if d.code == "" {
				d.code = "unverified"
			}
		}
		if d.detail == "" {
			d.detail = d.code
		}
		return d
	}
	if !auth.ExpiresAt.IsZero() {
		if provider, ok := g.eval.(nodegraph.ClockProvider); ok {
			if clk := provider.Clock(); clk != nil && !clk.Now().Stamp().Before(instant.At(auth.ExpiresAt)) {
				d := decisionDenial(dec, caller, action)
				d.reason, d.code, d.detail = reasonExpired, "expired", "authority expired"
				return d
			}
		}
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
	case reasonExpired:
		return i18n.T(l, "outbound-gate.denied_unverified", i18n.Args{"action": action}) + " " + i18n.T(l, "hub-larksync.auth_expired")
	case reasonFenced:
		return i18n.T(l, "outbound-gate.denied_unverified", i18n.Args{"action": action}) + " " + i18n.T(l, "assistant-outbound.scope_changed")
	default:
		return i18n.T(l, "outbound-gate.denied_unverified", i18n.Args{"action": action})
	}
}
