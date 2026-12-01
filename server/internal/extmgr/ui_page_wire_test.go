package extmgr

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

// The typed extension calls write the bytes the untyped maps did before (P8, #15397).
func TestExtensionUICallsKeepLegacyWire(t *testing.T) {
	ui := extension.UIParams{Contribution: "panel", Placement: "page", Size: "large", UIVersion: 7, Locale: "en"}
	for _, value := range []wire.UIStreamValue{nil, wire.UIStreamValue(`{"text":"hi"}`)} {
		legacy := map[string]any{"session": "pg_1", "ticket": "t1", "interaction": map[string]any{"generation": "g1", "version": int64(3),
			"eventId": "ev1", "key": "row/1", "actionId": "a1", "values": value}}
		typed := uiPageEventParams{Session: "pg_1", Ticket: "t1", Interaction: uiPageInteraction{
			Generation: "g1", Version: 3, EventID: "ev1", Key: "row/1", ActionID: "a1", Values: value}}
		sameJSON(t, "ui.page.event", legacy, typed)
	}
	for _, transport := range []string{"stream", "snapshot"} {
		sameJSON(t, "ui.page.mount", map[string]any{"session": "pg_1", "params": ui, "transport": transport},
			uiPageMountParams{Session: "pg_1", Params: ui, Transport: transport})
	}
	sameJSON(t, "ui.page.resume", map[string]any{"session": "pg_1"}, extwire.UIPageSessionParams{Session: "pg_1"})
	for name, method := range map[string]buswire.Method[extwire.UIPageSessionParams, pageNative]{
		"ui.page.resume": uiPageResumeMethod, "ui.page.snapshot": uiPageSnapMethod,
	} {
		if method.Name != name {
			t.Errorf("method = %q, want %q", method.Name, name)
		}
	}
	for got, want := range map[string]string{uiRenderMethod.Name: "ui.render", uiPageMountMethod.Name: "ui.page.mount",
		uiPageEventMethod.Name: "ui.page.event", quotaQueryMethod.Name: "quota.query"} {
		if got != want {
			t.Errorf("method = %q, want %q", got, want)
		}
	}
}

func sameJSON(t *testing.T, name string, legacy, typed any) {
	t.Helper()
	want, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(typed)
	if err != nil || string(got) != string(want) {
		t.Fatalf("%s wire = %s, %v, want %s", name, got, err, want)
	}
}

type extCallerFunc func(context.Context, string, any, any) error

func (f extCallerFunc) Call(ctx context.Context, method string, params, out any) error {
	return f(ctx, method, params, out)
}

// Replies decode as leniently as before: unknown fields are ignored, an empty result leaves the zero value.
func TestExtensionUIRepliesDecodeLeniently(t *testing.T) {
	reply := func(raw string) extCallerFunc {
		return func(_ context.Context, _ string, _, out any) error {
			if raw == "" {
				return nil // the rpc peer decodes nothing for an empty result
			}
			return json.Unmarshal([]byte(raw), out)
		}
	}
	q, err := buswire.Call(t.Context(), reply(`{"report":{"gateway":"gw","key_name":"k"},"future":1}`), quotaQueryMethod, json.RawMessage(`{"query_id":"q"}`))
	if err != nil || q.Report.Gateway != "gw" || q.Report.KeyName != "k" {
		t.Fatalf("quota reply = %+v, %v", q, err)
	}
	ev, err := buswire.Call(t.Context(), reply(`{"status":"accepted","result":{"toast":"ok"},"future":1}`), uiPageEventMethod, uiPageEventParams{})
	if err != nil || ev.Status != "accepted" || string(ev.Result) != `{"toast":"ok"}` {
		t.Fatalf("event reply = %+v, %v", ev, err)
	}
	native, err := buswire.Call(t.Context(), reply(""), uiPageResumeMethod, extwire.UIPageSessionParams{Session: "pg_1"})
	if err != nil || native.Generation != "" || native.View != nil {
		t.Fatalf("empty resume reply = %+v, %v", native, err)
	}
	raw, err := buswire.Call(t.Context(), reply(`{"type":"text"}`), uiRenderMethod, extension.UIParams{})
	if err != nil || string(raw) != `{"type":"text"}` {
		t.Fatalf("render reply = %s, %v", raw, err)
	}
}
