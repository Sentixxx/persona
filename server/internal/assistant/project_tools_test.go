package assistant

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func hasToolNamed(tools []proto.Tool, name string) bool {
	return slices.ContainsFunc(tools, func(t proto.Tool) bool { return t.Name == name })
}

func callProjectTool(t *testing.T, s *Service, machine, session, name string, args map[string]any) proto.ToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return s.Tool(t.Context(), ToolCall{
		Name:      name,
		Arguments: raw,
		MachineID: machine,
		SessionID: session,
	})
}

func TestProjectToolsMainAndLeaderCreateWithNeonPool(t *testing.T) {
	ctx := t.Context()
	e := treeEnv(t)

	// Main and active internal leader discover project tools; ordinary side chat and background do not.
	for _, id := range []string{treeMain, "conv_lead_a"} {
		tools := e.s.ToolsFor(ctx, "server", id)
		for _, name := range projectToolNames {
			if !hasToolNamed(tools, name) {
				t.Fatalf("caller %s missing tool %s", id, name)
			}
		}
	}
	for _, id := range []string{"conv_side", "conv_worker"} {
		tools := e.s.ToolsFor(ctx, "server", id)
		for _, name := range projectToolNames {
			if hasToolNamed(tools, name) {
				t.Fatalf("caller %s should not discover %s", id, name)
			}
		}
	}

	// Main assistant creates a project specifying manager_settings.pool_id = "neon" and omitting id.
	res := callProjectTool(t, e.s, "server", treeMain, projectCreateTool, map[string]any{
		"name":         "Alpha Research",
		"description":  "Autonomous research project",
		"scope":        "Models and evaluations",
		"default_pool": "neon",
		"manager_settings": map[string]any{
			"pool_id":    "neon",
			"machine_id": "server",
			"cwd":        "/tmp/alpha",
		},
		"signals": map[string]any{
			"priority": 10,
			"keywords": []string{"alpha", "eval"},
		},
	})
	if res.IsError {
		t.Fatalf("main project_create failed: %s", res.Content[0].Text)
	}
	var created assistantwire.ProjectRecord
	if err := json.Unmarshal([]byte(res.Content[0].Text), &created); err != nil {
		t.Fatalf("decode project_create result: %v (%s)", err, res.Content[0].Text)
	}
	if created.ID != "alpha-research" {
		t.Fatalf("created.ID = %q, want alpha-research", created.ID)
	}
	if created.DefaultPool != "neon" {
		t.Fatalf("created.DefaultPool = %q, want neon", created.DefaultPool)
	}
	if created.ManagerSettings == nil || created.ManagerSettings.PoolID != "neon" || created.ManagerSettings.MachineID != "server" || created.ManagerSettings.Cwd != "/tmp/alpha" {
		t.Fatalf("created.ManagerSettings = %+v, want pool neon on server /tmp/alpha", created.ManagerSettings)
	}
	if created.MasterDirectionID == "" {
		t.Fatal("created project missing registered MasterDirectionID")
	}
	if !e.s.isLeader(ctx, created.MasterDirectionID.String()) {
		t.Fatalf("registered manager %q is not in leaders list", created.MasterDirectionID)
	}
	if created.NodeKey == "" {
		t.Fatal("created project missing session tree NodeKey")
	}

	// Project leader creates a project with explicit id and pool_id = "neon".
	leadRes := callProjectTool(t, e.s, "server", "conv_lead_a", projectCreateTool, map[string]any{
		"id":          "beta_ops",
		"name":        "Beta Ops",
		"description": "Operations track",
		"manager_settings": map[string]any{
			"pool_id": "neon",
		},
	})
	if leadRes.IsError {
		t.Fatalf("leader project_create failed: %s", leadRes.Content[0].Text)
	}
	var leadCreated assistantwire.ProjectRecord
	if err := json.Unmarshal([]byte(leadRes.Content[0].Text), &leadCreated); err != nil {
		t.Fatalf("decode leader project_create: %v", err)
	}
	if leadCreated.ID != "beta_ops" || leadCreated.ManagerSettings == nil || leadCreated.ManagerSettings.PoolID != "neon" {
		t.Fatalf("leader created = %+v", leadCreated)
	}
	if leadCreated.MasterDirectionID == "" || !e.s.isLeader(ctx, leadCreated.MasterDirectionID.String()) {
		t.Fatalf("leader created project missing active manager: %+v", leadCreated)
	}

	// project_list returns both created projects.
	listRes := callProjectTool(t, e.s, "server", "conv_lead_a", projectListTool, map[string]any{})
	if listRes.IsError {
		t.Fatalf("project_list failed: %s", listRes.Content[0].Text)
	}
	var listed struct {
		Projects []assistantwire.ProjectRecord `json:"projects"`
	}
	if err := json.Unmarshal([]byte(listRes.Content[0].Text), &listed); err != nil {
		t.Fatalf("decode project_list: %v", err)
	}
	ids := make([]assistantwire.ProjectID, 0, len(listed.Projects))
	for _, p := range listed.Projects {
		ids = append(ids, p.ID)
	}
	if !slices.Contains(ids, "alpha-research") || !slices.Contains(ids, "beta_ops") {
		t.Fatalf("project_list IDs = %v, want alpha-research and beta_ops", ids)
	}

	// project_update updates description and manager_settings without losing existing fields.
	updRes := callProjectTool(t, e.s, "server", "conv_lead_a", projectUpdateTool, map[string]any{
		"id":          "beta_ops",
		"description": "Updated operations track",
		"scope":       "Release and monitoring",
	})
	if updRes.IsError {
		t.Fatalf("project_update failed: %s", updRes.Content[0].Text)
	}
	var updated assistantwire.ProjectRecord
	if err := json.Unmarshal([]byte(updRes.Content[0].Text), &updated); err != nil {
		t.Fatalf("decode project_update: %v", err)
	}
	if updated.Description != "Updated operations track" || updated.Scope != "Release and monitoring" ||
		updated.ManagerSettings == nil || updated.ManagerSettings.PoolID != "neon" {
		t.Fatalf("project_update = %+v", updated)
	}
}

