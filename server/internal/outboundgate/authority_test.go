package outboundgate

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/domainkit/clock"
	"github.com/nwverse/persona/server/internal/domainkit/clock/clocktest"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
)

// fakeKernel verifies the test's delegation edges against a clock the test controls. Unused operations explicitly
// refuse work so the gate cannot accidentally rely on them.
type fakeKernel struct {
	clk         clock.Clock
	edges       map[nodegraphwire.ConnectionID]nodegraphwire.Connection
	canDecision nodegraphwire.Decision
	canError    error
	canCalls    int
	verifyCalls int
	lastAuth    nodegraphwire.Authority
	verify      func(nodegraphwire.Authority) (nodegraphwire.Decision, error)
}

var _ nodegraph.Kernel = (*fakeKernel)(nil)

func (k *fakeKernel) Clock() clock.Clock { return k.clk }

func (k *fakeKernel) Can(context.Context, nodegraphwire.NodeID, nodegraphwire.NodeID, nodegraphwire.Action) (nodegraphwire.Decision, error) {
	k.canCalls++
	return k.canDecision, k.canError
}

func (k *fakeKernel) Verify(_ context.Context, auth nodegraphwire.Authority) (nodegraphwire.Decision, error) {
	k.verifyCalls++
	k.lastAuth = auth
	if k.verify != nil {
		return k.verify(auth)
	}
	now := k.clk.Now().Stamp()
	if !auth.ExpiresAt.IsZero() && !now.Before(instant.At(auth.ExpiresAt)) {
		return nodegraphwire.Decision{}, nodegraph.ErrExpired
	}
	src := auth.Principal
	for _, hop := range auth.Chain {
		edge, ok := k.edges[hop.Edge]
		if !ok {
			return nodegraphwire.Decision{}, nodegraph.ErrNotFound
		}
		if nodegraphwire.Epoch(edge.Epoch) != hop.Epoch {
			return nodegraphwire.Decision{}, nodegraph.ErrFenced
		}
		if !edge.ExpiresAt.IsZero() && !now.Before(instant.At(edge.ExpiresAt)) {
			return nodegraphwire.Decision{}, nodegraph.ErrExpired
		}
		if edge.Src != src || !slices.Contains(edge.Perms, nodegraphwire.PermOutbound) {
			return nodegraphwire.Decision{Code: "outbound_policy", Reason: "delegation does not allow outbound"}, nil
		}
		src = edge.Dst
	}
	if src != auth.Target {
		return nodegraphwire.Decision{Code: "outbound_policy", Reason: "delegation does not reach target"}, nil
	}
	return nodegraphwire.Decision{Allowed: true}, nil
}

func (*fakeKernel) GetNode(context.Context, nodegraphwire.NodeID) (*nodegraphwire.Node, error) {
	return nil, nodegraph.ErrUnsupported
}

func (*fakeKernel) ListNodes(context.Context, nodegraphwire.NodeFilter) ([]nodegraphwire.Node, error) {
	return nil, nodegraph.ErrUnsupported
}

func (*fakeKernel) ListConnections(context.Context, nodegraphwire.ConnFilter) ([]nodegraphwire.Connection, error) {
	return nil, nodegraph.ErrUnsupported
}

func (*fakeKernel) Decorate(context.Context, []nodegraphwire.NodeID) (map[nodegraphwire.NodeID][]nodegraphwire.NodeDecoration, error) {
	return nil, nodegraph.ErrUnsupported
}

func (*fakeKernel) UpsertNode(context.Context, nodegraphwire.Node) (nodegraphwire.Node, error) {
	return nodegraphwire.Node{}, nodegraph.ErrUnsupported
}

func (*fakeKernel) PutConnection(context.Context, nodegraphwire.Connection) (nodegraphwire.Connection, error) {
	return nodegraphwire.Connection{}, nodegraph.ErrUnsupported
}

func (*fakeKernel) RemoveConnection(context.Context, nodegraphwire.ConnectionID) error {
	return nodegraph.ErrUnsupported
}

