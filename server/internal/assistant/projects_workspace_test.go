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

func TestProjectWorkspaceListAndNoiseIsolation(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	now := time.Now().UTC()

	_, err := s.updateSettings(ctx, func(v *Settings) error {
		v.MachineID = "m1"
		v.Main = "main-conv"
		v.Leaders = []string{"lead-alpha"}
		return nil
	})
	if err != nil {
		t.Fatalf("updateSettings: %v", err)
	}
	f.devices = []Device{{ID: "m1", Name: "DevBox", Online: true, Reachable: true}}
	f.setSessions("m1",
		proto.Session{MachineID: "m1", SessionID: "main-conv", Assistant: true, Title: "Main", UpdatedAt: now},
		proto.Session{MachineID: "m1", SessionID: "lead-alpha", Assistant: true, Title: "Alpha Master", UpdatedAt: now},
		proto.Session{MachineID: "m1", SessionID: "wild-1", Cwd: "/work/alpha", Title: "Refactor auth", Status: proto.StatusIdle, UpdatedAt: now},
	)
	_, err = s.SetSessionRoutingConfig(ctx, SessionRoutingConfig{
		Enabled: true,
		Projects: []RoutingProject{
			{
				ID:          "proj-alpha",
				Name:        "Alpha",
				Description: "Alpha backend service",
				MachineID:   "m1",
				Folders:     []string{"/work/alpha"},
				MasterID:    "lead-alpha",
				Enabled:     true,
			},
		},
	})
	if err != nil {
		t.Fatalf("SetSessionRoutingConfig: %v", err)
	}

	// Background/session-created todo that was NEVER explicitly added to the Project Issue ledger.
	if _, err := s.createTaskTodo(ctx, "Noisy session todo", "auto generated", "lead-alpha", "plan-1", "proj-alpha"); err != nil {
		t.Fatalf("createTaskTodo: %v", err)
	}

	// Owner explicitly creates one Issue in Alpha.
	code, created := routingCall(t, s, http.MethodPost, "/api/v1/projects/proj-alpha/issues", "full", `{"title":"Add rate limiter","notes":"Limit per IP","done_when":["Unit tests pass"]}`)
	if code != http.StatusOK {
		t.Fatalf("create issue status=%d body=%v", code, created)
	}
	issueObj, _ := created["issue"].(map[string]any)
	if issueObj == nil || issueObj["title"] != "Add rate limiter" || issueObj["status"] != issueStatusBacklog {
		t.Fatalf("unexpected created issue: %v", created)
	}

	// GET /api/v1/projects lists Alpha + built-in General folder.
	code, listRes := routingCall(t, s, http.MethodGet, "/api/v1/projects", "full", "")
	if code != http.StatusOK {
		t.Fatalf("list projects status=%d body=%v", code, listRes)
	}
	projects, _ := listRes["projects"].([]any)
	if len(projects) != 2 {
		t.Fatalf("expected 2 project folders (Alpha + General), got %d: %v", len(projects), listRes)
	}

	// GET /api/v1/projects/proj-alpha/workspace must ONLY show the explicit Issue (not the noisy todo)
	// and must include the routed standalone session in Sessions.
	code, ws := routingCall(t, s, http.MethodGet, "/api/v1/projects/proj-alpha/workspace", "full", "")
	if code != http.StatusOK {
		t.Fatalf("workspace status=%d body=%v", code, ws)
	}
	issues, _ := ws["issues"].([]any)
	if len(issues) != 1 {
		t.Fatalf("expected exactly 1 explicit issue (noisy todo isolated), got %d: %v", len(issues), issues)
	}
	sessions, _ := ws["sessions"].([]any)
	if len(sessions) != 1 {
		t.Fatalf("expected 1 routed session in Alpha workspace, got %d: %v", len(sessions), sessions)
	}
}

