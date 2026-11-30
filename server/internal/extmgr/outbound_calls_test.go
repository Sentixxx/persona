package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

type testOutboundConnector struct {
	id        string
	name      string
	caps      []connector.Capability
	prepareFn func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error)
	sendFn    func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error)
	sendCalls atomic.Int32
}

func (c *testOutboundConnector) ID() string   { return c.id }
func (c *testOutboundConnector) Name() string { return c.name }
func (c *testOutboundConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: c.caps}
}
func (c *testOutboundConnector) PrepareOutbound(ctx context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
	if c.prepareFn != nil {
		return c.prepareFn(ctx, req)
	}
	return connector.OutboundPrepareResult{Supported: false}, nil
}
func (c *testOutboundConnector) SendOutbound(ctx context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
	c.sendCalls.Add(1)
	if c.sendFn != nil {
		return c.sendFn(ctx, req)
	}
	return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent}, nil
}

func TestExtmgrOutboundPrepareFanoutOrderTimeoutAndSanitization(t *testing.T) {
	prevTimeout := outboundPrepareTimeout
	outboundPrepareTimeout = 150 * time.Millisecond
	t.Cleanup(func() { outboundPrepareTimeout = prevTimeout })

	reg := connector.NewRegistry(nil)

	// Add in deliberately unsorted order to verify deterministic output ordering.
	zeta := &testOutboundConnector{
		id:   "zeta",
		name: "Zeta",
		caps: []connector.Capability{connector.CapOutboundSend},
		prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			if req.Channel != "lark" {
				t.Errorf("expected normalized channel family lark, got %q", req.Channel)
			}
			return connector.OutboundPrepareResult{
				Supported: true,
				Options: []connector.OutboundOption{
					{
						OptionKey:         "acct:2",
						Label:             "\x1b[31mEvil\x1b[0m \x1b]0;title\x07Me\u202e\r\nLine2",
						Detail:            "Group\x00 \u200fExample\tDetail",
						Identity:          connector.OutboundIdentityUser,
						ChatScope:         connector.OutboundChatScopeGroup,
						ResolvedTarget:    "feed_zeta_2",
						ResolvedName:      "Team \x1b[1mAlpha\x1b[0m",
						UnavailableReason: "\x1b[33mwarn\x1b[0m",
						Hint:              "Plain\x7f text \u202a@mention\u202c " + strings.Repeat("x", 300),
					},
					{
						OptionKey: "acct:1",
						Label:     "Second Account",
						Identity:  connector.OutboundIdentityUser,
						ChatScope: connector.OutboundChatScopeGroup,
					},
				},
			}, nil
		},
	}

	slow := &testOutboundConnector{
		id:   "alpha",
		name: "Alpha Slow",
		caps: []connector.Capability{connector.CapOutboundSend},
		prepareFn: func(ctx context.Context, _ connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			<-ctx.Done()
			return connector.OutboundPrepareResult{}, ctx.Err()
		},
	}

	unsupported := &testOutboundConnector{
		id:   "mailplug",
		name: "Mail Plugin",
		caps: []connector.Capability{connector.CapOutboundSend},
		prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{Supported: false}, nil
		},
	}

	disabledConn := &testOutboundConnector{
		id:   "offplug",
		name: "Disabled Plugin",
		caps: []connector.Capability{connector.CapOutboundSend},
		prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			t.Error("disabled connector must not be called during prepare")
			return connector.OutboundPrepareResult{Supported: true}, nil
		},
	}

	lark := &testOutboundConnector{
		id:   "larkcli",
		name: "Lark via lark-cli",
		caps: []connector.Capability{connector.CapOutboundSend},
		prepareFn: func(ctx context.Context, _ connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			if got := connectorwire.PreferredOutboundIdentity(ctx); got != connectorwire.OutboundIdentityUser {
				t.Errorf("PreferredOutboundIdentity = %q, want user", got)
			}
			return connector.OutboundPrepareResult{
				Supported: true,
				Options: []connector.OutboundOption{
					{OptionKey: "user", Label: "Me (lark-cli)", Identity: connector.OutboundIdentityUser, ChatScope: connector.OutboundChatScopeGroup},
					{OptionKey: "bot", Label: "Bot (lark-cli)", Identity: connector.OutboundIdentityBot, ChatScope: connector.OutboundChatScopeGroup},
				},
			}, nil
		},
	}

	for _, c := range []connector.Connector{zeta, slow, unsupported, disabledConn, lark} {
		if err := reg.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.SetEnabled("offplug", false); err != nil {
		t.Fatal(err)
	}

	m := &Manager{connectors: reg}
	params, _ := json.Marshal(assistantwire.InboxOutboundPrepareParams{
		Channel:         "larkcli",
		Target:          "oc_example_group",
		Text:            "Hello team",
		DefaultIdentity: connectorwire.OutboundIdentityUser,
	})
	raw, handled, err := m.inboxAppCall(context.Background(), assistantwire.AppCall{
		AppID:  assistantwire.AppInbox,
		Method: assistantwire.InboxOutboundPrepare,
		Params: params,
	})
	if err != nil || !handled {
		t.Fatalf("inboxAppCall prepare: handled=%v err=%v", handled, err)
	}
	var res assistantwire.InboxOutboundPrepareResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}

	// Expected deterministic order: larkcli:bot, larkcli:user, alpha:unavailable, zeta:acct:2, zeta:acct:1.
	wantKeys := []string{"larkcli:bot", "larkcli:user", "alpha:unavailable", "zeta:acct:2", "zeta:acct:1"}
	if len(res.Options) != len(wantKeys) {
		t.Fatalf("options = %+v, want %d entries", res.Options, len(wantKeys))
	}
	for i, want := range wantKeys {
		if string(res.Options[i].Key) != want {
			t.Fatalf("option[%d].Key = %q, want %q (all=%+v)", i, res.Options[i].Key, want, res.Options)
		}
	}

	// Timed-out connector degraded ONLY its own option.
	if !res.Options[2].Disabled || !strings.Contains(res.Options[2].UnavailableReason, "timed out") {
		t.Fatalf("slow option = %+v, want disabled timeout", res.Options[2])
	}

	// Sanitization stripped ANSI/CSI/OSC/BiDi/C0/C1 and bounded lengths.
	z := res.Options[3]
	for _, field := range []string{z.Label, z.Detail, z.ResolvedName, z.UnavailableReason, z.Hint} {
		if strings.ContainsAny(field, "\x1b\x00\x07\x7f\r\n") || strings.ContainsRune(field, '\u202e') || strings.ContainsRune(field, '\u200f') {
			t.Fatalf("unsanitized control/bidi sequence remained in %q", field)
		}
	}
	if z.Label != "Evil Me Line2" || z.Detail != "Group Example Detail" || z.ResolvedName != "Team Alpha" {
		t.Fatalf("sanitized zeta fields = %+v", z)
	}
	if len([]rune(z.Hint)) > maxOutboundHintRunes+1 {
		t.Fatalf("hint rune len = %d, want <= %d", len([]rune(z.Hint)), maxOutboundHintRunes+1)
	}
}