func (*fakeKernel) RemoveConnections(context.Context, nodegraphwire.ConnFilter) error {
	return nodegraph.ErrUnsupported
}

func (*fakeKernel) Emit(context.Context, nodegraphwire.Event) {
	panic("fakeKernel: unexpected Emit")
}

func (*fakeKernel) Commit(context.Context, nodegraphwire.CommitRequest) (nodegraphwire.CommitReceipt, error) {
	return nodegraphwire.CommitReceipt{}, nodegraph.ErrUnsupported
}

func (*fakeKernel) ClaimDue(context.Context, []nodegraphwire.SignalKind, nodegraphwire.LeaseOwner, int, time.Duration) ([]nodegraphwire.Delivery, error) {
	return nil, nodegraph.ErrUnsupported
}

func (*fakeKernel) RetryAfter(context.Context, nodegraphwire.Claim, time.Duration, string) error {
	return nodegraph.ErrUnsupported
}

func (*fakeKernel) Discard(context.Context, nodegraphwire.Claim, nodegraphwire.SignalState, string) error {
	return nodegraph.ErrUnsupported
}

func (*fakeKernel) ListSignals(context.Context, nodegraphwire.SignalFilter) ([]nodegraphwire.Signal, error) {
	return nil, nodegraph.ErrUnsupported
}

// portOnlyGraph deliberately exposes only the legacy Port, even when the underlying graph is a Kernel.
type portOnlyGraph struct{ nodegraph.Port }

type verificationOnlyGraph struct {
	GraphEvaluator
	nodegraph.AuthorityVerifier
}

func authorityFixture() (*fakeKernel, *clocktest.Fake, Caller, nodegraphwire.Authority) {
	now := time.Unix(1_700_000_000, 0)
	clk := clocktest.NewFake(now)
	caller := NewCaller("box", "worker")
	principal := nodegraphwire.SessionNodeID(caller.Machine(), caller.Session())
	parent := nodegraphwire.SessionNodeID("box", "parent")
	external := nodegraphwire.ExternalNodeID()
	expires := now.Add(time.Minute)
	auth := nodegraphwire.Authority{
		Principal: principal, Target: external, Action: nodegraphwire.ActionOutboundWrite,
		Perms: []nodegraphwire.Perm{nodegraphwire.PermOutbound}, ExpiresAt: expires,
		Chain: []nodegraphwire.GrantHop{{Edge: "child-grant", Epoch: 1}, {Edge: "parent-grant", Epoch: 2}},
	}
	k := &fakeKernel{
		clk: clk,
		edges: map[nodegraphwire.ConnectionID]nodegraphwire.Connection{
			"child-grant":  {ID: "child-grant", Src: principal, Dst: parent, Epoch: 1, Perms: []nodegraphwire.Perm{nodegraphwire.PermOutbound}},
			"parent-grant": {ID: "parent-grant", Src: parent, Dst: external, Epoch: 2, Perms: []nodegraphwire.Perm{nodegraphwire.PermOutbound}},
		},
		canDecision: nodegraphwire.Decision{Code: "outbound_policy", Reason: "legacy policy denies"},
	}
	return k, clk, caller, auth
}

func requireAuthorityDenial(t *testing.T, err error) *Denial {
	t.Helper()
	d, ok := AsDenial(err)
	if !ok || !errors.Is(err, ErrDenied) {
		t.Fatalf("got %v, want a Denial matching ErrDenied", err)
	}
	if d.Code() == "" || d.Reason() == "" {
		t.Fatalf("denial has no code or reason: %+v", d)
	}
	return d
}

