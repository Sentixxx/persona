package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestStartSessionWithPoolParentAndLinks(t *testing.T) {
	h := newTestHub(t)
	h.store = newMemStore()
	m := newMachine(h, MachineConfig{
		ID:        "box",
		Name:      "Studio Mac",
		Launchers: []assistantwire.ConfiguredLauncher{{Name: "claude", AgentType: "claude"}},
	})
	m.managed = true
	m.connected = true
	m.peer = &busNode{h: h, id: "box", done: make(chan struct{})}
	registerMachine(h, m)

	h.bus.idents = &memIdents{}
	mux := http.NewServeMux()
	h.busRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	token, err := h.createBusToken(context.Background(), assistantwire.AssistantID, "Test manager")
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var gotResolve assistantwire.ExecutionPoolResolveParams
	var gotNodeParams map[string]any
	var gotLinks assistantwire.EntitySessionLinksParams

	connectGuardManagerWith(t, srv.URL, assistantwire.AssistantID, token, func(method string, raw json.RawMessage) (any, error) {
		switch method {
		case assistantwire.MethodExecutionPoolResolve:
			var p assistantwire.ExecutionPoolResolveParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			mu.Lock()
			gotResolve = p
			mu.Unlock()
			return proto.ExecutionPoolResolveResult{
				PoolID:      "coding-pool",
				Kind:        proto.ExecutionPoolNode,
				Machine:     "box",
				ResolvedCwd: p.Request.MachineDirs["box"],
				Launcher:    "claude",
				Spec: proto.ExecutionSpec{
					Runtime: "claude",
					Channel: "native:claude",
					Model:   "claude-sonnet-4-6",
					Effort:  "high",
				},
				Verdict: proto.CombinationVerdict{Level: proto.CombinationAllowed, Recommended: true},
			}, nil
		case assistantwire.MethodAgentStartParams:
			var p assistantwire.AgentStartParams
			_ = json.Unmarshal(raw, &p)
			return map[string]any{"params": p.Params}, nil
		case devicewire.MethodCall:
			var call devicewire.NodeCall
			if err := json.Unmarshal(raw, &call); err != nil {
				return nil, err
			}
			if call.Method == "session.start" {
				var params map[string]any
				_ = json.Unmarshal(call.Params, &params)
				mu.Lock()
				gotNodeParams = params
				mu.Unlock()
				return map[string]any{
					"session": proto.Session{
						SessionID: "sess-pool-1",
						MachineID: "box",
						Cwd:       "/Users/dev/code/persona",
						Agent:     "claude",
						Launcher:  "claude",
						Model:     "claude-sonnet-4-6",
						State:     proto.StateWorking,
					},
				}, nil
			}
			return map[string]any{}, nil
		case assistantwire.MethodEntitySessionLinks:
			var p assistantwire.EntitySessionLinksParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			mu.Lock()
			gotLinks = p
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		default:
			return map[string]any{}, nil
		}
	})
	h.devices.mu.Lock()
	h.devices.upOpen = map[string]bool{devicesOwner: true}
	h.devices.mu.Unlock()

	// Caller omits machine_id and cwd; Core resolves both via pool + machine_dirs and attaches parent + peer link.
	body := `{
		"pool": "coding-pool",
		"machine_dirs": {"box": "/Users/dev/code/persona"},
		"parent": "session:devbox/root-1",
		"links": [{"peer": "resource:rfc-pools", "relation": "references"}],
		"prompt": "run tests"
	}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", strings.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), principalKey{}, principal{Role: roleFull}))
	w := httptest.NewRecorder()
	h.startSession(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/sessions with pool: %d %s", w.Code, w.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if gotResolve.Request.Pool != "coding-pool" || gotResolve.Request.MachineDirs["box"] != "/Users/dev/code/persona" {
		t.Fatalf("unexpected pool resolve request: %+v", gotResolve)
	}
	if gotNodeParams["cwd"] != "/Users/dev/code/persona" || gotNodeParams["launcher"] != "claude" || gotNodeParams["model"] != "claude-sonnet-4-6" {
		t.Fatalf("unexpected node session.start params: %+v", gotNodeParams)
	}
	for _, forbidden := range []string{"pool", "machine_dirs", "allowed_machines", "sticky_machine", "parent", "links"} {
		if _, exists := gotNodeParams[forbidden]; exists {
			t.Fatalf("node session.start must not receive %q: %+v", forbidden, gotNodeParams)
		}
	}
	if gotLinks.Session != proto.SessionEntityRef("box", "sess-pool-1") || len(gotLinks.Links) != 2 {
		t.Fatalf("expected 2 initial links attached to box/sess-pool-1, got %+v", gotLinks)
	}
	if gotLinks.Links[0].Peer != "session:devbox/root-1" || gotLinks.Links[0].Direction != "from" || gotLinks.Links[0].Relation != proto.EntityLinkParent {
		t.Fatalf("expected parent link first, got %+v", gotLinks.Links[0])
	}
}