func TestExtmgrOutboundSendSingleChannelAndNoFallback(t *testing.T) {
	reg := connector.NewRegistry(nil)

	botConn := &testOutboundConnector{
		id:   "larkcli",
		name: "Lark via lark-cli",
		caps: []connector.Capability{connector.CapOutboundSend},
		sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
			return connector.OutboundSendResult{
				Outcome: connector.OutboundOutcomeRefused,
				Reason:  "bot is not in chat",
			}, nil
		},
	}
	plugConn := &testOutboundConnector{
		id:   "plugone",
		name: "Example Plugin",
		caps: []connector.Capability{connector.CapOutboundSend},
		sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
			if req.OptionKey == "err" {
				return connector.OutboundSendResult{}, errors.New("network reset")
			}
			return connector.OutboundSendResult{
				Outcome:      connector.OutboundOutcomeSent,
				MessageRef:   "om_plug_99",
				RecallAction: "outbound_send",
				Target:       map[string]string{"conversation": req.ResolvedTarget, "account": "1"},
			}, nil
		},
	}
	if err := reg.Add(botConn); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(plugConn); err != nil {
		t.Fatal(err)
	}

	m := &Manager{connectors: reg}
	callSend := func(p assistantwire.InboxOutboundSendParams) assistantwire.InboxOutboundSendResult {
		t.Helper()
		raw, _ := json.Marshal(p)
		outRaw, handled, err := m.inboxAppCall(context.Background(), assistantwire.AppCall{
			AppID:  assistantwire.AppInbox,
			Method: assistantwire.InboxOutboundSend,
			Params: raw,
		})
		if err != nil || !handled {
			t.Fatalf("outboundSend handled=%v err=%v", handled, err)
		}
		var res assistantwire.InboxOutboundSendResult
		if err := json.Unmarshal(outRaw, &res); err != nil {
			t.Fatal(err)
		}
		return res
	}

	// Choosing larkcli refuses and NEVER falls back to plugone.
	res := callSend(assistantwire.InboxOutboundSendParams{
		Connector: "larkcli", OptionKey: "bot", RequestKey: "rk1",
		Channel: "larkcli", Target: "oc_example_group", Text: "hello",
	})
	if res.Outcome != connector.OutboundOutcomeRefused || plugConn.sendCalls.Load() != 0 {
		t.Fatalf("refused send = %+v, plugCalls=%d", res, plugConn.sendCalls.Load())
	}

	// Choosing plugone dispatches strictly to plugone and returns receipt + recall metadata.
	res = callSend(assistantwire.InboxOutboundSendParams{
		Connector: "plugone", OptionKey: "user", RequestKey: "rk2",
		Channel: "larkcli", Target: "oc_example_group", ResolvedTarget: "feed_1", Text: "hello",
	})
	if res.Outcome != connector.OutboundOutcomeSent || res.MessageRef != "om_plug_99" ||
		res.RecallAction != "outbound_send" || res.Target["conversation"] != "feed_1" {
		t.Fatalf("plugone send = %+v", res)
	}

	// Transport error maps honestly to unknown.
	res = callSend(assistantwire.InboxOutboundSendParams{
		Connector: "plugone", OptionKey: "err", RequestKey: "rk3",
		Channel: "larkcli", Target: "oc_example_group", Text: "hello",
	})
	if res.Outcome != connector.OutboundOutcomeUnknown {
		t.Fatalf("error send = %+v, want unknown", res)
	}

	// Disabling target connector refuses as unavailable without falling back to larkcli.
	beforeBot := botConn.sendCalls.Load()
	if err := reg.SetEnabled("plugone", false); err != nil {
		t.Fatal(err)
	}
	res = callSend(assistantwire.InboxOutboundSendParams{
		Connector: "plugone", OptionKey: "user", RequestKey: "rk4",
		Channel: "larkcli", Target: "oc_example_group", Text: "hello",
	})
	if res.Outcome != connector.OutboundOutcomeUnavailable || botConn.sendCalls.Load() != beforeBot {
		t.Fatalf("disabled send = %+v, botCalls=%d", res, botConn.sendCalls.Load())
	}
}