func TestAuthorityContext(t *testing.T) {
	ctx := WithCaller(t.Context(), NewCaller("box", "worker"))
	if _, ok := AuthorityOf(ctx); ok {
		t.Fatal("context without authority reports one")
	}
	now := time.Unix(1_700_000_000, 0)
	for name, auth := range map[string]nodegraphwire.Authority{
		"principal": {Principal: nodegraphwire.SessionNodeID("box", "worker")},
		"target":    {Target: nodegraphwire.ExternalNodeID()},
		"action":    {Action: nodegraphwire.ActionOutboundWrite},
		"chain":     {Chain: []nodegraphwire.GrantHop{{Edge: "grant"}}},
		"perms":     {Perms: []nodegraphwire.Perm{nodegraphwire.PermOutbound}},
		"expiry":    {ExpiresAt: now},
	} {
		t.Run(name, func(t *testing.T) {
			with := WithAuthority(ctx, auth)
			if got, ok := AuthorityOf(with); !ok || !reflect.DeepEqual(got, auth) {
				t.Fatalf("AuthorityOf = (%+v, %v), want %+v", got, ok, auth)
			}
			if CallerOf(with) != CallerOf(ctx) {
				t.Fatal("authority lost the caller")
			}
			if got, ok := AuthorityOf(WithAuthority(with, nodegraphwire.Authority{})); !ok || !reflect.DeepEqual(got, auth) {
				t.Fatalf("zero authority must preserve inherited authority, got (%+v, %v)", got, ok)
			}
		})
	}
	if _, ok := AuthorityOf(WithAuthority(ctx, nodegraphwire.Authority{Chain: []nodegraphwire.GrantHop{}, Perms: []nodegraphwire.Perm{}})); ok {
		t.Fatal("empty slices do not carry authority")
	}
}

func TestValidAuthorityAndSecrets(t *testing.T) {
	k, _, caller, auth := authorityFixture()
	known := "a-sensitive-test-value"
	g := NewGraphGate(k, func() []string { return []string{known} })
	ctx := WithAuthority(t.Context(), auth)
	if err := g.CheckPolicy(ctx, Caller{}, "post"); err != nil {
		t.Fatalf("authority without a separate caller: %v", err)
	}
	if err := g.CheckAuthority(t.Context(), auth, "post"); err != nil {
		t.Fatalf("explicit authority: %v", err)
	}
	for name, check := range map[string]func(string) error{
		"context": func(payload string) error { return g.CheckAgentWrite(ctx, caller, "post", payload) },
		"explicit": func(payload string) error {
			return g.CheckAgentWriteWithAuthority(t.Context(), caller, auth, "post", payload)
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := check("a normal message"); err != nil {
				t.Fatalf("valid write: %v", err)
			}
			for _, payload := range []string{"AKIAABCDEFGHIJKLMNOP", known} {
				d, ok := AsDenial(check(payload))
				if !ok {
					t.Fatalf("secret passed: %q", payload)
				}
				if _, secret := d.Secret(); !secret {
					t.Fatalf("expected secret denial, got %v", d)
				}
			}
		})
	}
	if k.canCalls != 0 || k.verifyCalls == 0 {
		t.Fatalf("authority must take priority: Can calls=%d, Verify calls=%d", k.canCalls, k.verifyCalls)
	}
}

func TestAuthorityExpiry(t *testing.T) {
	for _, expiry := range []string{"authority", "first hop", "last hop"} {
		t.Run(expiry, func(t *testing.T) {
			k, clk, caller, auth := authorityFixture()
			if expiry != "authority" {
				until := auth.ExpiresAt
				auth.ExpiresAt = time.Time{}
				edgeID := auth.Chain[0].Edge
				if expiry == "last hop" {
					edgeID = auth.Chain[1].Edge
				}
				edge := k.edges[edgeID]
				edge.ExpiresAt = until
				k.edges[edgeID] = edge
			}
			g := NewGraphGate(k, nil)
			ctx := WithAuthority(t.Context(), auth)
			if err := g.CheckPolicy(ctx, caller, "post"); err != nil {
				t.Fatalf("before expiry: %v", err)
			}
			clk.Advance(time.Minute)
			d := requireAuthorityDenial(t, g.CheckAgentWrite(ctx, caller, "post", "AKIAABCDEFGHIJKLMNOP"))
			if !d.Expired() || d.Fenced() || d.Code() != "expired" || !strings.Contains(d.Reason(), "expired") {
				t.Fatalf("expiry denial: %+v", d)
			}
			if k.canCalls != 0 {
				t.Fatal("expired authority fell back to Can")
			}
		})
	}
}

