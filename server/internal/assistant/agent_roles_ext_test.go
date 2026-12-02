package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentRolesScopeVisibilityOverrideAndIssueDispatch(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	now := time.Now().UTC()

	_, err := s.updateSettings(ctx, func(v *Settings) error {
		v.MachineID = "m1"
		v.Main = "main-conv"
		v.Leaders = []string{"lead-alpha", "lead-beta"}
		return nil
	})
	if err != nil {
		t.Fatalf("updateSettings: %v", err)
	}
	f.devices = []Device{{ID: "m1", Name: "DevBox", Online: true, Reachable: true}}
	f.setSessions("m1",
		proto.Session{MachineID: "m1", SessionID: "main-conv", Assistant: true, Title: "Main", UpdatedAt: now},
		proto.Session{MachineID: "m1", SessionID: "lead-alpha", Assistant: true, Title: "Alpha Master", UpdatedAt: now},
		proto.Session{MachineID: "m1", SessionID: "lead-beta", Assistant: true, Title: "Beta Master", UpdatedAt: now},
	)
	_, err = s.SetSessionRoutingConfig(ctx, SessionRoutingConfig{
		Enabled: true,
		Projects: []RoutingProject{
			{ID: "proj-alpha", Name: "Alpha", MachineID: "m1", Folders: []string{"/work/alpha"}, MasterID: "lead-alpha", Enabled: true},
			{ID: "proj-beta", Name: "Beta", MachineID: "m1", Folders: []string{"/work/beta"}, MasterID: "lead-beta", Enabled: true},
		},
	})
	if err != nil {
		t.Fatalf("SetSessionRoutingConfig: %v", err)
	}

	// 1. Create a Project-scoped Role in Alpha that overrides built-in "Reviewer" by name and adds extra AGENTS.md + skills + MCP.
	code, createdRole := routingCall(t, s, http.MethodPost, "/api/v1/roles", "full", `{
		"id":"role_alpha_reviewer",
		"name":"Reviewer",
		"scope":"project",
		"project_id":"proj-alpha",
		"agents_md":"Alpha-only review rules: verify rate-limit headers and Go race checks.",
		"skills":["persona-dev","go-race"],
		"mcp_servers":["github","postgres-ro"],
		"workspace_mode":"shared_ro"
	}`)
	if code != http.StatusOK {
		t.Fatalf("create project role status=%d body=%v", code, createdRole)
	}

	// 2. Visibility check: Alpha sees its overridden Reviewer; Beta does NOT see Alpha's project role.
	code, alphaRoles := routingCall(t, s, http.MethodGet, "/api/v1/roles?project_id=proj-alpha", "full", "")
	if code != http.StatusOK {
		t.Fatalf("get alpha roles status=%d", code)
	}
	effAlpha, _ := alphaRoles["effective_roles"].([]any)
	foundOverride := false
	reviewerCount := 0
	for _, raw := range effAlpha {
		m, _ := raw.(map[string]any)
		if m["name"] == "Reviewer" {
			reviewerCount++
			if m["id"] == "role_alpha_reviewer" && m["scope"] == roleScopeProject {
				foundOverride = true
			}
		}
	}
	if !foundOverride || reviewerCount != 1 {
		t.Fatalf("expected Alpha project Reviewer to override global Reviewer once, got count=%d roles=%v", reviewerCount, effAlpha)
	}

	code, betaRoles := routingCall(t, s, http.MethodGet, "/api/v1/roles?project_id=proj-beta", "full", "")
	if code != http.StatusOK {
		t.Fatalf("get beta roles status=%d", code)
	}
	effBeta, _ := betaRoles["effective_roles"].([]any)
	for _, raw := range effBeta {
		m, _ := raw.(map[string]any)
		if m["id"] == "role_alpha_reviewer" {
			t.Fatalf("Alpha project-scoped role must NOT be visible in Beta: %v", effBeta)
		}
	}

	// 3. Dispatching a Beta Issue to Alpha's project-scoped Role must be rejected.
	code, betaIssueRes := routingCall(t, s, http.MethodPost, "/api/v1/projects/proj-beta/issues", "full", `{"title":"Beta audit"}`)
	if code != http.StatusOK {
		t.Fatalf("create beta issue status=%d", code)
	}
	betaIssueID := stringValue(betaIssueRes["issue"].(map[string]any)["id"])
	code, crossErr := routingCall(t, s, http.MethodPost, "/api/v1/projects/proj-beta/issues/"+betaIssueID+"/assign", "full", `{"assignee_kind":"role","role_id":"role_alpha_reviewer"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("expected 400 when assigning cross-project role, got %d body=%v", code, crossErr)
	}

	// 4. Dispatching an Alpha Issue to Alpha's Reviewer Role injects extra AGENTS.md, skills, MCP, and read-only plan mode.
	var mu sync.Mutex
	var capturedParams map[string]any
	f.answerNode(DeviceSessionStart, func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		capturedParams = p
		mu.Unlock()
		return map[string]any{
			"session": proto.Session{
				MachineID: "m1",
				SessionID: "run-role-1",
				Title:     "Audit rate limiter",
				Cwd:       "/work/alpha",
				Agent:     "codex",
			},
		}, nil
	})

	code, alphaIssueRes := routingCall(t, s, http.MethodPost, "/api/v1/projects/proj-alpha/issues", "full", `{"title":"Audit rate limiter"}`)
	if code != http.StatusOK {
		t.Fatalf("create alpha issue status=%d", code)
	}
	alphaIssueID := stringValue(alphaIssueRes["issue"].(map[string]any)["id"])
	code, assignRes := routingCall(t, s, http.MethodPost, "/api/v1/projects/proj-alpha/issues/"+alphaIssueID+"/assign", "full", `{"assignee_kind":"role","role_id":"role_alpha_reviewer"}`)
	if code != http.StatusOK {
		t.Fatalf("assign role status=%d body=%v", code, assignRes)
	}
	if assignRes["dispatch"] != "started_role_run" {
		t.Fatalf("expected started_role_run, got %v", assignRes["dispatch"])
	}

	mu.Lock()
	prompt := stringValue(capturedParams["prompt"])
	permMode := stringValue(capturedParams["permission_mode"])
	mu.Unlock()
	if !strings.Contains(prompt, "Alpha-only review rules") ||
		!strings.Contains(prompt, "Required Skills: persona-dev, go-race") ||
		!strings.Contains(prompt, "Allowed MCP Servers: github, postgres-ro") ||
		permMode != "plan" {
		t.Fatalf("unexpected role launch params: perm=%q prompt=%q", permMode, prompt)
	}
}