func TestProjectIssueDualTrackAssignAndComment(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	now := time.Now().UTC()

	_, err := s.updateSettings(ctx, func(v *Settings) error {
		v.MachineID = "m1"
		v.Main = "main-conv"
		v.Leaders = []string{"lead-alpha"}
		return nil
	})
	if err != nil {
		t.Fatalf("updateSettings: %v", err)
	}
	f.devices = []Device{{ID: "m1", Name: "DevBox", Online: true, Reachable: true}}
	f.setSessions("m1",
		proto.Session{MachineID: "m1", SessionID: "main-conv", Assistant: true, Title: "Main", UpdatedAt: now},
		proto.Session{MachineID: "m1", SessionID: "lead-alpha", Assistant: true, Title: "Alpha Master", UpdatedAt: now},
	)

	var mu sync.Mutex
	var sentTexts []string
	var startedStarts int
	f.answerNode(DeviceAssistantSend, func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		sentTexts = append(sentTexts, stringValue(p["text"]))
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	f.answerNode(DeviceSessionStart, func(_ string, raw json.RawMessage) (any, error) {
		mu.Lock()
		startedStarts++
		mu.Unlock()
		return map[string]any{
			"session": proto.Session{
				MachineID: "m1",
				SessionID: "run-pool-1",
				Title:     "Fix login alignment",
				Cwd:       "/work/alpha",
				Agent:     "codex",
			},
		}, nil
	})

	_, err = s.SetSessionRoutingConfig(ctx, SessionRoutingConfig{
		Enabled: true,
		Projects: []RoutingProject{
			{
				ID:        "proj-alpha",
				Name:      "Alpha",
				MachineID: "m1",
				Folders:   []string{"/work/alpha"},
				MasterID:  "lead-alpha",
				Enabled:   true,
			},
		},
	})
	if err != nil {
		t.Fatalf("SetSessionRoutingConfig: %v", err)
	}

	// 1. Create Issue in Backlog.
	code, created := routingCall(t, s, http.MethodPost, "/api/v1/projects/proj-alpha/issues", "full", `{"title":"Fix login alignment","notes":"Center CTA button"}`)
	if code != http.StatusOK {
		t.Fatalf("create issue status=%d body=%v", code, created)
	}
	issueID := stringValue(created["issue"].(map[string]any)["id"])

	// 2. Assign to Project Master -> sends brief via DeviceAssistantSend & moves to in_progress.
	code, assigned := routingCall(t, s, http.MethodPost, "/api/v1/projects/proj-alpha/issues/"+issueID+"/assign", "full", `{"assignee_kind":"master"}`)
	if code != http.StatusOK {
		t.Fatalf("assign master status=%d body=%v", code, assigned)
	}
	if assigned["dispatch"] != "dispatched_to_master" {
		t.Fatalf("expected dispatched_to_master, got %v", assigned["dispatch"])
	}
	mu.Lock()
	if len(sentTexts) != 1 || !strings.Contains(sentTexts[0], "Fix login alignment") {
		mu.Unlock()
		t.Fatalf("expected brief sent to Project Master, got %v", sentTexts)
	}
	mu.Unlock()

	// 3. Comment on Master-assigned Issue -> forwards to Master and appends comment.
	code, commented := routingCall(t, s, http.MethodPost, "/api/v1/projects/proj-alpha/issues/"+issueID+"/comment", "full", `{"body":"Please also check mobile width"}`)
	if code != http.StatusOK {
		t.Fatalf("comment status=%d body=%v", code, commented)
	}
	if commented["delivered"] != "sent_to_master" {
		t.Fatalf("expected sent_to_master, got %v", commented["delivered"])
	}

	// 4. Reassign directly to Pool/Agent fast path -> starts isolated run and links it.
	code, poolAssigned := routingCall(t, s, http.MethodPost, "/api/v1/projects/proj-alpha/issues/"+issueID+"/assign", "full", `{"assignee_kind":"pool"}`)
	if code != http.StatusOK {
		t.Fatalf("assign pool status=%d body=%v", code, poolAssigned)
	}
	if poolAssigned["dispatch"] != "started_pool_run" {
		t.Fatalf("expected started_pool_run, got %v", poolAssigned["dispatch"])
	}
	mu.Lock()
	if startedStarts != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 DeviceSessionStart call, got %d", startedStarts)
	}
	mu.Unlock()

	// 5. Mark done via PATCH, then reopen to in_review.
	code, doneRes := routingCall(t, s, http.MethodPatch, "/api/v1/projects/proj-alpha/issues/"+issueID, "full", `{"status":"done"}`)
	if code != http.StatusOK {
		t.Fatalf("patch done status=%d body=%v", code, doneRes)
	}
	if doneRes["issue"].(map[string]any)["status"] != issueStatusDone {
		t.Fatalf("expected done status, got %v", doneRes["issue"])
	}
	code, reopenRes := routingCall(t, s, http.MethodPatch, "/api/v1/projects/proj-alpha/issues/"+issueID, "full", `{"status":"in_review"}`)
	if code != http.StatusOK {
		t.Fatalf("patch reopen status=%d body=%v", code, reopenRes)
	}
	if reopenRes["issue"].(map[string]any)["status"] != issueStatusInReview {
		t.Fatalf("expected in_review status, got %v", reopenRes["issue"])
	}
}