func TestAuthorityRevocationAndFencing(t *testing.T) {
	for _, code := range []string{"revoked", "fenced"} {
		t.Run(code, func(t *testing.T) {
			k, _, caller, auth := authorityFixture()
			g := NewGraphGate(k, nil)
			if err := g.CheckAuthority(t.Context(), auth, "post"); err != nil {
				t.Fatal(err)
			}
			if code == "revoked" {
				delete(k.edges, auth.Chain[1].Edge)
			} else {
				edge := k.edges[auth.Chain[1].Edge]
				edge.Epoch++
				k.edges[edge.ID] = edge
			}
			k.canDecision = nodegraphwire.Decision{Allowed: true}
			d := requireAuthorityDenial(t, g.CheckAgentWriteWithAuthority(t.Context(), caller, auth, "post", "AKIAABCDEFGHIJKLMNOP"))
			if !d.Fenced() || d.Expired() || d.Code() != code || !strings.Contains(d.Reason(), code) {
				t.Fatalf("%s denial: %+v", code, d)
			}
			if k.canCalls != 0 {
				t.Fatal("stale authority fell back to Can")
			}
		})
	}
}

func TestAuthorityDefaultsAndBounds(t *testing.T) {
	k, _, caller, auth := authorityFixture()
	auth.Principal, auth.Target, auth.Action = nodegraphwire.NodeID{}, nodegraphwire.NodeID{}, ""
	g := NewGraphGate(k, nil)
	if err := g.CheckAgentWriteWithAuthority(t.Context(), caller, auth, "post", ""); err != nil {
		t.Fatal(err)
	}
	if k.lastAuth.Principal != nodegraphwire.SessionNodeID(caller.Machine(), caller.Session()) ||
		k.lastAuth.Target != nodegraphwire.ExternalNodeID() || k.lastAuth.Action != nodegraphwire.ActionOutboundWrite {
		t.Fatalf("defaults were not normalized: %+v", k.lastAuth)
	}
	if !auth.Principal.IsZero() || !auth.Target.IsZero() || auth.Action != "" {
		t.Fatal("checking authority mutated the original")
	}
	for _, tc := range []struct {
		name   string
		action nodegraphwire.Action
		target nodegraphwire.NodeID
		perms  []nodegraphwire.Perm
	}{
		{name: "action_mismatch", action: nodegraphwire.ActionRead},
		{name: "target_mismatch", target: nodegraphwire.SessionNodeID("box", "parent")},
		{name: "missing_outbound_perm", perms: []nodegraphwire.Perm{nodegraphwire.PermRead, nodegraphwire.PermWrite}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k, _, caller, auth := authorityFixture()
			if tc.action != "" {
				auth.Action = tc.action
			}
			if !tc.target.IsZero() {
				auth.Target = tc.target
				// Even a chain truncated to match the non-external target must be rejected.
				auth.Chain = auth.Chain[:1]
			}
			if tc.perms != nil {
				auth.Perms = tc.perms
			}
			d := requireAuthorityDenial(t, NewGraphGate(k, nil).CheckAgentWriteWithAuthority(t.Context(), caller, auth, "post", "AKIAABCDEFGHIJKLMNOP"))
			if !d.ByPolicy() || d.Code() != tc.name || k.verifyCalls != 0 || k.canCalls != 0 {
				t.Fatalf("bounds must fail before evaluation: %+v, Can=%d, Verify=%d", d, k.canCalls, k.verifyCalls)
			}
		})
	}
	// Omitted permission bounds retain legacy grants; an explicit outbound bound may include other permissions.
	for _, perms := range [][]nodegraphwire.Perm{nil, {}, {nodegraphwire.PermRead, nodegraphwire.PermOutbound}} {
		auth.Perms = perms
		if err := g.CheckPolicy(WithAuthority(t.Context(), auth), caller, "post"); err != nil {
			t.Fatalf("valid permission bounds %v: %v", perms, err)
		}
	}
}

