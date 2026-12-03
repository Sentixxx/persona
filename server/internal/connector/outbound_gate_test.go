package connector

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/outboundgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// The outbound gate runs before the write gate's rules: a session whose tree withholds outbound is refused even where
// a rule allows the write, nothing is asked and nothing runs; a session outside any tree, and the user's own Run, are
// as before.
func TestOutboundGateRefusesATreeSessionBeforeTheRules(t *testing.T) {
	nodes := map[string]proto.SessionTreeNode{
		"root": {MachineID: "m", SessionID: "root", Policy: proto.SessionTreePolicy{AllowOutbound: true}},
		"kid":  {MachineID: "m", SessionID: "kid", ParentMachineID: "m", ParentSessionID: "root"},
	}
	lookup := func(_ context.Context, m, s string) (*proto.SessionTreeNode, error) {
		n, ok := nodes[s]
		if !ok || m != "m" {
			return nil, nil
		}
		return &n, nil
	}
	c := guarded{&fake{id: "example", status: Status{State: StateOK}}}
	r := NewRegistry([]Rule{{Connector: "*", Action: "*", Decision: Allow}})
	_ = r.Add(c)
	r.SetOutbound(outboundgate.NewGate(lookup, nil))
	asked := 0
	yes := func(context.Context, string, json.RawMessage) bool { asked++; return true }

	kid := i18n.With(outboundgate.WithCaller(context.Background(), outboundgate.NewCaller("m", "kid")), i18n.En)
	res := r.Call(kid, "example_note", nil, yes)
	if !res.IsError || len(c.did) != 0 || asked != 0 {
		t.Fatalf("a session without outbound wrote: %+v did %v asked %d", res, c.did, asked)
	}
	if !strings.Contains(res.Content[0].Text, "outbound") {
		t.Fatalf("the refusal does not say why: %q", res.Content[0].Text)
	}
	root := outboundgate.WithCaller(context.Background(), outboundgate.NewCaller("m", "root"))
	if res := r.Call(root, "example_note", nil, yes); res.IsError || len(c.did) != 1 {
		t.Fatalf("an allowed root was refused: %+v", res)
	}
	outside := outboundgate.WithCaller(context.Background(), outboundgate.NewCaller("m", "elsewhere"))
	if res := r.Call(outside, "example_note", nil, yes); res.IsError || len(c.did) != 2 {
		t.Fatalf("a session in no tree was refused: %+v", res)
	}
	if res := r.Run(kid, "example_note", nil); res.IsError || len(c.did) != 3 {
		t.Fatalf("the user's own write was gated: %+v", res)
	}
}

// The model's arguments are scanned on every gated write, with or without a caller; the refusal names the kind and
// never the value.
func TestOutboundGateBlocksSecretsInArguments(t *testing.T) {
	c := guarded{&fake{id: "example", status: Status{State: StateOK}}}
	r := NewRegistry([]Rule{{Connector: "*", Action: "*", Decision: Allow}})
	_ = r.Add(c)
	key := "AKIA" + strings.Repeat("Z", 16)
	args, _ := json.Marshal(map[string]string{"text": "creds: " + key})
	res := r.Call(i18n.With(context.Background(), i18n.En), "example_note", args, nil)
	if !res.IsError || len(c.did) != 0 {
		t.Fatalf("a secret went out: %+v", res)
	}
	if strings.Contains(res.Content[0].Text, key) || !strings.Contains(res.Content[0].Text, "AWS access key") {
		t.Fatalf("refusal text: %q", res.Content[0].Text)
	}
	r.SetOutbound(outboundgate.NewGate(nil, func() []string { return []string{"hub-known-value-123"} }))
	args, _ = json.Marshal(map[string]string{"text": "x hub-known-value-123"})
	if res := r.Call(context.Background(), "example_note", args, nil); !res.IsError || len(c.did) != 0 {
		t.Fatalf("a known secret went out: %+v", res)
	}
	if res := r.Run(context.Background(), "example_note", args); res.IsError {
		t.Fatalf("the user's own text is not scanned: %+v", res)
	}
}

func TestOutboundGateRechecksPolicyAfterConfirmation(t *testing.T) {
	node := proto.SessionTreeNode{MachineID: "m", SessionID: "s", Policy: proto.SessionTreePolicy{AllowOutbound: true}}
	r := NewRegistry([]Rule{{Connector: "*", Action: "*", Decision: Confirm}})
	c := guarded{&fake{id: "example", status: Status{State: StateOK}}}
	if err := r.Add(c); err != nil {
		t.Fatal(err)
	}
	r.SetOutbound(outboundgate.NewGate(func(context.Context, string, string) (*proto.SessionTreeNode, error) {
		return &node, nil
	}, nil))
	ctx := outboundgate.WithCaller(t.Context(), outboundgate.NewCaller("m", "s"))
	asked := false
	res := r.Call(ctx, "example_note", nil, func(context.Context, string, json.RawMessage) bool {
		asked = true
		node.Policy.AllowOutbound = false
		return true
	})
	if !asked || !res.IsError || len(c.did) != 0 {
		t.Fatalf("revoked policy: asked=%v result=%+v writes=%v", asked, res, c.did)
	}
}
