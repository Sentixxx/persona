package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rolecap/rolecapadapt"
)

// roleFleet is a fleet with a main chat, a background supervisor and a leader on machine mac.
func roleFleet(t *testing.T) (*Service, context.Context) {
	t.Helper()
	ft := newFleetTest(t)
	s, ctx := ft.s, t.Context()
	ft.f.mu.Lock()
	ft.f.hello.Assistant.MachineID, ft.f.hello.Assistant.Machines = "mac", []string{"mac"}
	ft.f.mu.Unlock()
	if _, err := s.updateSettings(ctx, func(cfg *Settings) error {
		cfg.Main = "main-chat"
		cfg.BackgroundSupervisor = "background-chat"
		cfg.Leaders = []string{"leader-chat"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return s, ctx
}

// roleEffect is what the caller's resolved role decides for tool in its own scope, "legacy" with no preset.
func roleEffect(t *testing.T, s *Service, ctx context.Context, session, tool string) string {
	t.Helper()
	caller, err := s.rolePolicyOf(ctx, "mac", session)
	if err != nil {
		t.Fatalf("%s: %v", session, err)
	}
	if !caller.configured {
		return "legacy"
	}
	return rolecapadapt.ToolEffect(caller.policy, tool, "").Effect
}

const rolePresetsBody = `{"tool_visibility":{"role_presets":{
  "main":{"preset":"global_assistant"},
  "leader":{"preset":"project_master"},
  "ordinary":{"preset":"worker"},
  "background":{"preset":"frontline"}}}}`

func TestRolePresetsUnconfiguredKeepLegacyBehavior(t *testing.T) {
	s, ctx := roleFleet(t)
	for _, session := range []string{"main-chat", "leader-chat", "background-chat", "ordinary-chat"} {
		for _, tool := range []string{"resource_status", "persona_settings", "message_send", "task_plan"} {
			if got := roleEffect(t, s, ctx, session, tool); got != "legacy" {
				t.Fatalf("%s %s = %s with no presets", session, tool, got)
			}
		}
		if !s.roleAllowsWithoutAsking(ctx, "mac", session, "message_send") {
			t.Fatalf("%s: an unconfigured role was restricted", session)
		}
		p := map[string]any{"workspace_exec": "none"}
		s.putWorkspaceExec(ctx, "mac", session, p)
		if p["workspace_exec"] != "" {
			t.Fatalf("%s: an unconfigured role sent a level (or kept a caller's): %v", session, p)
		}
	}
	// Setting only the visibility rules never changes what a role may call.
	putVisibility(t, s, `{"tool_visibility":{"roles":{"main":{"denylist":["page"]}}}}`, http.StatusOK)
	if got := roleEffect(t, s, ctx, "main-chat", "message_send"); got != "legacy" {
		t.Fatalf("visibility rules alone assigned a preset: %s", got)
	}
}

// The main chat and a leader go through the same evaluator, told apart only by preset (and scope).
func TestRolePresetsMainAndLeaderAreEvaluatedAlike(t *testing.T) {
	s, ctx := roleFleet(t)
	putVisibility(t, s, rolePresetsBody, http.StatusOK)
	for _, row := range []struct{ session, tool, want string }{
		{"main-chat", "resource_status", "allow"},
		{"main-chat", "todo_create", "allow"},
		{"main-chat", "project_create", "allow"},
		{"main-chat", "task_plan", "allow"},
		{"main-chat", "persona_settings", "allow"},
		{"main-chat", "message_send", "ask_owner"},
		{"main-chat", "report_to_supervisor", "allow"},
		{"leader-chat", "resource_status", "allow"},
		{"leader-chat", "todo_create", "allow"},
		{"leader-chat", "project_create", "ask_owner"},
		{"leader-chat", "task_plan", "allow"},
		{"leader-chat", "persona_settings", "deny"},
		{"leader-chat", "message_send", "ask_owner"},
		{"ordinary-chat", "report_to_supervisor", "allow"},
		{"ordinary-chat", "resource_status", "allow"},
		{"ordinary-chat", "task_plan", "deny"},
		{"ordinary-chat", "todo_create", "deny"},
		{"ordinary-chat", "message_send", "deny"},
		{"background-chat", "resource_status", "deny"},
		{"background-chat", "report_to_supervisor", "deny"},
		{"background-chat", "some_extension_tool", "deny"},
	} {
		if got := roleEffect(t, s, ctx, row.session, row.tool); got != row.want {
			t.Errorf("%s %s = %s, want %s", row.session, row.tool, got, row.want)
		}
	}
}

func TestRolePresetsRefuseCallsAndHideTools(t *testing.T) {
	s, ctx := roleFleet(t)
	putVisibility(t, s, rolePresetsBody, http.StatusOK)
	res := s.Tool(ctx, ToolCall{MachineID: "mac", SessionID: "leader-chat", Name: "persona_settings"})
	want := i18n.T(s.lang(ctx), "assistant-role_policy.refused", i18n.Args{"tool": "persona_settings", "domain": "personal_io", "preset": "project_master"})
	if !res.IsError || resultText(res) != want {
		t.Fatalf("leader persona_settings = %+v, want %q", res, want)
	}
	// The same refusal through the node's call path, which runs the role gate once for both checks.
	params, _ := json.Marshal(map[string]string{"session_id": "ordinary-chat", "name": "task_plan"})
	out, handled, err := s.NodeRequest(ctx, "mac", "mcp.call", params)
	if err != nil || !handled {
		t.Fatalf("mcp.call handled=%t: %v", handled, err)
	}
	if r := out.(proto.ToolResult); !r.IsError || !strings.Contains(resultText(r), "task_plan") {
		t.Fatalf("worker task_plan through mcp.call = %+v", r)
	}
	// Discovery hides what the role denies and keeps what it allows or leaves to the owner.
	worker := visibilityDiscovery(t, s, ctx, `{"session_id":"ordinary-chat"}`)
	if toolListed(worker.Tools, "task_plan") || !toolListed(worker.Tools, "report_to_supervisor") {
		t.Fatalf("worker discovery = %v", guardNamesOf(worker.Tools))
	}
	frontline := visibilityDiscovery(t, s, ctx, `{"session_id":"background-chat","assistant":true}`)
	if len(frontline.Tools) != 0 {
		t.Fatalf("frontline discovery listed tools: %v", guardNamesOf(frontline.Tools))
	}
	// A check that must not ask treats ask_owner as no, and never raises a card.
	if s.roleAllowsWithoutAsking(ctx, "mac", "main-chat", "message_send") || !s.roleAllowsWithoutAsking(ctx, "mac", "main-chat", "resource_status") {
		t.Fatal("roleAllowsWithoutAsking disagrees with the main chat's preset")
	}
}

func TestRolePresetsAttestWorkspaceExec(t *testing.T) {
	s, ctx := roleFleet(t)
	putVisibility(t, s, `{"tool_visibility":{"role_presets":{
	  "main":{"preset":"global_assistant"},
	  "leader":{"preset":"project_master","workspace_exec":"none"},
	  "background":{"preset":"frontline"},
	  "ordinary":{"preset":"verifier"}}}}`, http.StatusOK)
	for session, want := range map[string]string{
		"main-chat":       "isolated_write",
		"leader-chat":     "none",
		"background-chat": "none",
		"ordinary-chat":   "readonly",
	} {
		p := map[string]any{"workspace_exec": "isolated_write"} // a caller's word never stands
		s.putWorkspaceExec(ctx, "mac", session, p)
		if p["workspace_exec"] != want {
			t.Errorf("%s workspace_exec = %v, want %s", session, p["workspace_exec"], want)
		}
	}
}

// A child role never holds more than the main chat's: refused when saved, and met at runtime should a stored value
// get past the check.
func TestRolePresetsRefuseEscalation(t *testing.T) {
	s, ctx := roleFleet(t)
	for _, body := range []string{
		`{"tool_visibility":{"role_presets":{"main":{"preset":"verifier"},"ordinary":{"preset":"worker"}}}}`,        // isolated_write over readonly
		`{"tool_visibility":{"role_presets":{"main":{"preset":"verifier"},"leader":{"preset":"dispatcher"}}}}`,      // dispatch over deny
		`{"tool_visibility":{"role_presets":{"leader":{"preset":"project_master","domains":{"outward":"allow"}}}}}`, // over global_assistant's ask_owner
		`{"tool_visibility":{"project_role_presets":{"p1":{"preset":"project_master","domains":{"personal_io":"allow","outward":"allow"}}}}}`,
		`{"tool_visibility":{"role_presets":{"main":{"preset":"superuser"}}}}`,
		`{"tool_visibility":{"role_presets":{"main":{"preset":"global_assistant","domains":{"payments":"allow"}}}}}`,
		`{"tool_visibility":{"role_presets":{"main":{"preset":"global_assistant","workspace_exec":"root"}}}}`,
		`{"tool_visibility":{"role_presets":{"robot":{"preset":"worker"}}}}`,
	} {
		putVisibility(t, s, body, http.StatusBadRequest)
	}
	// The main chat itself may be configured above the default ceiling by the owner.
	putVisibility(t, s, `{"tool_visibility":{"role_presets":{"main":{"preset":"global_assistant","domains":{"outward":"allow"}}}}}`, http.StatusOK)

	// Runtime meet: bypass the save check and store an escalated leader directly.
	policy := &assistantwire.ToolVisibilityPolicies{RolePresets: map[assistantwire.ToolVisibilityRole]assistantwire.RolePresetAssignment{
		assistantwire.ToolRoleMain:   {Preset: "verifier"},
		assistantwire.ToolRoleLeader: {Preset: "global_assistant"},
	}}
	s.toolVisibility.current.Store(policy)
	if got := roleEffect(t, s, ctx, "leader-chat", "task_plan"); got != "deny" {
		t.Fatalf("an escalated leader kept dispatch over a verifier main chat: %s", got)
	}
	p := map[string]any{}
	s.putWorkspaceExec(ctx, "mac", "leader-chat", p)
	if p["workspace_exec"] != "readonly" {
		t.Fatalf("an escalated leader kept its local tools: %v", p)
	}
}

func TestRoleTargetProjects(t *testing.T) {
	for _, row := range []struct {
		tool, raw string
		want      []string
	}{
		{"todo_list", ``, nil},
		{"todo_list", `not json`, nil},
		{"todo_list", `{"project":"p1"}`, []string{"p1"}},
		{"todo_create", `{"project_id":"  p2  "}`, []string{"p2"}},
		{"project_create", `{"parent_id":"p3"}`, []string{"p3"}},
		{"project_update", `{"id":"p4"}`, []string{"p4"}},
		{"todo_update", `{"id":"t1"}`, nil}, // a to-do's own id is no project
		{"todo_list", `{"project_id":"p5","project":"p6"}`, []string{"p5", "p6"}},
		{"todo_list", `{"project_id":7}`, nil},
	} {
		if got := roleTargetProjects(row.tool, json.RawMessage(row.raw)); !slices.Equal(got, row.want) {
			t.Errorf("roleTargetProjects(%s, %s) = %q, want %q", row.tool, row.raw, got, row.want)
		}
	}
}

func TestRolePresetsProjectOverrideNarrowsTheLeader(t *testing.T) {
	s, _ := roleFleet(t)
	putVisibility(t, s, `{"tool_visibility":{"role_presets":{"leader":{"preset":"frontline"}},
	  "project_role_presets":{"p1":{"preset":"project_master"}}}}`, http.StatusBadRequest)
	putVisibility(t, s, `{"tool_visibility":{"role_presets":{"leader":{"preset":"project_master"}},
	  "project_role_presets":{"p1":{"preset":"verifier"}}}}`, http.StatusOK)
}

func TestRolePresetsNewConversationIsOrdinary(t *testing.T) {
	s, ctx := roleFleet(t)
	p := map[string]any{"workspace_exec": "isolated_write"}
	s.putWorkspaceExec(ctx, "mac", "", p)
	if p["workspace_exec"] != "" {
		t.Fatalf("no ordinary preset, yet a new conversation got a level: %v", p)
	}
	putVisibility(t, s, `{"tool_visibility":{"role_presets":{"ordinary":{"preset":"frontline"}}}}`, http.StatusOK)
	s.putWorkspaceExec(ctx, "mac", "", p)
	if p["workspace_exec"] != "none" {
		t.Fatalf("a new conversation under ordinary=frontline = %v, want none", p)
	}
}

// An Agent's call the node attributes to a conversation only for visibility is held by that conversation's preset,
// and so is the attachment fetch mail_save_attachment makes after its call was decided.
func TestRolePresetsHoldVisibilityAttributedCalls(t *testing.T) {
	s, ctx := roleFleet(t)
	putVisibility(t, s, `{"tool_visibility":{"role_presets":{"ordinary":{"preset":"verifier"}}}}`, http.StatusOK)
	params, _ := json.Marshal(map[string]string{"visibility_session_id": "ordinary-chat", "name": "persona_settings"})
	out, handled, err := s.NodeRequest(ctx, "mac", "mcp.call", params)
	if err != nil || !handled {
		t.Fatalf("mcp.call handled=%t: %v", handled, err)
	}
	want := i18n.T(s.lang(ctx), "assistant-role_policy.refused", i18n.Args{"tool": "persona_settings", "domain": "personal_io", "preset": "verifier"})
	if r := out.(proto.ToolResult); !r.IsError || resultText(r) != want {
		t.Fatalf("visibility-attributed persona_settings = %+v, want the role refusal %q", r, want)
	}
	if err := s.roleDenial(ctx, "mac", "ordinary-chat", "mail_save_attachment"); err == nil {
		t.Fatal("a verifier fetched a mail attachment (personal_io)")
	}
	if err := s.roleDenial(ctx, "mac", "ordinary-chat", "kb_search"); err != nil {
		t.Fatalf("a verifier's observe tool: %v", err)
	}
}

func TestRolePresetsNewMainConversationStartsAtMainLevel(t *testing.T) {
	s, ctx := roleFleet(t)
	putVisibility(t, s, `{"tool_visibility":{"role_presets":{"main":{"preset":"frontline"}}}}`, http.StatusOK)
	p := map[string]any{"is_main": true}
	s.putWorkspaceExec(ctx, "mac", "", p)
	if p["workspace_exec"] != "none" {
		t.Fatalf("a new main chat under main=frontline = %v, want none", p)
	}
	p = map[string]any{"is_main": false}
	s.putWorkspaceExec(ctx, "mac", "", p)
	if p["workspace_exec"] != "" {
		t.Fatalf("a new ordinary conversation took the main assignment: %v", p)
	}
}

// While the settings are rewritten the role cannot be told. Calls are refused by the visibility check every path
// already runs, with its own text and in its own order, presets or not; the level a send attests comes from the
// stored settings.
func TestRolePresetsWhileSettingsChange(t *testing.T) {
	for _, body := range []string{rolePresetsBody, `{"tool_visibility":{"roles":{"main":{"denylist":["page"]}}}}`} {
		s, ctx := roleFleet(t)
		putVisibility(t, s, body, http.StatusOK)
		s.toolVisibility.current.Store(transitioningToolVisibility)
		if _, err := s.rolePolicyOf(ctx, "mac", "main-chat"); !errors.Is(err, errRolePolicyUnavailable) {
			t.Fatalf("%s: role resolved while the settings were rewritten: %v", body, err)
		}
		res := s.Tool(ctx, ToolCall{MachineID: "mac", SessionID: "main-chat", Name: "resource_status"})
		if !res.IsError || resultText(res) != i18n.T(s.lang(ctx), visibilityRefusedKey) {
			t.Fatalf("%s: call while the settings were rewritten = %+v, want the visibility refusal", body, res)
		}
	}
	s, ctx := roleFleet(t)
	putVisibility(t, s, rolePresetsBody, http.StatusOK)
	s.toolVisibility.current.Store(transitioningToolVisibility)
	// A check that runs during the save decides with the stored settings: it never lets a denied call through.
	if res, refused := s.rolePresetRefusal(ctx, "mac", "background-chat", "resource_status", nil); !refused || !strings.Contains(resultText(res), "frontline") {
		t.Fatalf("frontline call during a save = %+v, want the role refusal", res)
	}
	if err := s.roleDenial(ctx, "mac", "ordinary-chat", "mail_save_attachment"); err == nil {
		t.Fatal("a worker fetched a mail attachment during a save")
	}
	for session, want := range map[string]string{"main-chat": "isolated_write", "background-chat": "none"} {
		p := map[string]any{}
		s.putWorkspaceExec(ctx, "mac", session, p)
		if p["workspace_exec"] != want {
			t.Errorf("%s level while the settings were rewritten = %v, want %s", session, p["workspace_exec"], want)
		}
	}
	p := map[string]any{"is_main": true}
	s.putWorkspaceExec(ctx, "mac", "", p)
	if p["workspace_exec"] != "isolated_write" {
		t.Errorf("a new main chat while the settings were rewritten = %v", p)
	}
}