func TestAuthorityDecisionMapping(t *testing.T) {
	for _, tc := range []struct {
		name   string
		code   string
		reason string
		err    error
		want   int
	}{
		{name: "expired error", err: fmt.Errorf("verify: %w", nodegraph.ErrExpired), want: reasonExpired},
		{name: "fenced error", err: fmt.Errorf("verify: %w", nodegraph.ErrFenced), want: reasonFenced},
		{name: "revoked error", err: fmt.Errorf("verify: %w", nodegraph.ErrNotFound), want: reasonFenced},
		{name: "read error", err: errors.New("graph unavailable"), want: reasonUnverified},
		{name: "expiry code", code: "grant_expired", want: reasonExpired},
		{name: "expiry reason", reason: "grant expired", want: reasonExpired},
		{name: "fenced code", code: "fenced", want: reasonFenced},
		{name: "fenced reason", reason: "grant fenced", want: reasonFenced},
		{name: "revoked code", code: "revoked", want: reasonFenced},
		{name: "revoked reason", reason: "grant revoked", want: reasonFenced},
		{name: "epoch code", code: "epoch_mismatch", want: reasonFenced},
		{name: "epoch reason", reason: "epoch changed", want: reasonFenced},
		{name: "unverified code", code: "unverified", want: reasonUnverified},
		{name: "unverified reason", reason: "unverified", want: reasonUnverified},
		{name: "policy", code: "outbound_policy", reason: "policy denies outbound", want: reasonPolicy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k, _, caller, auth := authorityFixture()
			blocker := nodegraphwire.SessionNodeID("other-box", "owner")
			k.verify = func(nodegraphwire.Authority) (nodegraphwire.Decision, error) {
				return nodegraphwire.Decision{Code: tc.code, Reason: tc.reason, Blocker: &blocker}, tc.err
			}
			d := requireAuthorityDenial(t, NewGraphGate(k, nil).CheckPolicy(WithAuthority(t.Context(), auth), caller, "post"))
			if d.reason != tc.want || d.Blocker() != NewCaller("other-box", "owner") {
				t.Fatalf("mapping: %+v", d)
			}
			if tc.err == nil && ((tc.code != "" && d.Code() != tc.code) || (tc.reason != "" && d.Reason() != tc.reason)) {
				t.Fatalf("decision details were lost: %+v", d)
			}
		})
	}
}

func TestAuthorityBlockerMustBeSession(t *testing.T) {
	for _, blocker := range []nodegraphwire.NodeID{
		{},
		nodegraphwire.SessionNodeID("", "incomplete"),
		nodegraphwire.NewNodeID(nodegraphwire.KindChannel, "other-box", "channel"),
	} {
		k, _, caller, auth := authorityFixture()
		k.verify = func(nodegraphwire.Authority) (nodegraphwire.Decision, error) {
			return nodegraphwire.Decision{Code: "outbound_policy", Reason: "policy", Blocker: &blocker}, nil
		}
		d := requireAuthorityDenial(t, NewGraphGate(k, nil).CheckPolicy(WithAuthority(t.Context(), auth), caller, "post"))
		if d.Blocker() != caller {
			t.Fatalf("invalid blocker %v replaced caller: %+v", blocker, d)
		}
	}
}

