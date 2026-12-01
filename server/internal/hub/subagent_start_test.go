package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionStartSubagentHTTPContract(t *testing.T) {
	t.Run("omitted subagent fields preserve default top-level start", func(t *testing.T) {
		h := newTestHub(t)
		var got map[string]any
		modelsNode(t, h, MachineConfig{ID: "box"}, func(method string, params map[string]any) (any, error) {
			if method == "session.start" {
				got = params
				return map[string]any{"session": proto.Session{SessionID: "top-1", Status: proto.StatusWorking}}, nil
			}
			return map[string]any{}, nil
		})
		connectAssistant(t, h)
		w := modelsRequest(h, "POST", "/api/v1/sessions", `{"machine_id":"box","cwd":"/code","launcher":"claude","async":true}`)
		if w.Code != http.StatusOK {
			t.Fatalf("start = %d %s", w.Code, w.Body)
		}
		if _, ok := got["is_subagent"]; ok {
			t.Fatalf("default start unexpectedly forwarded is_subagent: %v", got)
		}
		var out struct {
			Session proto.Session `json:"session"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Session.IsSubagent || out.Session.ParentSessionID != "" || out.Session.SubagentOrigin() != "" {
			t.Fatalf("default start response unexpectedly marked subagent: %+v", out.Session)
		}
	})

	t.Run("explicit subagent provenance forwards to node and stamps response", func(t *testing.T) {
		h := newTestHub(t)
		var got map[string]any
		modelsNode(t, h, MachineConfig{ID: "box"}, func(method string, params map[string]any) (any, error) {
			if method == "session.start" {
				got = params
				return map[string]any{"session": proto.Session{SessionID: "sub-1", Status: proto.StatusWorking}}, nil
			}
			return map[string]any{}, nil
		})
		connectAssistant(t, h)
		w := modelsRequest(h, "POST", "/api/v1/sessions",
			`{"machine_id":"box","cwd":"/code","launcher":"agy","async":true,"is_subagent":true,"parent_session_id":"desktop-agy-parent","parent_machine_id":"other-box","subagent_origin":"dispatch"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("start = %d %s", w.Code, w.Body)
		}
		if got["is_subagent"] != true || got["parent_session_id"] != "desktop-agy-parent" ||
			got["parent_machine_id"] != "other-box" || got["subagent_origin"] != "dispatch" {
			t.Fatalf("node session.start params = %v", got)
		}
		var out struct {
			Session proto.Session `json:"session"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if !out.Session.IsSubagent || out.Session.ParentSessionID != "desktop-agy-parent" ||
			out.Session.ParentMachineID() != "other-box" || out.Session.SubagentOrigin() != proto.SubagentOriginDispatch {
			t.Fatalf("response missing subagent provenance: %+v", out.Session)
		}
	})

	t.Run("parent entity ref supplies parent_session_id and default origin", func(t *testing.T) {
		h := newTestHub(t)
		var got map[string]any
		modelsNode(t, h, MachineConfig{ID: "box"}, func(method string, params map[string]any) (any, error) {
			if method == "session.start" {
				got = params
				return map[string]any{"session": proto.Session{SessionID: "sub-2", Status: proto.StatusWorking}}, nil
			}
			return map[string]any{}, nil
		})
		connectAssistant(t, h)
		w := modelsRequest(h, "POST", "/api/v1/sessions",
			`{"machine_id":"box","cwd":"/code","launcher":"agy","async":true,"is_subagent":true,"parent":"session:box/parent-sess"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("start = %d %s", w.Code, w.Body)
		}
		if got["is_subagent"] != true || got["parent_session_id"] != "parent-sess" || got["subagent_origin"] != proto.SubagentOriginDispatch {
			t.Fatalf("node session.start params = %v", got)
		}
		var out struct {
			Session proto.Session `json:"session"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		// Same-machine parent_machine_id is omitted on the wire session.
		if !out.Session.IsSubagent || out.Session.ParentSessionID != "parent-sess" || out.Session.ParentMachineID() != "" {
			t.Fatalf("unexpected stamped session: %+v", out.Session)
		}
	})

	t.Run("validation rejects resume and invalid subagent_origin before dispatch", func(t *testing.T) {
		h := newTestHub(t)
		calls := 0
		modelsNode(t, h, MachineConfig{ID: "box"}, func(method string, _ map[string]any) (any, error) {
			calls++
			return map[string]any{}, nil
		})
		connectAssistant(t, h)
		for _, body := range []string{
			`{"machine_id":"box","cwd":"/code","launcher":"agy","resume_session_id":"old-1","is_subagent":true}`,
			`{"machine_id":"box","cwd":"/code","launcher":"agy","is_subagent":true,"subagent_origin":"bogus"}`,
			`{"machine_id":"box","cwd":"/code","launcher":"agy","is_subagent":true,"parent_session_id":"bad id with spaces"}`,
		} {
			w := modelsRequest(h, "POST", "/api/v1/sessions", body)
			if w.Code != http.StatusBadRequest || calls != 0 {
				t.Fatalf("body %s: code=%d body=%s calls=%d, want 400 with 0 calls", body, w.Code, w.Body, calls)
			}
		}
	})

	t.Run("scoped role cannot set subagent provenance", func(t *testing.T) {
		h := newTestHub(t)
		calls := 0
		modelsNode(t, h, MachineConfig{ID: "box"}, func(method string, _ map[string]any) (any, error) {
			calls++
			return map[string]any{}, nil
		})
		connectAssistant(t, h)
		req := httptest.NewRequest(http.MethodPost, "https://example.com/api/v1/sessions",
			strings.NewReader(`{"machine_id":"box","cwd":"/code","launcher":"agy","is_subagent":true}`))
		req = req.WithContext(context.WithValue(req.Context(), principalKey{}, principal{ID: "dev-scoped", Role: roleScoped}))
		w := httptest.NewRecorder()
		h.startSession(w, req)
		if w.Code != http.StatusForbidden || calls != 0 {
			t.Fatalf("scoped role got %d %s (calls=%d), want 403 with 0 calls", w.Code, w.Body, calls)
		}
	})
}