func TestProjectSessionMoveWithRememberFolderAndPromote(t *testing.T) {
	s, f := newTaskService(t)
	ctx := context.Background()
	now := time.Now().UTC()

	_, err := s.updateSettings(ctx, func(v *Settings) error {
		v.MachineID = "m1"
		v.Main = "main-conv"
		v.Leaders = []string{"lead-alpha"}
		return nil
	})
	if err != nil {
		t.Fatalf("updateSettings: %v", err)
	}
	f.devices = []Device{{ID: "m1", Name: "DevBox", Online: true, Reachable: true}}
	f.setSessions("m1",
		proto.Session{MachineID: "m1", SessionID: "main-conv", Assistant: true, Title: "Main", UpdatedAt: now},
		proto.Session{MachineID: "m1", SessionID: "lead-alpha", Assistant: true, Title: "Alpha Master", UpdatedAt: now},
		proto.Session{MachineID: "m1", SessionID: "wild-2", Cwd: "/work/alpha-extra", Title: "Investigate slow query", Status: proto.StatusIdle, UpdatedAt: now},
	)
	_, err = s.SetSessionRoutingConfig(ctx, SessionRoutingConfig{
		Enabled: true,
		Projects: []RoutingProject{
			{
				ID:        "proj-alpha",
				Name:      "Alpha",
				MachineID: "m1",
				Folders:   []string{"/work/alpha"},
				MasterID:  "lead-alpha",
				Enabled:   true,
			},
		},
	})
	if err != nil {
		t.Fatalf("SetSessionRoutingConfig: %v", err)
	}

	// Move wild-2 from General into Alpha with remember_folder: true.
	code, moveRes := routingCall(t, s, http.MethodPost, "/api/v1/projects/general/sessions/m1/wild-2/move", "full", `{"target_project_id":"proj-alpha","remember_folder":true}`)
	if code != http.StatusOK {
		t.Fatalf("move session status=%d body=%v", code, moveRes)
	}
	if moveRes["rule_added"] != true {
		t.Fatalf("expected rule_added=true, got %v", moveRes)
	}
	cfg := s.sessionRoutingConfig(ctx)
	if len(cfg.Projects[0].Folders) != 2 || cfg.Projects[0].Folders[1] != "/work/alpha-extra" {
		t.Fatalf("expected /work/alpha-extra remembered in project folders, got %v", cfg.Projects[0].Folders)
	}

	// Explicitly promote wild-2 into a tracked Issue in Alpha.
	code, promRes := routingCall(t, s, http.MethodPost, "/api/v1/projects/proj-alpha/sessions/m1/wild-2/promote", "full", `{}`)
	if code != http.StatusOK {
		t.Fatalf("promote session status=%d body=%v", code, promRes)
	}
	issueObj, _ := promRes["issue"].(map[string]any)
	if issueObj == nil || issueObj["origin"] != "promoted" || issueObj["title"] != "Investigate slow query" {
		t.Fatalf("unexpected promoted issue: %v", promRes)
	}
	runs, _ := issueObj["runs"].([]any)
	if len(runs) != 1 {
		t.Fatalf("expected promoted issue to link the session run, got %v", runs)
	}
}

func stringValue(v any) string {
	s, _ := v.(string)
	return s
}