func TestAuthorityExpiryDefense(t *testing.T) {
	for _, tc := range []struct {
		name     string
		advance  time.Duration
		nilClock bool
		expired  bool
	}{
		{name: "before deadline", advance: time.Minute - time.Nanosecond},
		{name: "at deadline", advance: time.Minute, expired: true},
		{name: "after deadline", advance: 2 * time.Minute, expired: true},
		{name: "no clock", advance: 2 * time.Minute, nilClock: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k, clk, caller, auth := authorityFixture()
			// A permissive verifier must not make the gate ignore a known authority deadline.
			k.verify = func(nodegraphwire.Authority) (nodegraphwire.Decision, error) {
				return nodegraphwire.Decision{Allowed: true}, nil
			}
			clk.Advance(tc.advance)
			if tc.nilClock {
				k.clk = nil
			}
			err := NewGraphGate(k, nil).CheckPolicy(WithAuthority(t.Context(), auth), caller, "post")
			if tc.expired {
				if d := requireAuthorityDenial(t, err); !d.Expired() || d.Code() != "expired" {
					t.Fatalf("expiry defense: %+v", d)
				}
			} else if err != nil {
				t.Fatalf("allowed verification: %v", err)
			}
		})
	}
}

func TestAuthorityVerifierWithoutKernel(t *testing.T) {
	k, clk, caller, auth := authorityFixture()
	g := NewGraphGate(verificationOnlyGraph{GraphEvaluator: k, AuthorityVerifier: k}, nil)
	ctx := WithAuthority(t.Context(), auth)
	if err := g.CheckPolicy(ctx, caller, "post"); err != nil {
		t.Fatalf("verifier without a full kernel: %v", err)
	}
	// Without ClockProvider the gate must rely on Verify's time checks.
	clk.Advance(time.Minute)
	if d := requireAuthorityDenial(t, g.CheckPolicy(ctx, caller, "post")); !d.Expired() {
		t.Fatalf("expiry from a verifier without ClockProvider: %+v", d)
	}
	if k.canCalls != 0 || k.verifyCalls != 2 {
		t.Fatalf("partial verifier path: Can=%d, Verify=%d", k.canCalls, k.verifyCalls)
	}
}

func TestAuthorityLegacyFallback(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		for _, mode := range []string{"absent", "zero", "port only principal", "explicit port only principal"} {
			t.Run(fmt.Sprintf("%s/allowed=%t", mode, allowed), func(t *testing.T) {
				k, _, caller, auth := authorityFixture()
				k.canDecision = nodegraphwire.Decision{Allowed: allowed, Code: "outbound_policy", Reason: "policy"}
				// Principal-only authority (no unverifiable Chain or ExpiresAt) falls back to Can.
				principalAuth := nodegraphwire.Authority{
					Principal: auth.Principal,
					Target:    nodegraphwire.ExternalNodeID(),
					Action:    nodegraphwire.ActionOutboundWrite,
					Perms:     []nodegraphwire.Perm{nodegraphwire.PermOutbound},
				}
				var eval GraphEvaluator = k
				ctx := WithCaller(t.Context(), caller)
				callCaller := caller
				switch mode {
				case "zero":
					ctx = WithAuthority(ctx, nodegraphwire.Authority{})
				case "port only principal":
					// Even when Caller{} is passed, the authority's session principal must be preserved for Can.
					ctx = WithAuthority(t.Context(), principalAuth)
					callCaller = Caller{}
					eval = portOnlyGraph{Port: k}
				case "explicit port only principal":
					eval = portOnlyGraph{Port: k}
				}
				g := NewGraphGate(eval, nil)
				var err error
				if mode == "explicit port only principal" {
					err = g.CheckAuthority(t.Context(), principalAuth, "post")
				} else {
					err = g.CheckPolicy(ctx, callCaller, "post")
				}
				if allowed && err != nil {
					t.Fatalf("legacy allow: %v", err)
				}
				if !allowed {
					if d := requireAuthorityDenial(t, err); !d.ByPolicy() {
						t.Fatalf("legacy policy denial: %+v", d)
					}
				}
				if k.canCalls != 1 || k.verifyCalls != 0 {
					t.Fatalf("legacy path: Can=%d, Verify=%d", k.canCalls, k.verifyCalls)
				}
			})
		}
	}
	// Port-only graph must fail closed when authority carries unverifiable chain, expiry, or mismatched bounds.
	t.Run("port only fails closed on unverifiable authority", func(t *testing.T) {
		k, _, caller, auth := authorityFixture()
		k.canDecision = nodegraphwire.Decision{Allowed: true}
		g := NewGraphGate(portOnlyGraph{Port: k}, nil)

		// Unverifiable expiry + chain fails closed as Unverified.
		d := requireAuthorityDenial(t, g.CheckPolicy(WithAuthority(t.Context(), auth), caller, "post"))
		if !d.Unverified() || k.canCalls != 0 {
			t.Fatalf("port-only expiry/chain should fail closed: %+v, Can=%d", d, k.canCalls)
		}

		// Chain alone (without expiry) also fails closed without AuthorityVerifier.
		chainOnly := auth
		chainOnly.ExpiresAt = time.Time{}
		d = requireAuthorityDenial(t, g.CheckPolicy(WithAuthority(t.Context(), chainOnly), caller, "post"))
		if !d.Unverified() || k.canCalls != 0 {
			t.Fatalf("port-only chain should fail closed: %+v, Can=%d", d, k.canCalls)
		}

		// Mismatched bounds fail closed by policy even on Port-only graph.
		badBounds := nodegraphwire.Authority{Principal: auth.Principal, Action: nodegraphwire.ActionRead}
		d = requireAuthorityDenial(t, g.CheckPolicy(WithAuthority(t.Context(), badBounds), caller, "post"))
		if !d.ByPolicy() || d.Code() != "action_mismatch" || k.canCalls != 0 {
			t.Fatalf("port-only mismatched action should fail closed: %+v, Can=%d", d, k.canCalls)
		}
	})
	// A lookup-backed gate keeps its existing policy when authority has no unverifiable chain/expiry.
	tr := tree{}
	tr.add(node("box", "worker", "", "", false))
	_, _, caller, auth := authorityFixture()
	principalOnly := nodegraphwire.Authority{Principal: auth.Principal}
	d, ok := AsDenial(NewGate(tr.lookup, nil).CheckAuthority(t.Context(), principalOnly, "post"))
	if !ok || !d.ByPolicy() || d.Blocker() != caller {
		t.Fatalf("lookup fallback: %+v", d)
	}
}