func TestProjectToolsRejectWorkerSideGuestAndOutsideSessions(t *testing.T) {
	ctx := t.Context()
	e := treeEnv(t)

	// Configure a background supervisor, a guest session, and an outside/reporting direction.
	setSettings(t, e.s, func(cfg *Settings) {
		cfg.BackgroundSupervisor = "conv_bg"
		cfg.BackgroundSupervisorMachineID = "server"
		cfg.Leaders = append(cfg.Leaders, "conv_outside")
	})
	e.s.directions.mu.Lock()
	e.s.directions.m["conv_outside"] = &direction{
		Name:      "External Partner",
		MachineID: "server",
		Outside:   &directionOutside{MachineID: "server", SessionID: "agent_ext"},
	}
	e.s.directions.mu.Unlock()
	if err := e.s.guestPut(ctx, "conv_guest", &guestConv{MachineID: "server"}); err != nil {
		t.Fatal(err)
	}

	// 1. Non-assistant worker calling via mcpCall is rejected as unknown tool.
	workerRes := e.s.mcpCall(ctx, "server", "worker_1", projectCreateTool, json.RawMessage(`{"name":"Sneaky"}`), false)
	if !workerRes.IsError || !strings.Contains(workerRes.Content[0].Text, "unknown tool") {
		t.Fatalf("worker mcpCall should be rejected, got: %+v", workerRes)
	}

	// 2. Direct Tool calls from worker, ordinary side chat, background supervisor, guest, and outside direction are denied.
	for _, tc := range []struct {
		label   string
		session string
	}{
		{"worker", "worker_1"},
		{"ordinary side chat", "conv_side"},
		{"background supervisor", "conv_bg"},
		{"guest session", "conv_guest"},
		{"outside direction", "conv_outside"},
		{"empty session", ""},
	} {
		for _, toolName := range projectToolNames {
			args := map[string]any{}
			if toolName == projectCreateTool {
				args["name"] = "Denied Project"
			} else if toolName == projectUpdateTool {
				args["id"] = "alpha"
				args["description"] = "nope"
			}
			res := callProjectTool(t, e.s, "server", tc.session, toolName, args)
			if !res.IsError {
				t.Fatalf("%s unexpectedly succeeded calling %s: %+v", tc.label, toolName, res)
			}
		}
		if got := e.s.ToolsFor(ctx, "server", tc.session); hasToolNamed(got, projectCreateTool) {
			t.Fatalf("%s unexpectedly discovered %s", tc.label, projectCreateTool)
		}
	}
}

