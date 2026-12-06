package outboundgate

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// tree is an in-memory session tree for the gate's Lookup.
type tree map[Caller]proto.SessionTreeNode

func (t tree) lookup(_ context.Context, m, s string) (*proto.SessionTreeNode, error) {
	n, ok := t[NewCaller(m, s)]
	if !ok {
		return nil, nil
	}
	return &n, nil
}

func (t tree) add(n proto.SessionTreeNode) { t[NewCaller(n.MachineID, n.SessionID)] = n }

func node(m, s, pm, ps string, outbound bool) proto.SessionTreeNode {
	return proto.SessionTreeNode{MachineID: m, SessionID: s, ParentMachineID: pm, ParentSessionID: ps,
		Policy: proto.SessionTreePolicy{AllowOutbound: outbound, AllowWrite: true, MaxDepth: 3}}
}

func policyOf(g Gate, c Caller) error { return g.CheckPolicy(context.Background(), c, "send") }

func TestNewCaller(t *testing.T) {
	if c := NewCaller(" m ", " s "); !c.Known() || c.Machine() != "m" || c.Session() != "s" {
		t.Fatalf("trimmed: %+v", c)
	}
	for _, c := range []Caller{NewCaller("", "s"), NewCaller("m", " "), {}} {
		if c.Known() || c != (Caller{}) {
			t.Fatalf("half a caller must be the zero Caller: %+v", c)
		}
	}
}

func TestNotInTreeKeepsBehaviour(t *testing.T) {
	g := NewGate(tree{}.lookup, nil)
	if err := policyOf(g, NewCaller("m1", "s1")); err != nil {
		t.Fatalf("a session in no tree must pass: %v", err)
	}
	if err := policyOf(Gate{}, NewCaller("m1", "s1")); err != nil {
		t.Fatalf("no tree store: %v", err)
	}
	if err := policyOf(g, Caller{}); err != nil {
		t.Fatalf("no caller: %v", err)
	}
}

func TestRootPolicy(t *testing.T) {
	tr := tree{}
	tr.add(node("m", "root", "", "", false))
	tr.add(node("m", "open", "", "", true))
	g := NewGate(tr.lookup, nil)
	err := policyOf(g, NewCaller("m", "root"))
	d, ok := AsDenial(err)
	if !ok || !d.ByPolicy() || d.Blocker() != NewCaller("m", "root") || !errors.Is(err, ErrDenied) {
		t.Fatalf("root without outbound: %v", err)
	}
	if err := policyOf(g, NewCaller("m", "open")); err != nil {
		t.Fatalf("root with outbound: %v", err)
	}
}

// Monotonic attenuation: whatever a child's stored policy says, an ancestor that withholds outbound wins.
func TestChildNeverRegainsOutbound(t *testing.T) {
	tr := tree{}
	tr.add(node("m", "root", "", "", true))
	tr.add(node("m", "mid", "m", "root", false))
	// The leaf's stored policy says outbound (as a reparent or config edit could leave it): still denied.
	tr.add(node("m2", "leaf", "m", "mid", true))
	g := NewGate(tr.lookup, nil)
	leaf := NewCaller("m2", "leaf")
	d, ok := AsDenial(policyOf(g, leaf))
	if !ok || !d.ByPolicy() || d.Blocker() != NewCaller("m", "mid") {
		t.Fatalf("leaf under a withholding parent: %+v", d)
	}
	// Remove the withholding level: the chain allows it.
	tr.add(node("m", "mid", "m", "root", true))
	if err := policyOf(g, leaf); err != nil {
		t.Fatalf("all allow: %v", err)
	}
	// The root withholding blocks every descendant; the nearest blocker is named.
	tr.add(node("m", "root", "", "", false))
	d, _ = AsDenial(policyOf(g, leaf))
	if d == nil || d.Blocker() != NewCaller("m", "root") {
		t.Fatalf("root blocks: %+v", d)
	}
	tr.add(node("m", "mid", "m", "root", false))
	d, _ = AsDenial(policyOf(g, leaf))
	if d == nil || d.Blocker() != NewCaller("m", "mid") {
		t.Fatalf("nearest blocker: %+v", d)
	}
}

