package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	pserve "github.com/nwverse/persona/server/internal/extension/serve"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func serveModelChannelExtensionForTest() {
	modeFile := os.Getenv("MODEL_CHANNEL_MODE_FILE")
	notifyFile := os.Getenv("MODEL_CHANNEL_NOTIFY_ON_INIT")
	_ = pserve.Serve(context.Background(), os.Stdin, os.Stdout, pserve.Program{
		ID:      "example-live-gw",
		Version: "1.0.0",
		Init: func(_ context.Context, _ extension.InitializeParams, h *pserve.Hub) (map[string]any, error) {
			if notifyFile != "" {
				// Emit three rapid changes for the same contribution plus an undeclared one to test debouncing and filtering.
				_ = h.Notify(extwire.EventModelChannelChanged, wire.ModelChannelChangedEvent{Contribution: "gateway", Reason: "burst_1"})
				_ = h.Notify(extwire.EventModelChannelChanged, wire.ModelChannelChangedEvent{Contribution: "gateway", Reason: "burst_2"})
				_ = h.Notify(extwire.EventModelChannelChanged, wire.ModelChannelChangedEvent{Contribution: "undeclared", Reason: "ignored"})
			}
			return nil, nil
		},
		Namespaces: map[string]pserve.Handler{
			"model_channel": func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				if method != "describe" {
					return nil, pserve.UnknownMethod(method)
				}
				var req wire.ModelChannelDescribeParams
				_ = json.Unmarshal(params, &req)
				mode := "ready"
				if modeFile != "" {
					if raw, err := os.ReadFile(modeFile); err == nil {
						mode = strings.TrimSpace(string(raw))
					}
				}
				switch mode {
				case "unconfigured":
					return wire.ModelChannelSpec{State: wire.ModelChannelSpecStateUnconfigured}, nil
				case "timeout":
					<-ctx.Done()
					return nil, ctx.Err()
				case "oversized":
					return wire.ModelChannelSpec{
						State:       wire.ModelChannelSpecStateReady,
						DisplayName: strings.Repeat("x", extwire.ModelChannelDescribeMaxBytes+1024),
						BaseURL:     "https://gw.example.com",
						Endpoints:   []wire.ModelChannelEndpointSpec{{Protocol: wire.ModelChannelProtocolAnthropicMessages}},
					}, nil
				case "unknown_field":
					return map[string]any{
						"state":    "ready",
						"base_url": "https://gw.example.com",
						"api_key":  "sk-must-be-rejected",
					}, nil
				default:
					if req.KnownEtag == "etag-v1" {
						return wire.ModelChannelSpec{State: wire.ModelChannelSpecStateUnchanged}, nil
					}
					return wire.ModelChannelSpec{
						State:       wire.ModelChannelSpecStateReady,
						Etag:        "etag-v1",
						DisplayName: "Unified Live Gateway",
						BaseURL:     "https://gw.example.com",
						Auth:        wire.ModelChannelAuthModeAPIKey,
						Endpoints: []wire.ModelChannelEndpointSpec{
							{Protocol: wire.ModelChannelProtocolAnthropicMessages, BaseURL: "https://gw.example.com", API: true},
							{Protocol: wire.ModelChannelProtocolOpenaiResponses, BaseURL: "https://gw.example.com/v1"},
							{Protocol: wire.ModelChannelProtocolGeminiNative, BaseURL: "https://gw.example.com"},
						},
						Models: []wire.ModelChannelModelSpec{
							{
								Canonical:     "gemini-4-neon",
								Name:          "Gemini 4 Neon",
								Family:        "gemini",
								Efforts:       []string{"low", "medium", "high", "xhigh"},
								DefaultEffort: "high",
								QuotaPool:     "antigravity",
								Edges: []wire.ModelChannelEdgeSpec{
									{Protocol: wire.ModelChannelProtocolGeminiNative, Tier: wire.ModelChannelEdgeTierNative},
									{Protocol: wire.ModelChannelProtocolAnthropicMessages, Tier: wire.ModelChannelEdgeTierBridgedStable},
								},
							},
						},
						Quota: &wire.ModelChannelQuotaSpec{Source: "example-live-gw", Provider: wire.ModelChannelQuotaProviderAuto},
					}, nil
				}
			},
		},
	})
}