func TestLeaderIssueCreateWithPersonaProjectAndRuntimeAlias(t *testing.T) {
	ctx := t.Context()
	e := treeEnv(t)

	// Create a Persona project via project_create (not in KB).
	createRes := callProjectTool(t, e.s, "server", treeMain, projectCreateTool, map[string]any{
		"id":   "quant_lab",
		"name": "Quant Lab",
		"manager_settings": map[string]any{
			"pool_id": "neon",
		},
	})
	if createRes.IsError {
		t.Fatalf("project_create failed: %s", createRes.Content[0].Text)
	}
	var proj assistantwire.ProjectRecord
	if err := json.Unmarshal([]byte(createRes.Content[0].Text), &proj); err != nil {
		t.Fatal(err)
	}
	leaderID := proj.MasterDirectionID.String()

	// The project's leader creates an Issue (todo_create) explicitly referencing the Persona project ID.
	out, err := runJSON(t, e.s, leaderID, "todo_create", map[string]any{
		"title":    "Build backtest harness",
		"notes":    "Support daily and intraday bars",
		"priority": "high",
		"project":  "quant_lab",
	})
	if err != nil {
		t.Fatalf("leader todo_create with Persona project failed: %v", err)
	}
	if !strings.Contains(out, "Created under your direction") {
		t.Fatalf("unexpected todo_create output: %s", out)
	}
	td := mustTodo(t, e.s, "Build backtest harness")
	if td.Project != "quant_lab" {
		t.Fatalf("td.Project = %q, want quant_lab", td.Project)
	}
	if td.Origin != leaderID || td.DirectionID != leaderID {
		t.Fatalf("td origin/direction = (%q, %q), want %q", td.Origin, td.DirectionID, leaderID)
	}
	if td.Supervision == nil || td.Supervision.Supervisor != leaderID {
		t.Fatalf("td.Supervision = %+v, want supervisor %q", td.Supervision, leaderID)
	}

	// Register a runtime session alias for the project leader and verify:
	// 1. toolVisibilityRole classifies it as ToolRoleLeader
	// 2. todo_create records canonical direction ID as Origin/DirectionID/Supervisor
	// 3. todo_complete completes its own unassigned todo directly without cross-session card
	const runtimeAlias = "proc_runtime_quant_1"
	e.s.directions.runtimeLeaders.Store(runtimeAlias, leaderID)
	role, known := e.s.toolVisibilityRole(ctx, "server", runtimeAlias)
	if !known || role != assistantwire.ToolRoleLeader {
		t.Fatalf("toolVisibilityRole(runtimeAlias) = (%q, %v), want (%q, true)", role, known, assistantwire.ToolRoleLeader)
	}

	aliasOut, err := runJSON(t, e.s, runtimeAlias, "todo_create", map[string]any{
		"title":   "Add Sharpe ratio metric",
		"project": "Quant Lab",
	})
	if err != nil {
		t.Fatalf("runtime-alias leader todo_create failed: %v", err)
	}
	if !strings.Contains(aliasOut, "Created under your direction") {
		t.Fatalf("unexpected alias todo_create output: %s", aliasOut)
	}
	tdAlias := mustTodo(t, e.s, "Add Sharpe ratio metric")
	if tdAlias.Project != "quant_lab" || tdAlias.Origin != leaderID || tdAlias.DirectionID != leaderID {
		t.Fatalf("alias todo = %+v, want project=quant_lab origin/direction=%q", tdAlias, leaderID)
	}
	if e.s.todoCompleteNeedsConfirm(ctx, tdAlias, runtimeAlias) {
		t.Fatal("runtime-alias leader should not require cross-session confirmation to complete its own unassigned todo")
	}

	// todo_update can also link an existing todo to the Persona project.
	plainOut, err := runJSON(t, e.s, treeMain, "todo_create", map[string]any{"title": "Unfiled task"})
	if err != nil {
		t.Fatalf("main todo_create failed: %v (%s)", err, plainOut)
	}
	plain := mustTodo(t, e.s, "Unfiled task")
	if _, err := runJSON(t, e.s, leaderID, "todo_update", map[string]any{
		"id":      plain.ID,
		"project": "quant_lab",
	}); err != nil {
		t.Fatalf("leader todo_update with Persona project failed: %v", err)
	}
	updatedPlain, _ := e.s.todoNow(plain.ID)
	if updatedPlain.Project != "quant_lab" {
		t.Fatalf("updatedPlain.Project = %q, want quant_lab", updatedPlain.Project)
	}
}

