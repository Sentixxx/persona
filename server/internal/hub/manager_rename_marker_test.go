package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
)

// TestBuiltinAssistantRenameMarkerKeepsOwnerChoice is the finding-5 regression: an owner who explicitly renames
// the built-in assistant to the same literal as the seeded default ("助手") must keep that name in every UI language;
// without the marker the untouched seed is projected to the request language.
func TestBuiltinAssistantRenameMarkerKeepsOwnerChoice(t *testing.T) {
	h := newTestHub(t)
	store := newMemManagerStore()
	h.bus.idents = store
	t.Cleanup(func() {
		for _, c := range h.stopBus() {
			_ = c.ws.CloseNow()
		}
	})
	ctx := context.Background()
	if err := store.SaveBusIdentity(ctx, db.BusIdentity{
		ID: assistantwire.AssistantID, Role: bus.RoleManager, Name: defaultBuiltinMgrName,
	}, "token-hash"); err != nil {
		t.Fatal(err)
	}
	routes := h.routes()

	getBuiltinName := func(lang string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/managers", nil)
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+h.cfg.Token)
		req.Header.Set("Accept-Language", lang)
		resp := httptest.NewRecorder()
		routes.ServeHTTP(resp, req)
		body := resp.Body.Bytes()
		if resp.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/managers (%s): %d %s", lang, resp.Code, body)
		}
		var out struct {
			Managers []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"managers"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatal(err)
		}
		for _, m := range out.Managers {
			if m.ID == assistantwire.AssistantID {
				return m.Name
			}
		}
		t.Fatal("built-in manager absent from roster")
		return ""
	}

	// The untouched seed is localized for an English request.
	if got := getBuiltinName("en"); got != "Assistant" {
		t.Fatalf("before explicit rename, en name = %q, want Assistant", got)
	}

	// The owner explicitly saves the seed literal as the built-in's name.
	patchBody, _ := json.Marshal(map[string]string{"name": defaultBuiltinMgrName})
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/managers/"+assistantwire.AssistantID, bytes.NewReader(patchBody))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	routes.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("PATCH rename = %d, want 200", resp.Code)
	}

	// The explicit choice now wins in every language instead of being re-localized.
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		if got := getBuiltinName(lang); got != defaultBuiltinMgrName {
			t.Fatalf("after explicit rename to seed literal, %s name = %q, want %q", lang, got, defaultBuiltinMgrName)
		}
	}

	// The rename marker is persisted for future roster reads.
	var custom bool
	found, err := store.Setting(ctx, managerBuiltinNameCustomKey, &custom)
	if err != nil || !found || !custom {
		t.Fatalf("rename marker not persisted: found=%v custom=%v err=%v", found, custom, err)
	}
}
