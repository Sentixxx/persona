package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func setupModelPolicyHubWithLaunchers(t *testing.T, nodeLaunchers []any) (*Hub, http.Handler, *atomic.Int32) {
	t.Helper()
	h := newTestHub(t)
	h.store = &batchAssistantStore{assistantStore: &assistantStore{memStore: newMemStore(), cfg: assistant.Settings{MachineID: "box"}}}
	m := newMachine(h, MachineConfig{ID: "box", Name: "Work Box"})
	h.byID["box"] = m
	h.machines = append(h.machines, m)

	hubIn, nodeOut := io.Pipe()
	nodeIn, hubOut := io.Pipe()
	hubPeer, nodePeer := rpc.New("h", hubOut), rpc.New("n", nodeOut)

	var starts atomic.Int32
	nodePeer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "launchers.list":
			return map[string]any{"launchers": nodeLaunchers}, nil
		case "launchers.models":
			var req struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(params, &req)
			switch req.Name {
			case "synth-fixed-claude":
				return proto.LauncherModels{
					Agent: "claude",
					Models: []proto.AgentModel{
						{ID: "synth-alpha", Name: "Synth Alpha", Efforts: []string{"low", "high"}},
						{ID: "synth-beta", Name: "Synth Beta", Efforts: []string{"medium"}},
					},
				}, nil
			default:
				return nil, &rpc.Error{Code: "not_found", Message: "unknown launcher"}
			}
		case "assistant.send":
			starts.Add(1)
			return map[string]any{"session": proto.Session{MachineID: "box", SessionID: "conv-new", Assistant: true}}, nil
		case "session.start":
			starts.Add(1)
			return map[string]any{"session": proto.Session{MachineID: "box", SessionID: "sess-new"}}, nil
		case "session.send":
			starts.Add(1)
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{"ok": true}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = hubOut.Close(); _ = nodeOut.Close() })
	go func() { _ = hubPeer.Serve(ctx, hubIn) }()
	go func() { _ = nodePeer.Serve(ctx, nodeIn) }()

	m.mu.Lock()
	m.peer, m.online = hubPeer, true
	m.info.Home = "/home/u"
	m.info.ClaudeVersion = "2.1.0"
	m.sessions = []proto.Session{
		{SessionID: "conv-1", Launcher: "synth-fixed-claude", Assistant: true, Cwd: "/home/u/.persona/assistant"},
	}
	m.mu.Unlock()

	connectAssistant(t, h)
	mux := h.routes()

	fixedBody, _ := json.Marshal(proto.ChannelConfig{
		DisplayName: "Synth Fixed",
		BaseURL:     "https://fixed.example.com/v1",
		APIKey:      "test-fixed-key",
		Endpoints:   []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
		Models: []proto.ChannelModel{
			{Canonical: "synth-alpha", Name: "Synth Alpha", Efforts: []string{"low", "high"}},
			{Canonical: "synth-beta", Name: "Synth Beta", Efforts: []string{"medium"}},
		},
		ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyFixed},
	})
	if code, out := call(t, mux, http.MethodPut, "/api/v1/execution/channels/synth-fixed", h.cfg.Token, string(fixedBody)); code != http.StatusOK {
		t.Fatalf("save fixed channel: %d %v", code, out)
	}

	return h, mux, &starts
}

func TestEmptyLauncherListDoesNotBlockStartsButEnforcesFixedCatalog(t *testing.T) {
	h, mux, starts := setupModelPolicyHubWithLaunchers(t, []any{})

	// Right after a hub restart, a node may answer an empty launcher list before reporting its shell catalog.
	// Explicit launchers are not refused on an empty list, while fixed-channel catalogs still enforce model_not_offered.
	code, out := call(t, mux, http.MethodPost, "/api/v1/sessions", h.cfg.Token,
		`{"machine_id":"box","launcher":"gateway","prompt":"hello"}`)
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("POST /sessions with empty launcher list = %d %v, want success", code, out)
	}
	code, out = call(t, mux, http.MethodPost, "/api/v1/assistant/conversations", h.cfg.Token,
		`{"purpose":"lark.agent","machine_id":"box","launcher":"gateway","prompt":"hello"}`)
	if code != http.StatusOK {
		t.Fatalf("POST /assistant/conversations with empty launcher list = %d %v, want 200", code, out)
	}

	before := starts.Load()
	code, out = call(t, mux, http.MethodPost, "/api/v1/assistant/conversations", h.cfg.Token,
		`{"purpose":"lark.agent","machine_id":"box","launcher":"synth-fixed-claude","model":"synth-missing","prompt":"hello"}`)
	if code != http.StatusConflict || out["code"] != proto.CodeModelNotOffered {
		t.Fatalf("assistant start fixed unlisted with empty launcher list = %d %v", code, out)
	}
	if avail := stringSlice(out["available_models"]); !slices.Equal(avail, []string{"synth-alpha", "synth-beta"}) {
		t.Fatalf("available_models = %v, want [synth-alpha synth-beta]", avail)
	}
	code, out = call(t, mux, http.MethodPost, "/api/v1/sessions", h.cfg.Token,
		`{"machine_id":"box","launcher":"synth-fixed-claude","model":"synth-missing","prompt":"hello"}`)
	if code != http.StatusConflict || out["code"] != proto.CodeModelNotOffered {
		t.Fatalf("direct session fixed unlisted with empty launcher list = %d %v", code, out)
	}
	if starts.Load() != before {
		t.Fatalf("node start RPC must not run when fixed-channel model is refused")
	}
}

func stringSlice(v any) []string {
	raw, _ := v.([]any)
	out := make([]string, 0, len(raw))
	for _, x := range raw {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