func modelChannelPackage(t *testing.T, modeFile string, notifyOnInit bool) string {
	t.Helper()
	dir := t.TempDir()
	self, _ := os.Executable()
	_ = os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
	notifyEnv := ""
	if notifyOnInit {
		notifyEnv = "MODEL_CHANNEL_NOTIFY_ON_INIT=1 "
	}
	script := fmt.Sprintf("#!/bin/sh\nPERSONA_TEST_PLUGIN=modelchannel MODEL_CHANNEL_MODE_FILE=%q %sexec %q \"$@\"\n", modeFile, notifyEnv, self)
	if err := os.WriteFile(filepath.Join(dir, "bin", "gw"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{
		"manifest_version": 1,
		"id": "example-live-gw",
		"name": "Example Live Gateway",
		"version": "1.0.0",
		"engines": {"extension_protocol": 1},
		"activation_events": ["on_startup"],
		"runtime": {"command": {%q: "bin/gw"}},
		"contributes": {
			"model_channels": [{
				"id": "gateway",
				"name": "Example Live Gateway",
				"dynamic": true,
				"default_channel_name": "live_gw",
				"protocols": ["anthropic_messages", "openai_responses", "gemini_native"],
				"supports_direct_api": true,
				"credential": {"mode": "hub_managed", "required": true, "auth": "api_key", "allow_reference": true},
				"config_keys": ["gateway_url"]
			}]
		}
	}`, runtime.GOOS+"-"+runtime.GOARCH)
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestExtMgrModelChannelDescribeLimitsAndDebounce(t *testing.T) {
	origWait := modelChannelChangedWait
	origTimeout := modelChannelDescribeTimeout
	modelChannelChangedWait = 40 * time.Millisecond
	modelChannelDescribeTimeout = 250 * time.Millisecond
	t.Cleanup(func() {
		modelChannelChangedWait = origWait
		modelChannelDescribeTimeout = origTimeout
	})

	h, _ := extensionTestHub(t)
	mux := h.routes()
	master := h.cfg.Token
	var mu sync.Mutex
	var events []assistantwire.ModelsExtensionChannelsChangedParams
	eventCh := make(chan assistantwire.ModelsExtensionChannelsChangedParams, 16)
	h.opts.Assistant = func(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		if method == assistantwire.MethodModelsExtensionChannelsChanged {
			var p assistantwire.ModelsExtensionChannelsChangedParams
			_ = json.Unmarshal(params, &p)
			mu.Lock()
			events = append(events, p)
			mu.Unlock()
			select {
			case eventCh <- p:
			default:
			}
		}
		return json.RawMessage(`{}`), nil
	}

	modeFile := filepath.Join(t.TempDir(), "mode.txt")
	if err := os.WriteFile(modeFile, []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	pkgDir := modelChannelPackage(t, modeFile, true)
	_, pv := call(t, mux, "POST", "/api/v1/plugins/-/preview", master, `{"source": "dir:`+pkgDir+`"}`)
	if code, out := call(t, mux, "POST", "/api/v1/plugins/-/install", master,
		fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q}`, pv["preview_id"], pv["permissions_digest"])); code != 200 {
		t.Fatalf("install: %d %v", code, out)
	}

	// Wait until the extension process is running.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		hp := h.extensions.get("example-live-gw")
		if hp != nil && hp.proc != nil {
			if st, _ := hp.proc.Status(); st == host.StateRunning {
				break
			}
		}
		<-time.After(20 * time.Millisecond)
	}

	callModelChannels := func(params assistantwire.PluginsModelChannelsParams) assistantwire.PluginsModelChannelsResult {
		t.Helper()
		raw, err := pluginsCall(t, h, assistantwire.PluginsModelChannels, params)
		if err != nil {
			t.Fatalf("plugins.model_channels: %v", err)
		}
		var res assistantwire.PluginsModelChannelsResult
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return res
	}

	// 1. Ready multi-protocol spec with gemini_native + anthropic_messages(api: true) + quota(auto).
	res := callModelChannels(assistantwire.PluginsModelChannelsParams{Extension: "example-live-gw", IncludeSpecs: true})
	if len(res.Channels) != 1 || res.Channels[0].Availability != assistantwire.ExtensionChannelAvailable || res.Channels[0].Spec == nil {
		t.Fatalf("ready result = %+v", res)
	}
	spec := res.Channels[0].Spec
	if spec.ETag != "etag-v1" || len(spec.Endpoints) != 3 || !spec.Endpoints[0].API || spec.Endpoints[2].Protocol != proto.ProtocolGeminiNative {
		t.Fatalf("unexpected spec endpoints: %+v", spec)
	}
	if spec.Quota == nil || spec.Quota.Provider != "auto" {
		t.Fatalf("unexpected quota: %+v", spec.Quota)
	}

	// 2. Unchanged via known_etag.
	unchanged := callModelChannels(assistantwire.PluginsModelChannelsParams{
		Extension:    "example-live-gw",
		IncludeSpecs: true,
		KnownETags:   map[string]string{"example-live-gw/gateway": "etag-v1"},
	})
	if len(unchanged.Channels) != 1 || unchanged.Channels[0].Availability != assistantwire.ExtensionChannelUnchanged {
		t.Fatalf("unchanged result = %+v", unchanged)
	}

	// 3. Unconfigured state.
	_ = os.WriteFile(modeFile, []byte("unconfigured"), 0o600)
	unconf := callModelChannels(assistantwire.PluginsModelChannelsParams{Extension: "example-live-gw", IncludeSpecs: true})
	if len(unconf.Channels) != 1 || unconf.Channels[0].Availability != assistantwire.ExtensionChannelUnconfigured {
		t.Fatalf("unconfigured result = %+v", unconf)
	}

	// 4. Unknown field (api_key) rejected strictly as invalid_spec.
	_ = os.WriteFile(modeFile, []byte("unknown_field"), 0o600)
	unk := callModelChannels(assistantwire.PluginsModelChannelsParams{Extension: "example-live-gw", IncludeSpecs: true})
	if len(unk.Channels) != 1 || unk.Channels[0].Availability != assistantwire.ExtensionChannelInvalidSpec {
		t.Fatalf("unknown_field result = %+v", unk)
	}

	// 5. Oversized (> 512 KiB) payload rejected as invalid_spec.
	_ = os.WriteFile(modeFile, []byte("oversized"), 0o600)
	big := callModelChannels(assistantwire.PluginsModelChannelsParams{Extension: "example-live-gw", IncludeSpecs: true})
	if len(big.Channels) != 1 || big.Channels[0].Availability != assistantwire.ExtensionChannelInvalidSpec || !strings.Contains(big.Channels[0].Detail, "exceeds") {
		t.Fatalf("oversized result = %+v", big)
	}

	// 6. Timeout mapped to rpc_timeout.
	_ = os.WriteFile(modeFile, []byte("timeout"), 0o600)
	timedOut := callModelChannels(assistantwire.PluginsModelChannelsParams{Extension: "example-live-gw", IncludeSpecs: true})
	if len(timedOut.Channels) != 1 || timedOut.Channels[0].Availability != assistantwire.ExtensionChannelRPCTimeout {
		t.Fatalf("timeout result = %+v", timedOut)
	}

	// 7. Debounced model_channel.changed notification was coalesced into one "changed" event for "gateway" (not "undeclared").
	waitTimer := time.NewTimer(2 * time.Second)
	defer waitTimer.Stop()
	var sawChanged int
	for {
		mu.Lock()
		sawChanged = 0
		for _, e := range events {
			if e.Event == assistantwire.ExtensionChannelEventChanged {
				if e.Contribution != "gateway" {
					t.Fatalf("unexpected contribution in changed event: %+v", e)
				}
				sawChanged++
			}
		}
		mu.Unlock()
		if sawChanged > 0 {
			break
		}
		select {
		case <-eventCh:
		case <-waitTimer.C:
			t.Fatalf("timed out waiting for debounced model_channel.changed event; events=%+v", events)
		}
	}
	if sawChanged != 1 {
		t.Fatalf("expected 1 coalesced changed event, got %d (%+v)", sawChanged, events)
	}

	// 8. Disabling and removing the extension notifies assistant and reports disabled/removed availability.
	if err := h.extensions.reg.SetEnabled(t.Context(), "example-live-gw", false, "test"); err != nil {
		t.Fatalf("disable: %v", err)
	}
	disabled := callModelChannels(assistantwire.PluginsModelChannelsParams{Extension: "example-live-gw", IncludeSpecs: true})
	if len(disabled.Channels) != 1 || disabled.Channels[0].Availability != assistantwire.ExtensionChannelDisabled {
		t.Fatalf("disabled result = %+v", disabled)
	}
	if err := h.extensions.reg.Uninstall(t.Context(), "example-live-gw", false, "test"); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	removed := callModelChannels(assistantwire.PluginsModelChannelsParams{Extension: "example-live-gw", IncludeSpecs: true})
	if len(removed.Channels) != 1 || removed.Channels[0].Availability != assistantwire.ExtensionChannelRemoved {
		t.Fatalf("removed result = %+v", removed)
	}
}
