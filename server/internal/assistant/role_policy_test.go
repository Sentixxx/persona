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

// deployerFleet is roleFleet with three machines as the hub lists them: mac is the hub's own (kind local), devbox
// is a remote computer, and "local" is a remote computer whose id happens to be the reserved word.
func deployerFleet(t *testing.T) (*fleetTest, *Service, context.Context) {
	t.Helper()
	ft := newFleetTest(t)
	ft.d.add("devbox", "Devbox")
	ft.d.add("local", "Impostor")
	s, ctx := ft.s, t.Context()
	ft.f.mu.Lock()
	ft.f.hello.Assistant.MachineID, ft.f.hello.Assistant.Machines = "mac", []string{"mac", "devbox", "local"}
	ft.f.devices = []Device{
		{ID: "mac", Name: "Mac", Kind: "local", Online: true, Reachable: true},
		{ID: "devbox", Name: "Devbox", Kind: "ssh", Online: true, Reachable: true},
		{ID: "local", Name: "Impostor", Kind: "ssh", Online: true, Reachable: true},
	}
	ft.f.mu.Unlock()
	if _, err := s.updateSettings(ctx, func(cfg *Settings) error {
		cfg.Main = "main-chat"
		cfg.BackgroundSupervisor = "background-chat"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return ft, s, ctx
}

const deployerPresetsBody = `{"tool_visibility":{"role_presets":{
  "main":{"preset":"global_assistant"},
  "ordinary":{"preset":"deployer"}}}}`

func TestDeployerRunsByItsMatrixOnTheHubsOwnMachine(t *testing.T) {
	_, s, ctx := deployerFleet(t)
	putVisibility(t, s, deployerPresetsBody, http.StatusOK)
	caller, err := s.rolePolicyOf(ctx, "mac", "ordinary-chat")
	if err != nil || !caller.configured || caller.offMachine || caller.preset != "deployer" {
		t.Fatalf("ordinary on mac = %+v, %v", caller, err)
	}
	for tool, want := range map[string]string{
		"resource_status": "allow", "todo_get": "allow", "project_list": "allow", "task_get": "allow",
		"report_to_supervisor": "allow", "ask_user": "allow",
		"todo_create": "deny", "todo_delete": "deny", "project_create": "deny", "task_plan": "deny",
		"agent_start": "deny", "persona_settings": "deny", "phone_contacts_search": "deny", "mail_read": "deny",
		"machine_redeploy": "ask_owner", "message_send": "ask_owner", "mail_send": "ask_owner",
	} {
		if got := rolecapadapt.ToolEffect(caller.policy, tool, "").Effect; got != want {
			t.Errorf("deployer %s = %s, want %s", tool, got, want)
		}
	}
	// Allowed and refused calls on the real call path.
	res := s.Tool(ctx, ToolCall{MachineID: "mac", SessionID: "ordinary-chat", Name: "persona_settings"})
	want := i18n.T(s.lang(ctx), "assistant-role_policy.refused", i18n.Args{"tool": "persona_settings", "domain": "personal_io", "preset": "deployer"})
	if !res.IsError || resultText(res) != want {
		t.Fatalf("deployer persona_settings = %+v, want %q", res, want)
	}
	if res, refused := s.rolePresetRefusal(ctx, "mac", "ordinary-chat", "resource_status", nil); refused {
		t.Fatalf("deployer resource_status on the hub's machine was refused: %s", resultText(res))
	}
	if !s.roleAllowsWithoutAsking(ctx, "mac", "ordinary-chat", "todo_get") || s.roleAllowsWithoutAsking(ctx, "mac", "ordinary-chat", "machine_redeploy") {
		t.Fatal("roleAllowsWithoutAsking disagrees with the deployer's matrix")
	}
	if err := s.roleDenial(ctx, "mac", "ordinary-chat", "mail_save_attachment"); err == nil {
		t.Fatal("the deployer may not save mail attachments")
	}
	// The local execution level: isolated write, so the build and deployment scripts can run.
	p := map[string]any{}
	s.putWorkspaceExec(ctx, "mac", "ordinary-chat", p)
	if p["workspace_exec"] != "isolated_write" {
		t.Fatalf("deployer level on mac = %v", p["workspace_exec"])
	}
	fresh := map[string]any{}
	s.putWorkspaceExec(ctx, "mac", "", fresh)
	if fresh["workspace_exec"] != "isolated_write" {
		t.Fatalf("new deployer conversation level on mac = %v", fresh["workspace_exec"])
	}
	if err := s.roleStartRefusal(ctx, "mac", "ordinary-chat", map[string]any{}); err != nil {
		t.Fatalf("a send on the hub's machine was refused: %v", err)
	}
	if err := s.roleStartRefusal(ctx, "mac", "", map[string]any{}); err != nil {
		t.Fatalf("a start on the hub's machine was refused: %v", err)
	}
	// Discovery lists what it may call and hides what it may not.
	discovered := machineDiscovery(t, s, ctx, "mac", `{"session_id":"ordinary-chat"}`)
	if !toolListed(discovered, "report_to_supervisor") || toolListed(discovered, "task_plan") {
		t.Fatalf("deployer discovery on mac = %v", guardNamesOf(discovered))
	}
}

func TestDeployerIsRefusedOffTheHubsOwnMachine(t *testing.T) {
	_, s, ctx := deployerFleet(t)
	putVisibility(t, s, deployerPresetsBody, http.StatusOK)
	for _, machine := range []string{"devbox", "local"} { // "local" here is a remote computer's id, not the hub's own
		t.Run(machine, func(t *testing.T) {
			caller, err := s.rolePolicyOf(ctx, machine, "ordinary-chat")
			if err != nil || !caller.configured || !caller.offMachine {
				t.Fatalf("ordinary on %s = %+v, %v", machine, caller, err)
			}
			want := i18n.T(s.lang(ctx), "assistant-role_policy.refused_machine", i18n.Args{"tool": "resource_status", "preset": "deployer", "machine": machine})
			// Even a tool the matrix allows is refused, on both call paths.
			res := s.Tool(ctx, ToolCall{MachineID: machine, SessionID: "ordinary-chat", Name: "resource_status"})
			if !res.IsError || resultText(res) != want {
				t.Fatalf("deployer resource_status on %s = %+v, want %q", machine, res, want)
			}
			params, _ := json.Marshal(map[string]string{"session_id": "ordinary-chat", "name": "resource_status"})
			out, handled, err := s.NodeRequest(ctx, machine, "mcp.call", params)
			if err != nil || !handled {
				t.Fatalf("mcp.call handled=%t: %v", handled, err)
			}
			if r := out.(proto.ToolResult); !r.IsError || resultText(r) != want {
				t.Fatalf("deployer resource_status through mcp.call on %s = %+v", machine, r)
			}
			if s.roleAllowsWithoutAsking(ctx, machine, "ordinary-chat", "resource_status") {
				t.Fatal("a check that must not ask allowed a deployer off its machine")
			}
			if err := s.roleDenial(ctx, machine, "ordinary-chat", "resource_status"); err == nil || !strings.Contains(err.Error(), machine) {
				t.Fatalf("roleDenial off the machine = %v", err)
			}
			if got := machineDiscovery(t, s, ctx, machine, `{"session_id":"ordinary-chat"}`); len(got) != 0 {
				t.Fatalf("deployer discovery on %s listed %v", machine, guardNamesOf(got))
			}
			// The process starts with no local tools, and a send or a start is refused before it leaves.
			p := map[string]any{}
			s.putWorkspaceExec(ctx, machine, "ordinary-chat", p)
			if p["workspace_exec"] != "none" {
				t.Fatalf("deployer level on %s = %v, want none", machine, p["workspace_exec"])
			}
			fresh := map[string]any{}
			s.putWorkspaceExec(ctx, machine, "", fresh)
			if fresh["workspace_exec"] != "none" {
				t.Fatalf("new deployer conversation level on %s = %v, want none", machine, fresh["workspace_exec"])
			}
			startWant := i18n.T(s.lang(ctx), "assistant-role_policy.machine_start_refused", i18n.Args{"preset": "deployer", "machine": machine})
			for _, session := range []string{"ordinary-chat", ""} {
				if err := s.roleStartRefusal(ctx, machine, session, map[string]any{}); err == nil || err.Error() != startWant {
					t.Fatalf("start of %q on %s = %v, want %q", session, machine, err, startWant)
				}
			}
		})
	}
	// An unknown machine never passes the bound either.
	if caller, err := s.rolePolicyOf(ctx, "nowhere", "ordinary-chat"); err == nil && (!caller.configured || !caller.offMachine) {
		t.Fatalf("an unknown machine passed the deployer's bound: %+v", caller)
	}
}

// A send to a node runs the start gate before the node is written to (Service.call).
func TestDeployerSendOffTheHubsOwnMachineNeverReachesTheNode(t *testing.T) {
	ft, s, ctx := deployerFleet(t)
	putVisibility(t, s, deployerPresetsBody, http.StatusOK)
	before := len(deviceCallsTo(ft, "devbox", DeviceAssistantSend))
	err := s.call(ctx, "devbox", DeviceAssistantSend, map[string]any{"text": "deploy"}, nil)
	if err == nil || !strings.Contains(err.Error(), "devbox") {
		t.Fatalf("a new deployer conversation on devbox was sent: %v", err)
	}
	if got := len(deviceCallsTo(ft, "devbox", DeviceAssistantSend)); got != before {
		t.Fatalf("the refused send reached the node (%d calls)", got-before)
	}
	if err := s.call(ctx, "mac", DeviceAssistantSend, map[string]any{"text": "deploy"}, nil); err != nil && strings.Contains(err.Error(), "deployer") {
		t.Fatalf("a new deployer conversation on the hub's machine was refused: %v", err)
	}
}

// A role bound to the hub's own machine never names another machine as a call's target, whatever its domains allow.
func TestDeployerCannotTargetAnotherMachine(t *testing.T) {
	_, s, ctx := deployerFleet(t)
	putVisibility(t, s, `{"tool_visibility":{"role_presets":{
	  "main":{"preset":"global_assistant"},
	  "ordinary":{"preset":"deployer","domains":{"dispatch":"allow"}}}}}`, http.StatusOK)
	for _, row := range []struct {
		tool, args string
		refused    bool
	}{
		{"agent_start", `{"machine":"devbox","prompt":"x"}`, true},
		{"agent_start", `{"machine":"Devbox","prompt":"x"}`, true},
		{"tree_spawn", `{"machine_id":"devbox","title":"x","prompt":"x"}`, true},
		{"agent_start", `{"machine":"local","prompt":"x"}`, true}, // the remote computer named local
		{"agent_start", `{"machine":"elsewhere","prompt":"x"}`, true},
		{"agent_start", `{"machine":"mac","prompt":"x"}`, false},
		{"agent_start", `{"machine":"Mac","prompt":"x"}`, false},
		{"agent_start", `{"prompt":"x"}`, false},
		{"report_to_supervisor", `{"machine_id":"devbox","text":"x"}`, false}, // its own reports stay open
	} {
		res, refused := s.rolePresetRefusal(ctx, "mac", "ordinary-chat", row.tool, json.RawMessage(row.args))
		if refused != row.refused {
			t.Errorf("%s %s refused=%t (%s), want %t", row.tool, row.args, refused, resultText(res), row.refused)
		}
		if refused && !strings.Contains(resultText(res), "local") {
			t.Errorf("%s refusal does not name the bound: %s", row.tool, resultText(res))
		}
	}
	// Other presets name any machine they like.
	putVisibility(t, s, `{"tool_visibility":{"role_presets":{"main":{"preset":"global_assistant"},"ordinary":{"preset":"operator"}}}}`, http.StatusOK)
	if caller, err := s.rolePolicyOf(ctx, "devbox", "ordinary-chat"); err != nil || caller.offMachine {
		t.Fatalf("an operator on devbox = %+v, %v", caller, err)
	}
	if err := s.roleMachineTargetRefusal(ctx, callerOf(t, s, ctx, "mac", "ordinary-chat"), "agent_start", json.RawMessage(`{"machine":"devbox"}`)); err != nil {
		t.Fatalf("an operator was held to a machine: %v", err)
	}
}

// A machine's exact id always wins over another machine's name, and a name several machines share resolves to none.
func TestRoleMachineWordPrefersIDsOverNames(t *testing.T) {
	ft, s, ctx := deployerFleet(t)
	ft.f.mu.Lock()
	ft.f.devices = []Device{
		{ID: "mac", Name: "devbox", Kind: "local", Online: true, Reachable: true}, // the hub's own, named after a remote id
		{ID: "devbox", Name: "Devbox", Kind: "ssh", Online: true, Reachable: true},
		{ID: "pc1", Name: "Twin", Kind: "ssh", Online: true, Reachable: true},
		{ID: "pc2", Name: "twin", Kind: "local", Online: true, Reachable: true},
	}
	ft.f.mu.Unlock()
	for _, row := range []struct {
		machine, word string
		ok            bool
	}{
		{"devbox", "devbox", true},
		{"mac", "local", true},
		{"twin", "", false},
		{"pc2", "local", true},
		{"nowhere", "", false},
		{"", "", false},
	} {
		if word, ok := s.roleMachineWord(ctx, row.machine); word != row.word || ok != row.ok {
			t.Errorf("roleMachineWord(%q) = %q, %t; want %q, %t", row.machine, word, ok, row.word, row.ok)
		}
	}
}

// Saving the settings refuses a preset the main chat's or the background supervisor's machine cannot run, and a
// deployer main chat bounds every other role it is the ceiling of.
func TestDeployerSettingsBinding(t *testing.T) {
	_, s, ctx := deployerFleet(t)
	if _, err := s.updateSettings(ctx, func(cfg *Settings) error {
		cfg.MainMachineID, cfg.BackgroundSupervisorMachineID = "mac", "devbox"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	putVisibility(t, s, `{"tool_visibility":{"role_presets":{"main":{"preset":"deployer"}}}}`, http.StatusOK)
	w := serveAs(s, roleFull, http.MethodPut, assistantwire.ToolVisibilityRoute,
		`{"tool_visibility":{"role_presets":{"main":{"preset":"global_assistant"},"background":{"preset":"deployer"}}}}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "devbox") {
		t.Fatalf("binding the background supervisor on devbox to the deployer = %d %s", w.Code, w.Body)
	}
	if _, err := s.updateSettings(ctx, func(cfg *Settings) error {
		cfg.MainMachineID = "devbox"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w = serveAs(s, roleFull, http.MethodPut, assistantwire.ToolVisibilityRoute, `{"tool_visibility":{"role_presets":{"main":{"preset":"deployer"}}}}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "devbox") {
		t.Fatalf("binding the main chat on devbox to the deployer = %d %s", w.Code, w.Body)
	}
	// The stored settings are unchanged by refused saves.
	stored, err := s.readToolVisibility(ctx)
	if err != nil || stored.RolePresets[assistantwire.ToolRoleMain].Preset != "deployer" || len(stored.RolePresets) != 1 {
		t.Fatalf("stored settings = %+v, %v", stored, err)
	}
	// Under a deployer main chat an ordinary worker inherits the bound.
	if _, err := s.updateSettings(ctx, func(cfg *Settings) error {
		cfg.MainMachineID = "mac"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	putVisibility(t, s, `{"tool_visibility":{"role_presets":{"main":{"preset":"deployer"},"ordinary":{"preset":"frontline"}}}}`, http.StatusOK)
	if caller := callerOf(t, s, ctx, "devbox", "ordinary-chat"); !caller.offMachine {
		t.Fatal("a child of a deployer main chat ran off the hub's machine")
	}
	if caller := callerOf(t, s, ctx, "mac", "ordinary-chat"); caller.offMachine {
		t.Fatal("a child of a deployer main chat was refused on the hub's machine")
	}
}

// With no preset nothing about machines changes.
func TestNoPresetKeepsMachinesUnbound(t *testing.T) {
	_, s, ctx := deployerFleet(t)
	for _, machine := range []string{"mac", "devbox", "local"} {
		caller := callerOf(t, s, ctx, machine, "ordinary-chat")
		if caller.configured || caller.offMachine {
			t.Fatalf("%s: an unconfigured role was bound: %+v", machine, caller)
		}
		if err := s.roleStartRefusal(ctx, machine, "", map[string]any{}); err != nil {
			t.Fatalf("%s: an unconfigured start was refused: %v", machine, err)
		}
		p := map[string]any{}
		s.putWorkspaceExec(ctx, machine, "ordinary-chat", p)
		if p["workspace_exec"] != "" {
			t.Fatalf("%s: an unconfigured role sent a level: %v", machine, p)
		}
	}
}

func callerOf(t *testing.T, s *Service, ctx context.Context, machine, session string) callerRolePolicy {
	t.Helper()
	caller, err := s.rolePolicyOf(ctx, machine, session)
	if err != nil {
		t.Fatalf("%s %s: %v", machine, session, err)
	}
	return caller
}

func machineDiscovery(t *testing.T, s *Service, ctx context.Context, machine, input string) []proto.Tool {
	t.Helper()
	res, handled, err := s.NodeRequest(ctx, machine, assistantwire.NodeMCPTools, json.RawMessage(input))
	if err != nil || !handled {
		t.Fatalf("discovery handled=%t: %v", handled, err)
	}
	raw, _ := json.Marshal(res)
	var out assistantwire.MCPToolsReply
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out.Tools
}

func deviceCallsTo(ft *fleetTest, device, method string) []DeviceCall {
	ft.f.mu.Lock()
	defer ft.f.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(ft.f.calls), func(c DeviceCall) bool { return c.Device != device || c.Method != method })
}