func TestCanIssuedAuthorityIsVerified(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		t.Run(fmt.Sprintf("revoked=%t", revoked), func(t *testing.T) {
			k, _, caller, auth := authorityFixture()
			k.canDecision = nodegraphwire.Decision{Allowed: true, Authority: &auth}
			if revoked {
				delete(k.edges, auth.Chain[0].Edge)
			}
			err := NewGraphGate(k, nil).CheckPolicy(t.Context(), caller, "post")
			if revoked {
				if d := requireAuthorityDenial(t, err); !d.Fenced() || d.Code() != "revoked" {
					t.Fatalf("Can-issued authority: %+v", d)
				}
			} else if err != nil {
				t.Fatalf("valid Can-issued authority: %v", err)
			}
			if k.canCalls != 1 || k.verifyCalls != 1 {
				t.Fatalf("Can-issued authority path: Can=%d, Verify=%d", k.canCalls, k.verifyCalls)
			}
		})
	}
	// Port-only evaluator returning a Can-issued Authority must still enforce bounds and fail closed on unverifiable chain/expiry.
	t.Run("port only fails closed on Can-issued authority", func(t *testing.T) {
		k, _, caller, auth := authorityFixture()
		k.canDecision = nodegraphwire.Decision{Allowed: true, Authority: &auth}
		d := requireAuthorityDenial(t, NewGraphGate(portOnlyGraph{Port: k}, nil).CheckPolicy(t.Context(), caller, "post"))
		if !d.Unverified() || k.canCalls != 1 {
			t.Fatalf("port-only Can-issued chain/expiry should fail closed: %+v, Can=%d", d, k.canCalls)
		}

		badTarget := nodegraphwire.Authority{Principal: auth.Principal, Target: nodegraphwire.SessionNodeID("box", "parent")}
		k.canDecision = nodegraphwire.Decision{Allowed: true, Authority: &badTarget}
		d = requireAuthorityDenial(t, NewGraphGate(portOnlyGraph{Port: k}, nil).CheckPolicy(t.Context(), caller, "post"))
		if !d.ByPolicy() || d.Code() != "target_mismatch" {
			t.Fatalf("port-only Can-issued wrong target should fail closed: %+v", d)
		}

		principalOnly := nodegraphwire.Authority{Principal: auth.Principal, Target: nodegraphwire.ExternalNodeID(), Action: nodegraphwire.ActionOutboundWrite}
		k.canDecision = nodegraphwire.Decision{Allowed: true, Authority: &principalOnly}
		if err := NewGraphGate(portOnlyGraph{Port: k}, nil).CheckPolicy(t.Context(), caller, "post"); err != nil {
			t.Fatalf("port-only valid principal-only Can-issued authority: %v", err)
		}
	})
}