func TestProjectToolsApprovalMirrorClassification(t *testing.T) {
	e := treeEnv(t)
	ctx := t.Context()
	for _, readTool := range []string{projectListTool, projectStreamListTool} {
		if !approvalMirrorKnownReadTool(readTool) {
			t.Fatalf("%s must be classified as a known read tool for approval mirror", readTool)
		}
	}
	for _, writeTool := range []string{projectCreateTool, projectUpdateTool, projectStreamCreateTool, projectStreamUpdateTool} {
		if approvalMirrorKnownReadTool(writeTool) {
			t.Fatalf("%s must not be classified as read-only", writeTool)
		}
		if !e.s.approvalMirrorToolAllowed(ctx, proto.Interaction{ToolName: writeTool}) {
			t.Fatalf("%s must be allowed in approval mirror write catalog", writeTool)
		}
	}
}

func TestProjectStreamToolsAndTodoStreamFiling(t *testing.T) {
	e := treeEnv(t)
	create := callProjectTool(t, e.s, "server", treeMain, projectCreateTool, map[string]any{"id": "quant_lab", "name": "Quant Lab"})
	if create.IsError {
		t.Fatalf("project_create: %s", create.Content[0].Text)
	}
	var proj assistantwire.ProjectRecord
	if err := json.Unmarshal([]byte(create.Content[0].Text), &proj); err != nil {
		t.Fatal(err)
	}
	leader := proj.MasterDirectionID.String()
	res := callProjectTool(t, e.s, "server", leader, projectStreamCreateTool, map[string]any{"project_id": "quant_lab", "name": "Backtests"})
	var stream assistantwire.ProjectStream
	if res.IsError || json.Unmarshal([]byte(res.Content[0].Text), &stream) != nil || stream.ProjectID != "quant_lab" {
		t.Fatalf("leader project_stream_create = %+v", res)
	}
	if res := callProjectTool(t, e.s, "server", treeMain, projectStreamListTool, map[string]any{"project_id": "Quant Lab"}); res.IsError || !strings.Contains(res.Content[0].Text, string(stream.ID)) {
		t.Fatalf("main project_stream_list = %+v", res)
	}
	if res := callProjectTool(t, e.s, "server", "conv_side", projectStreamCreateTool, map[string]any{"project_id": "quant_lab", "name": "Sneaky"}); !res.IsError {
		t.Fatalf("side chat created a stream: %+v", res)
	}
	if _, err := runJSON(t, e.s, leader, "todo_create", map[string]any{"title": "Daily bars", "project": "quant_lab", "project_stream_id": string(stream.ID)}); err != nil {
		t.Fatalf("leader todo_create with stream: %v", err)
	}
	td := mustTodo(t, e.s, "Daily bars")
	if _, err := runJSON(t, e.s, "conv_side", "todo_update", map[string]any{"id": td.ID, "project_stream_id": ""}); err == nil ||
		!strings.Contains(err.Error(), "project_stream_id") {
		t.Fatalf("side chat todo_update project_stream_id = %v", err)
	}
	board := callProjectTool(t, e.s, "server", leader, projectStreamListTool, map[string]any{"project_id": "quant_lab", "include_issues": true})
	if board.IsError || !strings.Contains(board.Content[0].Text, `"stream_id":"`+string(stream.ID)+`"`) {
		t.Fatalf("board after todo_create = %s", board.Content[0].Text)
	}
	if _, err := runJSON(t, e.s, treeMain, "todo_update", map[string]any{"id": td.ID, "project_stream_id": ""}); err != nil {
		t.Fatalf("main clears the stream: %v", err)
	}
	board = callProjectTool(t, e.s, "server", leader, projectStreamListTool, map[string]any{"project_id": "quant_lab", "include_issues": true})
	if strings.Contains(board.Content[0].Text, `"stream_id":"`+string(stream.ID)+`"`) {
		t.Fatalf("board after clearing = %s", board.Content[0].Text)
	}
}