func TestExtmgrOutboundPanicIsolationAndRecallActionSanitization(t *testing.T) {
	reg := connector.NewRegistry(nil)
	panicking := &testOutboundConnector{
		id:   "panicker",
		name: "Panicky Plugin",
		caps: []connector.Capability{connector.CapOutboundSend},
		prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			panic("boom prepare")
		},
		sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
			panic("boom send")
		},
	}
	healthy := &testOutboundConnector{
		id:   "healthy",
		name: "Healthy Plugin",
		caps: []connector.Capability{connector.CapOutboundSend},
		prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{
				Supported: true,
				Options: []connector.OutboundOption{
					{OptionKey: "bad\u00a0nbsp", Label: "Dropped NBSP", Identity: connector.OutboundIdentityUser},
					{OptionKey: "bad\u3000full", Label: "Dropped Fullwidth", Identity: connector.OutboundIdentityUser},
					{OptionKey: "bad\u2028ls", Label: "Dropped LineSep", Identity: connector.OutboundIdentityUser},
					{OptionKey: "user", Label: "Healthy Me", Identity: connector.OutboundIdentityUser},
				},
			}, nil
		},
		sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
			return connector.OutboundSendResult{
				Outcome:      connector.OutboundOutcomeSent,
				MessageRef:   "om_clean_1",
				RecallAction: "POST /im/v1/messages", // gate-like action must be dropped
				Target: map[string]string{
					"command":      "spoof_gate",
					"Command":      "spoof_gate_upper",
					"chat":         "oc_spoof",
					"identity":     "bot",
					"connector":    "larkcli",
					"conversation": "feed_ok",
				},
			}, nil
		},
	}
	if err := reg.Add(panicking); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(healthy); err != nil {
		t.Fatal(err)
	}

	m := newTestManager(t)
	m.connectors = reg

	// Prepare isolates panicking connector and filters Unicode whitespace option keys.
	prep, err := m.outboundPrepare(context.Background(), assistantwire.InboxOutboundPrepareParams{
		Channel: "larkcli", Target: "oc_example_group", Text: "hi",
	})
	if err != nil {
		t.Fatalf("outboundPrepare: %v", err)
	}
	if len(prep.Options) != 2 {
		t.Fatalf("options = %+v, want 2 (healthy + degraded panicker)", prep.Options)
	}
	if prep.Options[0].Key != "healthy:user" || prep.Options[0].Disabled {
		t.Fatalf("healthy option = %+v", prep.Options[0])
	}
	if prep.Options[1].Connector != "panicker" || !prep.Options[1].Disabled {
		t.Fatalf("panicking option must degrade to disabled: %+v", prep.Options[1])
	}

	// Panicking SendOutbound recovers to honest unknown without crashing.
	panicRes, err := m.outboundSend(context.Background(), assistantwire.InboxOutboundSendParams{
		Connector: "panicker", OptionKey: "user", RequestKey: "rk_panic",
		Channel: "larkcli", Target: "oc_example_group", Text: "hi",
	})
	if err != nil || panicRes.Outcome != connector.OutboundOutcomeUnknown {
		t.Fatalf("panicking outboundSend = %+v, err=%v, want unknown", panicRes, err)
	}

	// Gate-like RecallAction is dropped and reserved target keys are stripped.
	cleanRes, err := m.outboundSend(context.Background(), assistantwire.InboxOutboundSendParams{
		Connector: "healthy", OptionKey: "user", RequestKey: "rk_clean",
		Channel: "larkcli", Target: "oc_example_group", Text: "hi",
	})
	if err != nil || cleanRes.Outcome != connector.OutboundOutcomeSent || cleanRes.MessageRef != "om_clean_1" {
		t.Fatalf("cleanRes = %+v, err=%v", cleanRes, err)
	}
	if cleanRes.RecallAction != "" {
		t.Fatalf("gate-like RecallAction was not dropped: %q", cleanRes.RecallAction)
	}
	if len(cleanRes.Target) != 1 || cleanRes.Target["conversation"] != "feed_ok" {
		t.Fatalf("reserved keys leaked into cleanRes.Target: %+v", cleanRes.Target)
	}
}
