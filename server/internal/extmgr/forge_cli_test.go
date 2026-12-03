//go:build unix && !persona_without_forgecli && !persona_core_only

package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type forgeSendHub struct {
	Host
	calls []assistantwire.DeviceCall
	err   error
}

func (h *forgeSendHub) Call(_ context.Context, method string, params, _ any) error {
	call, ok := params.(assistantwire.DeviceCall)
	if method != assistantwire.MethodDevice || !ok {
		return errors.New("unexpected hub method")
	}
	h.calls = append(h.calls, call)
	if h.err != nil {
		return h.err
	}
	switch len(h.calls) {
	case 1:
		return errors.New("connection lost")
	case 2:
		return &rpc.Error{Code: assistantwire.CodeChannelSendInDoubt, Message: "delivery is unconfirmed"}
	case 3:
		return &rpc.Error{Code: assistantwire.CodeChannelSendRefused, Message: "machine is offline"}
	case 4:
		return &rpc.Error{Code: assistantwire.CodeChannelSendReceiptConflict, Message: "receipt destination does not match"}
	}
	return nil
}

func TestForgeCLIPreDispatchRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		hub  Host
		want error
	}{
		{"no hub", nil, assistantwire.ErrSessionDeliveryNotDispatched},
		{"disconnected bus", &bus.Client{}, assistantwire.ErrSessionDeliveryNotDispatched},
		{"unwritten request", &forgeSendHub{err: rpc.NotSent(rpc.ErrClosed)}, assistantwire.ErrSessionDeliveryNotDispatched},
		{"removed computer", &forgeSendHub{err: &rpc.Error{Code: assistantwire.CodeNoDevice}}, assistantwire.ErrSessionDeliveryNotDispatched},
		{"offline computer", &forgeSendHub{err: &rpc.Error{Code: assistantwire.CodeMachineOffline}}, assistantwire.ErrSessionDeliveryNotDispatched},
		{"lost reply", &forgeSendHub{err: rpc.ErrDropped}, rpc.ErrDropped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := localConnectorHost{&Manager{opts: Options{Hub: tc.hub}}}
			if err := host.SendToSession(t.Context(), "machine", "session", "forge-example", "An event arrived"); !errors.Is(err, tc.want) {
				t.Fatalf("send error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestForgeCLISendsThroughHubWithStableReceipt(t *testing.T) {
	hub := &forgeSendHub{}
	host := localConnectorHost{&Manager{opts: Options{Hub: hub}}}
	const receipt = "forge-example"
	if err := host.SendToSession(t.Context(), "machine", "session", receipt, "An event arrived"); err == nil ||
		errors.Is(err, assistantwire.ErrSessionDeliveryUnconfirmed) {
		t.Fatalf("lost hub reply must still check the receipt: %v", err)
	}
	if err := host.SendToSession(t.Context(), "machine", "session", receipt, "An event arrived"); !errors.Is(err, assistantwire.ErrSessionDeliveryUnconfirmed) {
		t.Fatalf("typed hub refusal was not projected: %v", err)
	}
	for _, want := range []error{assistantwire.ErrSessionDeliveryRefused, assistantwire.ErrSessionDeliveryReceiptConflict} {
		if err := host.SendToSession(t.Context(), "machine", "session", receipt, "An event arrived"); !errors.Is(err, want) {
			t.Fatalf("expected %v, got %v", want, err)
		}
	}
	for _, call := range hub.calls {
		var args struct {
			Session string              `json:"session_id"`
			Receipt string              `json:"client_msg_id"`
			Source  proto.MessageSource `json:"message_source"`
		}
		if err := json.Unmarshal(call.Params, &args); err != nil || call.Device != "machine" ||
			call.Method != assistantwire.DeviceSessionSendOnce || args.Receipt != receipt || args.Session != "session" ||
			args.Source.Kind != proto.SourceNotice {
			t.Fatalf("unexpected send-once call: %+v, %+v, %v", call, args, err)
		}
	}
}

func TestForgeCLICommentNeedsAnOwnerCard(t *testing.T) {
	fixture, err := filepath.Abs("../modules/forgecli/testdata/forge")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	posted := filepath.Join(dir, "comment")
	path := filepath.Join(dir, "providers.json")
	raw, err := json.Marshal(map[string]any{"providers": []any{map[string]any{
		"id": "test", "title": "Example forge", "timeout_seconds": 5, "max_concurrency": 1,
		"list_events":  []string{fixture, "events", dir},
		"fetch_ci_log": []string{fixture, "log", "--", "{thread}"},
		"post_comment": []string{fixture, "comment", posted, "--", "{thread}", "{body}"},
		"mapping":      map[string]string{"items": "$[*]", "id": ".id", "repo": ".repo", "author": ".author", "updated_at": ".updated_at", "url": ".url", "kind": ".kind", "thread": ".thread"},
		"mode":         "notify",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	managerFile := filepath.Join(dir, "manager.json")
	managerConfig, err := json.Marshal(map[string]string{"forge_cli_config": path})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hub.json"), managerConfig, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(dir, managerFile)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ForgeCLIConfig != "" {
		t.Fatal("forge_cli_config was read from hub.json")
	}
	if err := os.WriteFile(managerFile, managerConfig, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadConfig(dir, managerFile)
	if err != nil {
		t.Fatal(err)
	}
	h := &Manager{cfg: cfg, store: newMemStore(), opts: Options{Logf: t.Logf, Lang: func() i18n.Lang { return i18n.En }}}
	h.connectors = connector.NewRegistry([]connector.Rule{{Connector: "*", Action: "*", Decision: connector.Allow}})
	h.opts.Modules = moduleswitch.Off("forgecli")
	h.registerForgeConnectors()
	if h.connectors.Get("forgeclitest") != nil {
		t.Fatal("connector registered with its module switched off")
	}
	h.opts.Modules = moduleswitch.Set{}
	h.registerForgeConnectors()
	c := h.connectors.Get("forgeclitest")
	if c == nil {
		t.Fatal("configured provider was not registered")
	}

	action := c.ID() + "_post_comment"
	body := "Line one; $(printf data)\nLine two"
	input, err := json.Marshal(map[string]string{"thread": "team/project#7", "body": body})
	if err != nil {
		t.Fatal(err)
	}
	unposted := func() {
		t.Helper()
		if _, err := os.Stat(posted); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("comment CLI ran before the owner confirmed: %v", err)
		}
	}
	ctx := t.Context()
	if res := h.connectors.Run(ctx, action, input); !res.IsError {
		t.Fatal("direct Run bypassed the card")
	}
	unposted()
	if res := h.connectors.Call(ctx, action, input, nil); !res.IsError {
		t.Fatal("a wildcard allow bypassed the card")
	}
	unposted()
	if in, ok := connector.As[connector.Inbox](c); !ok || !errors.Is(in.Reply(ctx, connector.InboxReply{}), connector.ErrCannotReply) {
		t.Fatal("the Inbox reply path could post a comment")
	}
	unposted()

	asks := 0
	accepted := false
	h.opts.Ask = func(_ context.Context, card proto.Interaction) (proto.Resolution, error) {
		asks++
		unposted()
		if card.ToolName != action || !card.OutwardWrite || !strings.Contains(card.Summary, "team/project#7") ||
			!strings.Contains(card.Summary, body) {
			t.Errorf("card = %+v", card)
		}
		return proto.Resolution{Allow: &accepted}, nil
	}
	if res := h.callConnector(ctx, asker{}, action, input); !res.IsError || asks != 1 {
		t.Fatalf("declined result = %+v, asked %d times", res, asks)
	}
	unposted()
	accepted = true
	if res := h.callConnector(ctx, asker{}, action, input); res.IsError || asks != 2 {
		t.Fatalf("confirmed result = %+v, asked %d times", res, asks)
	}
	if got, err := os.ReadFile(posted); err != nil || string(got) != "team/project#7\n"+body+"\n" {
		t.Fatalf("comment argv = %q, %v", got, err)
	}

	ciInput := json.RawMessage(`{"thread":"team/project#7"}`)
	res := h.callConnector(ctx, asker{}, c.ID()+"_fetch_ci_log", ciInput)
	if res.IsError || len(res.Content) != 1 || res.Content[0].Text != "team/project#7\n" || asks != 2 {
		t.Fatalf("CI log result = %+v, asked %d times", res, asks)
	}
}
