package hub

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The hub only relays the requested dimensions. The manager owns their validation and launcher projection.
func TestSessionStartRelaysExecutionDimensions(t *testing.T) {
	h, _, manager, _ := heldStartHub(t, true)
	var requested map[string]any
	var requestedRuntime string
	manager.onStartParam = func(p assistantwire.AgentStartParams) (any, error) {
		requested = p.Params
		requestedRuntime, _ = p.Params["runtime"].(string)
		p.Params["launcher"] = "selected-codex"
		delete(p.Params, "runtime") // the manager translates that field before an old node sees it
		return map[string]any{"params": p.Params}, nil
	}
	var got map[string]any
	manager.onNodeCall = func(call devicewire.NodeCall) (any, error) {
		if call.Method == "session.start" {
			_ = json.Unmarshal(call.Params, &got)
			return map[string]any{"session": proto.Session{SessionID: "spec-start"}}, nil
		}
		return map[string]any{}, nil
	}
	response := modelsRequest(h, "POST", "/api/v1/sessions", `{"machine_id":"box","cwd":"/code","runtime":"codex","channel":"gateway","model":"custom-model"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("start: %d %s", response.Code, response.Body)
	}
	if requestedRuntime != "codex" || requested == nil || requested["channel"] != "gateway" || got["launcher"] != "selected-codex" || got["model"] != "custom-model" {
		t.Fatalf("dimensions lost: requested=%v dispatched=%v", requested, got)
	}
}
