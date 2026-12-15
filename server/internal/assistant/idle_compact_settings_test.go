package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWorktreeBuildCacheSettingsAndNodeSync(t *testing.T) {
	ctx := t.Context()
	store := &memStore{}
	hub := newFakeHub().withMachine()
	newManager := func() *Service {
		service := New(Options{Hub: hub, Store: func() Store { return store }})
		service.id = "example-manager"
		return service
	}
	service := newManager()
	devices := newFleetDevs()
	devices.add("server", "Computer")
	service.devs = devices
	read := func(manager *Service, want bool) {
		t.Helper()
		response, view := permissionSettingsRequest(t, manager, http.MethodGet, "/api/v1/assistant", manager.id, "full", "")
		if response.Code != http.StatusOK || view.WorktreeBuildCache != want {
			t.Fatalf("worktree_build_cache: code=%d on=%t want=%t body=%s", response.Code, view.WorktreeBuildCache, want, response.Body.String())
		}
	}
	configured := func(raw json.RawMessage, want bool) bool {
		var payload struct {
			Enabled *bool `json:"worktree_build_cache"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatal(err)
		}
		return payload.Enabled != nil && *payload.Enabled == want
	}
	checkConnect := func(want bool) {
		t.Helper()
		if call, ok := service.agyNodeConfigureCall(ctx, "server"); !ok || !configured(call.Params, want) {
			t.Fatalf("connect node.configure did not include worktree_build_cache=%t", want)
		}
	}
	checkPush := func(want bool) {
		t.Helper()
		waitFor(t, "worktree_build_cache node.configure push", func() bool {
			calls := devices.callsTo("server", "node.configure")
			return len(calls) > 0 && configured(calls[len(calls)-1], want)
		})
	}
	read(service, false)
	checkConnect(false)
	service.syncAgyIdleCompactionToNodes(ctx)
	checkPush(false)
	put := func(role, manager, body string, status int) {
		t.Helper()
		response, view := permissionSettingsRequest(t, service, http.MethodPut, "/api/v1/assistant", manager, role, body)
		if response.Code != status {
			t.Fatalf("PUT worktree_build_cache: got %d, want %d: %s", response.Code, status, response.Body.String())
		}
		if status == http.StatusConflict {
			var conflict struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &conflict); err != nil || conflict.Code != "configuration_conflict" {
				t.Fatalf("unexpected conflict body: %s", response.Body.String())
			}
		}
		if status == http.StatusOK && view.WorktreeBuildCache != strings.Contains(body, `"worktree_build_cache":true`) {
			t.Fatalf("unexpected saved state: %s", response.Body.String())
		}
	}
	put("answer", service.id, `{"worktree_build_cache":true}`, http.StatusForbidden)
	put("full", service.id, `{"worktree_build_cache":true,"expected_worktree_build_cache":true}`, http.StatusConflict)
	read(service, false)
	hub.mu.Lock()
	before := len(hub.events)
	hub.mu.Unlock()
	put("full", service.id, `{"worktree_build_cache":true,"expected_worktree_build_cache":false}`, http.StatusOK)
	hub.mu.Lock()
	emitted := slices.Clone(hub.events[before:])
	hub.mu.Unlock()
	if !slices.Contains(emitted, string(assistantwire.SettingsChangedEventType)) {
		t.Fatalf("settings broadcast missing after enabling cache: %v", emitted)
	}
	checkPush(true)
	checkConnect(true)
	read(newManager(), true)
	put("full", service.id, `{"worktree_build_cache":false,"expected_worktree_build_cache":true}`, http.StatusOK)
	checkPush(false)
	checkConnect(false)
	read(newManager(), false)
}

func TestIdleCompactSettingsDefaultsAndView(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	ctx := context.Background()
	if !s.idleAutoCompact(ctx) || s.idleAutoCompactMinutes(ctx) != 30 || s.idleAutoCompactTokens(ctx) != 300000 {
		t.Fatalf("defaults: enabled=%v minutes=%d tokens=%d", s.idleAutoCompact(ctx), s.idleAutoCompactMinutes(ctx), s.idleAutoCompactTokens(ctx))
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant", nil))
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || view["idle_auto_compact"] != true || view["idle_auto_compact_minutes"] != float64(30) || view["idle_auto_compact_tokens"] != float64(300000) {
		t.Fatalf("effective defaults in API view: %d %+v", rec.Code, view)
	}
}

func TestIdleCompactSettingsToolApprovalAndValidation(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())
	tool := func(args string) (string, bool) {
		r := s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: json.RawMessage(args), MachineID: "server", SessionID: "c1"})
		return r.Content[0].Text, r.IsError
	}
	for _, c := range []struct{ key, want string }{
		{"assistant.idle_auto_compact", "true"}, {"assistant.idle_auto_compact_minutes", "30"}, {"assistant.idle_auto_compact_tokens", "300000"},
	} {
		if got, _ := tool(fmt.Sprintf(`{"action":"get","key":%q}`, c.key)); got != c.want {
			t.Fatalf("%s default: got %q want %q", c.key, got, c.want)
		}
	}
	if out, isErr := tool(`{"action":"set","key":"assistant.idle_auto_compact","value":null}`); !isErr {
		t.Fatalf("null must not disable compaction: %q", out)
	}
	for _, c := range []struct{ key, value string }{
		{"assistant.idle_auto_compact", `"yes"`}, {"assistant.idle_auto_compact_minutes", "0"}, {"assistant.idle_auto_compact_minutes", "1441"},
		{"assistant.idle_auto_compact_tokens", "9999"}, {"assistant.idle_auto_compact_tokens", "10000001"},
	} {
		if out, isErr := tool(fmt.Sprintf(`{"action":"set","key":%q,"value":%s}`, c.key, c.value)); !isErr || strings.TrimSpace(out) == "" {
			t.Fatalf("invalid %s=%s: %q error=%v", c.key, c.value, out, isErr)
		}
	}
	if len(s.pendingQuestions()) != 0 {
		t.Fatal("invalid values unexpectedly created approval cards")
	}
	if out, isErr := tool(`{"action":"set","key":"assistant.idle_auto_compact","value":true}`); isErr || len(s.pendingQuestions()) != 0 || !strings.Contains(out, "unchanged") && !strings.Contains(out, "未变化") {
		t.Fatalf("same value should be a no-op: %q error=%v", out, isErr)
	}
	card := i18n.T(i18n.Default, "assistant-settings_tool.change_idle_auto_compact", i18n.Args{"before": i18n.T(i18n.Default, "assistant-settings_tool.on"), "after": i18n.T(i18n.Default, "assistant-settings_tool.off")})
	go func() {
		q, ok := awaitCard(s)
		if !ok {
			return
		}
		allowed := true
		answer, _ := json.Marshal(proto.Resolution{Allow: &allowed})
		if q.Summary != card {
			t.Errorf("approval card: %q want %q", q.Summary, card)
		}
		if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: answer}); err != nil {
			t.Errorf("approve: %v", err)
		}
	}()
	if out, isErr := tool(`{"action":"set","key":"assistant.idle_auto_compact","value":false}`); isErr || !strings.Contains(out, "saved") && !strings.Contains(out, "保存") {
		t.Fatalf("approved change: %q error=%v", out, isErr)
	}
	if got, _ := tool(`{"action":"get","key":"assistant.idle_auto_compact"}`); got != "false" {
		t.Fatalf("approved value was not persisted: %q", got)
	}
	// The card says token counts as every client does (300K, not 300000; docs/design/DESIGN_SYSTEM.md "Token counts").
	for _, c := range []struct{ key, value, want, card string }{
		{"assistant.idle_auto_compact_minutes", "45", "45", "30 → 45"}, {"assistant.idle_auto_compact_tokens", "400000", "400000", "300K → 400K"},
	} {
		go func() {
			q, ok := awaitCard(s)
			if !ok {
				return
			}
			if !strings.Contains(q.Summary, c.card) {
				t.Errorf("%s card: %q, want %q in it", c.key, q.Summary, c.card)
			}
			allowed := true
			answer, _ := json.Marshal(proto.Resolution{Allow: &allowed})
			if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: answer}); err != nil {
				t.Errorf("approve %s: %v", c.key, err)
			}
		}()
		out, isErr := tool(fmt.Sprintf(`{"action":"set","key":%q,"value":%s}`, c.key, c.value))
		if isErr {
			t.Fatalf("valid %s: %q", c.key, out)
		}
		if got, _ := tool(fmt.Sprintf(`{"action":"get","key":%q}`, c.key)); got != c.want {
			t.Fatalf("persisted %s: got %q want %q", c.key, got, c.want)
		}
	}
}

func TestIdleCompactSettingsPutValidationAndPersistence(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	put := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body)))
		return rec
	}
	for _, body := range []string{
		`{"idle_auto_compact":"false"}`,
		`{"idle_auto_compact_minutes":0}`, `{"idle_auto_compact_minutes":1441}`,
		`{"idle_auto_compact_minutes":2.5}`, `{"idle_auto_compact_tokens":9999}`,
		`{"idle_auto_compact_tokens":10000001}`, `{"idle_auto_compact_tokens":"300000"}`,
	} {
		if rec := put(body); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid PUT %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	if rec := put(`{"idle_auto_compact":false,"idle_auto_compact_minutes":45,"idle_auto_compact_tokens":450000}`); rec.Code != http.StatusOK {
		t.Fatalf("valid PUT: %d %s", rec.Code, rec.Body.String())
	}
	ctx := context.Background()
	if s.idleAutoCompact(ctx) || s.idleAutoCompactMinutes(ctx) != 45 || s.idleAutoCompactTokens(ctx) != 450000 {
		t.Fatal("PUT did not persist all three settings")
	}
	if rec := put(`{"notes":"unrelated setting"}`); rec.Code != http.StatusOK || s.idleAutoCompact(ctx) || s.idleAutoCompactMinutes(ctx) != 45 || s.idleAutoCompactTokens(ctx) != 450000 {
		t.Fatal("partial PUT reset idle compaction settings")
	}
}