func TestZeroExplicitAuthorityKeepsContext(t *testing.T) {
	k, _, caller, auth := authorityFixture()
	delete(k.edges, auth.Chain[0].Edge)
	ctx := WithAuthority(WithCaller(t.Context(), caller), auth)
	g := NewGraphGate(k, nil)
	for name, err := range map[string]error{
		"authority": g.CheckAuthority(ctx, nodegraphwire.Authority{}, "post"),
		"write":     g.CheckAgentWriteWithAuthority(ctx, caller, nodegraphwire.Authority{}, "post", ""),
	} {
		if d := requireAuthorityDenial(t, err); !d.Fenced() || d.Code() != "revoked" {
			t.Fatalf("%s dropped context authority: %+v", name, d)
		}
	}
	// WithAuthority(ctx, zero) must never clear inherited revoked authority.
	ctxCleared := WithAuthority(ctx, nodegraphwire.Authority{})
	if d := requireAuthorityDenial(t, g.CheckPolicy(ctxCleared, caller, "post")); !d.Fenced() || d.Code() != "revoked" {
		t.Fatalf("WithAuthority(zero) bypassed inherited authority: %+v", d)
	}
	if k.canCalls != 0 {
		t.Fatal("zero explicit authority bypassed context authority")
	}
}

func TestCheckAuthorityUsesContextCaller(t *testing.T) {
	k, _, caller, auth := authorityFixture()
	auth.Principal = nodegraphwire.NodeID{}
	g := NewGraphGate(k, nil)
	ctx := WithCaller(t.Context(), caller)
	if err := g.CheckAuthority(ctx, auth, "post"); err != nil {
		t.Fatalf("context caller did not provide the principal: %v", err)
	}
	d := requireAuthorityDenial(t, g.CheckAuthority(ctx, nodegraphwire.Authority{}, "post"))
	if !d.ByPolicy() || k.canCalls != 1 {
		t.Fatalf("zero authority did not check context caller policy: %+v, Can=%d", d, k.canCalls)
	}
}

func TestAuthorityDenialText(t *testing.T) {
	for _, d := range []*Denial{
		{reason: reasonExpired, code: "expired", detail: "authority expired"},
		{reason: reasonFenced, code: "fenced", detail: "authority epoch fenced"},
		{reason: reasonFenced, code: "revoked", detail: "authority revoked"},
	} {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			txt := d.Text(lang)
			if txt == "" || strings.Contains(txt, "outbound-gate.") || strings.ContainsAny(txt, "{}") {
				t.Fatalf("%s %s: unresolved text %q", lang, d.Code(), txt)
			}
			if lang != i18n.En && strings.Contains(txt, "["+d.Code()+"]") {
				t.Fatalf("%s: hard-coded English tag in %q", lang, txt)
			}
		}
		if d.Error() == "" || d.Code() == "" || !errors.Is(d, ErrDenied) || d.ByPolicy() || d.Unverified() {
			t.Fatalf("denial behavior: %+v", d)
		}
	}
}