// The tree's own spawn rule and the gate agree: a spawn cannot grant what the parent lacks, and the gate refuses
// the child's outbound however it was stored.
func TestGateAgreesWithSpawnAttenuation(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	root, err := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "m", SessionID: "root"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if root.Policy.AllowOutbound {
		t.Fatal("default root policy must withhold outbound")
	}
	_, err = sessiontree.ValidateSpawn([]proto.SessionTreeNode{root}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "m", ParentSessionID: "root", SessionID: "kid",
		Policy: &proto.SessionTreePolicy{AllowOutbound: true},
	}, now)
	if !errors.Is(err, sessiontree.ErrPolicyEscalation) {
		t.Fatalf("spawn must refuse escalation: %v", err)
	}
	kid, err := sessiontree.ValidateSpawn([]proto.SessionTreeNode{root}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "m", ParentSessionID: "root", SessionID: "kid",
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	kid.Policy.AllowOutbound = true // forged in storage
	tr := tree{}
	tr.add(root)
	tr.add(kid)
	if err := policyOf(NewGate(tr.lookup, nil), NewCaller("m", "kid")); !errors.Is(err, ErrDenied) {
		t.Fatalf("forged child policy must not pass: %v", err)
	}
}

func TestFailsClosed(t *testing.T) {
	unverified := func(name string, g Gate, c Caller) {
		t.Helper()
		if d, _ := AsDenial(policyOf(g, c)); d == nil || !d.Unverified() {
			t.Fatalf("%s must fail closed: %+v", name, d)
		}
	}
	boom := func(context.Context, string, string) (*proto.SessionTreeNode, error) {
		return nil, errors.New("db down")
	}
	unverified("store error", NewGate(boom, nil), NewCaller("m", "s"))
	orphan := tree{}
	orphan.add(node("m", "kid", "m", "gone", true))
	unverified("missing parent", NewGate(orphan.lookup, nil), NewCaller("m", "kid"))
	cycle := tree{}
	cycle.add(node("m", "a", "m", "b", true))
	cycle.add(node("m", "b", "m", "a", true))
	unverified("cycle", NewGate(cycle.lookup, nil), NewCaller("m", "a"))
	half := tree{}
	half.add(node("m", "kid", "m", "", true))
	unverified("half a parent ref", NewGate(half.lookup, nil), NewCaller("m", "kid"))
}

func TestPolicyCheckedBeforeSecrets(t *testing.T) {
	tr := tree{}
	tr.add(node("m", "root", "", "", false))
	d, _ := AsDenial(NewGate(tr.lookup, nil).CheckAgentWrite(context.Background(), NewCaller("m", "root"), "post", "AKIAABCDEFGHIJKLMNOP"))
	if d == nil || !d.ByPolicy() {
		t.Fatalf("policy first: %+v", d)
	}
}

func TestSecretsOnlyForAgentPayloads(t *testing.T) {
	key := "AKIAABCDEFGHIJKLMNOP"
	if err := (Gate{}).CheckPolicy(context.Background(), Caller{}, "post"); err != nil {
		t.Fatalf("policy only: %v", err)
	}
	d, _ := AsDenial((Gate{}).CheckAgentWrite(context.Background(), Caller{}, "post", key))
	if kind, ok := d.Secret(); d == nil || !ok || kind != SecretAWSKey {
		t.Fatalf("agent payload: %+v", d)
	}
}

