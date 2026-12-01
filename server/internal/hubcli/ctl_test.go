package hubcli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestControlPlaneCLIProviderMachineBindingTreeTodo(t *testing.T) {
	var patchedPurpose string
	var patchedBody map[string]any
	var renamedMachine string
	var renamedTo string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/execution/channels":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"revision": 2,
				"channels": []map[string]any{
					{"name": "gw", "display_name": "Gateway", "base_url": "https://gw.example.com", "has_key": true, "share": "all", "models": []map[string]any{{"canonical": "m1"}}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/execution/catalog":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"machines": []proto.MachineReadiness{
					{Machine: "local", Online: true, Known: true, Runtimes: []string{"claude"}, Channels: []string{"native:claude", "gw"}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/machines":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"machines": []map[string]any{
					{"id": "devbox", "name": "devbox", "online": true, "os": "linux"},
				},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/machines/devbox/name":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			renamedMachine = "devbox"
			renamedTo = body["name"]
			_ = json.NewEncoder(w).Encode(map[string]string{"name": renamedTo})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/execution/topology":
			_ = json.NewEncoder(w).Encode(proto.ExecutionTopologyView{
				Revision: 1,
				Zones:    []proto.TopologyZone{{ID: "office", Name: "Office", Machines: []string{"devbox"}}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/execution/pools":
			_ = json.NewEncoder(w).Encode(proto.ExecutionPoolCatalogView{
				Pools: []proto.ExecutionPoolView{
					{ExecutionPoolConfig: proto.ExecutionPoolConfig{ID: "claude-node", Kind: proto.ExecutionPoolNode, Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "m1"}}},
					{ExecutionPoolConfig: proto.ExecutionPoolConfig{ID: "fast-api", Kind: proto.ExecutionPoolAPI, Spec: proto.ExecutionSpec{Channel: "gw", Model: "m-fast"}}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/model-config":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"purposes": []map[string]any{
					{"id": "assistant.main", "kind": "launcher", "revision": 3, "fields": []string{"provider", "model"}, "effective": map[string]string{"provider": "launcher.claude"}},
					{"id": "inbox.triage", "kind": "api", "revision": 4, "fields": []string{"provider", "model"}, "effective": map[string]string{"provider": "legacy.triage"}},
				},
				"providers": []map[string]any{
					{"id": "launcher.gw-api-messages", "name": "gw-api-messages", "kind": "api", "api": "messages"},
					{"id": "launcher.gw-claude", "name": "gw-claude", "kind": "launcher", "agent": "claude"},
				},
			})
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/v1/model-config/purposes/"):
			patchedPurpose = strings.TrimPrefix(r.URL.Path, "/api/v1/model-config/purposes/")
			_ = json.NewDecoder(r.Body).Decode(&patchedBody)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions/tree":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"trees": []proto.SessionTreeView{
					{Node: proto.SessionTreeNode{MachineID: "local", SessionID: "root-1", Title: "Core Project", State: proto.SessionTreeStateActive, DefaultPool: "claude-node"}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/todos":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"todos": []map[string]any{
					{"id": "t1", "title": "Ship CLI", "state": "open"},
					{"id": "t2", "title": "Old done", "state": "done"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Setenv(poolTokenEnv, "test-secret")
	var out bytes.Buffer

	// provider list
	if err := Provider(context.Background(), []string{"list", "--hub", srv.URL}, &out); err != nil {
		t.Fatalf("provider list: %v", err)
	}
	if !strings.Contains(out.String(), "gw (Gateway)") || !strings.Contains(out.String(), "claude(native)") {
		t.Fatalf("unexpected provider list:\n%s", out.String())
	}

	// machine list + rename
	out.Reset()
	if err := Machine(context.Background(), []string{"list", "--hub", srv.URL}, &out); err != nil {
		t.Fatalf("machine list: %v", err)
	}
	if !strings.Contains(out.String(), "devbox") || !strings.Contains(out.String(), "zones=Office") {
		t.Fatalf("unexpected machine list:\n%s", out.String())
	}
	out.Reset()
	if err := Machine(context.Background(), []string{"rename", "--hub", srv.URL, "devbox", "BuildBox"}, &out); err != nil {
		t.Fatalf("machine rename: %v", err)
	}
	if renamedMachine != "devbox" || renamedTo != "BuildBox" {
		t.Fatalf("rename mismatch: %s -> %s", renamedMachine, renamedTo)
	}

	// binding strict kind enforcement: triage rejects node pool, accepts api pool
	if err := Binding(context.Background(), []string{"set", "--hub", srv.URL, "triage", "claude-node"}, &out); err == nil {
		t.Fatalf("expected triage binding to reject node pool")
	}
	out.Reset()
	if err := Binding(context.Background(), []string{"set", "--hub", srv.URL, "triage", "fast-api"}, &out); err != nil {
		t.Fatalf("binding set triage: %v", err)
	}
	if patchedPurpose != "inbox.triage" || patchedBody["provider"] != "launcher.gw-api-messages" || patchedBody["model"] != "m-fast" {
		t.Fatalf("unexpected binding patch: purpose=%s body=%+v", patchedPurpose, patchedBody)
	}

	// tree list
	out.Reset()
	if err := Tree(context.Background(), []string{"list", "--hub", srv.URL}, &out); err != nil {
		t.Fatalf("tree list: %v", err)
	}
	if !strings.Contains(out.String(), "local/root-1 [active] Core Project") {
		t.Fatalf("unexpected tree list:\n%s", out.String())
	}

	// todo list (open filter)
	out.Reset()
	if err := Todo(context.Background(), []string{"list", "--hub", srv.URL}, &out); err != nil {
		t.Fatalf("todo list: %v", err)
	}
	if !strings.Contains(out.String(), "Ship CLI") || strings.Contains(out.String(), "Old done") {
		t.Fatalf("unexpected todo list:\n%s", out.String())
	}
}