func TestDenialTextNamesKindNeverValue(t *testing.T) {
	secret := "ghp_" + strings.Repeat("A1b2", 9)
	d, _ := AsDenial((Gate{}).CheckAgentWrite(context.Background(), Caller{}, "comment", `{"body":"`+secret+`"}`))
	if d == nil {
		t.Fatal("not denied")
	}
	langs := []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja}
	for _, l := range langs {
		txt := d.Text(l)
		if strings.Contains(txt, secret) || strings.Contains(txt, "ghp_") || strings.Contains(txt, "outbound-gate.") {
			t.Fatalf("%s: %q", l, txt)
		}
		if !strings.Contains(txt, "GitHub") {
			t.Fatalf("%s: kind not named: %q", l, txt)
		}
	}
	if !strings.Contains(d.Error(), "GitHub token") {
		t.Fatalf("Error: %q", d.Error())
	}
	for _, r := range []int{reasonPolicy, reasonUnverified} {
		dd := &Denial{reason: r, blocker: NewCaller("m", "s")}
		for _, l := range langs {
			if txt := dd.Text(l); strings.Contains(txt, "outbound-gate.") || strings.Contains(txt, "{") {
				t.Fatalf("%d %s: %q", r, l, txt)
			}
		}
	}
	for _, k := range []SecretKind{SecretPrivateKey, SecretGitHubToken, SecretAPIKey, SecretAWSKey, SecretBearer, SecretKnown} {
		dd := &Denial{reason: reasonSecret, secret: k}
		for _, l := range langs {
			if txt := dd.Text(l); strings.Contains(txt, "outbound-gate.") {
				t.Fatalf("%s %s: %q", k, l, txt)
			}
		}
	}
}

func TestKnownSecretsFromHub(t *testing.T) {
	hubToken := "pz-" + strings.Repeat("q7", 10)
	g := NewGate(nil, func() []string { return []string{hubToken, "short", ""} })
	d, _ := AsDenial(g.CheckAgentWrite(context.Background(), Caller{}, "post", "here: "+hubToken))
	if kind, ok := d.Secret(); d == nil || !ok || kind != SecretKnown {
		t.Fatalf("known: %+v", d)
	}
	if d, ok := AsDenial(g.CheckAgentWrite(context.Background(), Caller{}, "post", "shortlisted")); !ok {
		t.Fatal("embedded short credential was allowed")
	} else if kind, ok := d.Secret(); !ok || kind != SecretKnown {
		t.Fatalf("embedded short credential: %+v", d)
	}
	if err := g.CheckAgentWrite(context.Background(), Caller{}, "post", "ordinary text"); err != nil {
		t.Fatalf("ordinary text was refused: %v", err)
	}
}

func TestNewProjectFallbackLookup(t *testing.T) {
	ctx := context.Background()
	if NewProjectFallbackLookup(nil) != nil {
		t.Fatal("nil lookup should stay nil")
	}

	tr := tree{}
	projectID := "pn_alpha"
	tr.add(node("assistant", projectID, "", "", false))
	tr.add(node("box", "worker-1", "box", projectID, true))

	var calls [][2]string
	wrapped := NewProjectFallbackLookup(func(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
		calls = append(calls, [2]string{machine, session})
		return tr.lookup(ctx, machine, session)
	})

	// Project session absent on "box" falls back to "assistant".
	got, err := wrapped(ctx, "box", projectID)
	if err != nil || got == nil || got.MachineID != "assistant" || got.SessionID != projectID {
		t.Fatalf("project fallback lookup = (%+v, %v), want assistant/%s", got, err, projectID)
	}
	if len(calls) != 2 || calls[0] != [2]string{"box", projectID} || calls[1] != [2]string{"assistant", projectID} {
		t.Fatalf("unexpected lookup calls: %+v", calls)
	}

	// End-to-end Gate policy check inherits AllowOutbound=false from the fallback project node.
	g := NewGate(wrapped, nil)
	d, ok := AsDenial(g.CheckPolicy(ctx, NewCaller("box", "worker-1"), "post"))
	if !ok || !d.ByPolicy() || d.Blocker() != NewCaller("box", projectID) {
		t.Fatalf("expected policy denial through project fallback, got (%+v, %v)", d, ok)
	}

	// Non-project session does not fall back to "assistant".
	calls = nil
	if got, err := wrapped(ctx, "box", "ordinary-missing"); err != nil || got != nil {
		t.Fatalf("ordinary missing = (%+v, %v)", got, err)
	}
	if len(calls) != 1 {
		t.Fatalf("non-project session triggered fallback: %+v", calls)
	}

	// Already querying "assistant" does not query twice when missing.
	calls = nil
	missingProj := "pn_missing"
	if got, err := wrapped(ctx, "assistant", missingProj); err != nil || got != nil {
		t.Fatalf("assistant missing project = (%+v, %v)", got, err)
	}
	if len(calls) != 1 {
		t.Fatalf("assistant machine triggered redundant lookup: %+v", calls)
	}

	// Store error on first lookup propagates without fallback.
	boom := errors.New("db offline")
	errCalls := 0
	errWrapped := NewProjectFallbackLookup(func(context.Context, string, string) (*proto.SessionTreeNode, error) {
		errCalls++
		return nil, boom
	})
	if _, err := errWrapped(ctx, "box", projectID); !errors.Is(err, boom) || errCalls != 1 {
		t.Fatalf("error lookup = (%v, calls=%d), want boom with 1 call", err, errCalls)
	}
}

type stubGraphEval struct {
	fn func(ctx context.Context, src, dst nodegraphwire.NodeID, action nodegraphwire.Action) (nodegraphwire.Decision, error)
}

func (s stubGraphEval) Can(ctx context.Context, src, dst nodegraphwire.NodeID, action nodegraphwire.Action) (nodegraphwire.Decision, error) {
	return s.fn(ctx, src, dst, action)
}

func TestNewGraphGate(t *testing.T) {
	ctx := t.Context()
	// Allowed decision passes policy and still scans secrets.
	gAllow := NewGraphGate(stubGraphEval{
		fn: func(_ context.Context, src, dst nodegraphwire.NodeID, action nodegraphwire.Action) (nodegraphwire.Decision, error) {
			if src != nodegraphwire.SessionNodeID("box", "s1") || dst != nodegraphwire.ExternalNodeID() || action != nodegraphwire.ActionOutboundWrite {
				t.Fatalf("unexpected Can args: src=%v dst=%v action=%v", src, dst, action)
			}
			return nodegraphwire.Decision{Allowed: true}, nil
		},
	}, nil)
	if err := gAllow.CheckPolicy(ctx, NewCaller("box", "s1"), "post"); err != nil {
		t.Fatalf("allowed CheckPolicy = %v", err)
	}
	if d, ok := AsDenial(gAllow.CheckAgentWrite(ctx, NewCaller("box", "s1"), "post", "AKIAABCDEFGHIJKLMNOP")); !ok || func() bool { _, s := d.Secret(); return !s }() {
		t.Fatalf("secret scan after allowed policy = (%+v, %v)", d, ok)
	}

	// Policy denial preserves blocker and ByPolicy().
	blocker := nodegraphwire.SessionNodeID("box", "parent")
	gDeny := NewGraphGate(stubGraphEval{
		fn: func(context.Context, nodegraphwire.NodeID, nodegraphwire.NodeID, nodegraphwire.Action) (nodegraphwire.Decision, error) {
			return nodegraphwire.Decision{Allowed: false, Reason: "policy", Blocker: &blocker, Code: "outbound_policy"}, nil
		},
	}, nil)
	d, ok := AsDenial(gDeny.CheckAgentWrite(ctx, NewCaller("box", "s1"), "post", "AKIAABCDEFGHIJKLMNOP"))
	if !ok || !d.ByPolicy() || d.Blocker() != NewCaller("box", "parent") || !errors.Is(d, ErrDenied) {
		t.Fatalf("policy denial = (%+v, %v)", d, ok)
	}

	// Unverified decision and evaluator error fail closed as Unverified().
	for _, eval := range []GraphEvaluator{
		stubGraphEval{fn: func(context.Context, nodegraphwire.NodeID, nodegraphwire.NodeID, nodegraphwire.Action) (nodegraphwire.Decision, error) {
			return nodegraphwire.Decision{Allowed: false, Reason: "unverified", Code: "unverified"}, nil
		}},
		stubGraphEval{fn: func(context.Context, nodegraphwire.NodeID, nodegraphwire.NodeID, nodegraphwire.Action) (nodegraphwire.Decision, error) {
			return nodegraphwire.Decision{}, errors.New("db down")
		}},
	} {
		gUnv := NewGraphGate(eval, nil)
		d, ok := AsDenial(gUnv.CheckPolicy(ctx, NewCaller("box", "s1"), "post"))
		if !ok || !d.Unverified() || d.ByPolicy() || !errors.Is(d, ErrDenied) {
			t.Fatalf("unverified denial = (%+v, %v)", d, ok)
		}
	}
}
