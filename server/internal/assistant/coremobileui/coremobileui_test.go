package coremobileui

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
)

func newFakeAssistantHandler(t *testing.T) http.Handler {
	t.Helper()
	ctxPct := 35
	mux := http.NewServeMux()
	requireFull := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get(assistantwire.RoleHeader) != "full" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return false
		}
		return true
	}
	mux.HandleFunc("GET /api/v1/sessions/tree", func(w http.ResponseWriter, r *http.Request) {
		if !requireFull(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(sessionTreeListResponse{
			Counts: sessionTreeListCounts{Total: 2, Running: 1, NeedsYou: 1, Attention: 1, Trees: 1},
			Trees: []sessionTreeView{
				{
					Node: sessionTreeNode{
						MachineID: "mac-1",
						SessionID: "root-1",
						Title:     "Build Mobile UI",
						TodoID:    "todo-9",
						State:     "active",
					},
					Projection: &sessionTreeProjection{
						Status:               "working",
						Title:                "Build Mobile UI",
						ProjectName:          "persona",
						Branch:               "feat/core-mobile",
						Model:                "claude-sonnet",
						Host:                 "mac-1",
						ContextPct:           &ctxPct,
						EffectiveDefaultPool: "fast",
					},
					Children: []sessionTreeView{
						{
							Node: sessionTreeNode{
								MachineID:  "linux-1",
								SessionID:  "child-1",
								Title:      "Run Tests",
								State:      "hibernated",
								Hibernated: true,
							},
							Projection: &sessionTreeProjection{Status: "needs_you", Hibernated: true},
						},
					},
				},
			},
		})
	})
	mux.HandleFunc("POST /api/v1/sessions/tree/resume", func(w http.ResponseWriter, r *http.Request) {
		if !requireFull(w, r) {
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("GET /api/v1/projects", func(w http.ResponseWriter, r *http.Request) {
		if !requireFull(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(projectListResponse{
			Projects: []projectRecordView{
				{
					ID:          "persona",
					Name:        "Persona",
					Description: "Core platform",
					Status:      "active",
					DefaultPool: "fast",
					Signals:     projectSignalsView{Repos: []string{"nwverse/persona"}},
					Manager: &projectManagerView{
						Name:      "Persona Lead",
						MachineID: "mac-1",
						SessionID: "mgr-1",
						State:     "running",
					},
				},
			},
		})
	})
	mux.HandleFunc("GET /api/v1/projects/{id}/members", func(w http.ResponseWriter, r *http.Request) {
		if !requireFull(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(projectAssignmentPage{
			Assignments: []projectAssignmentView{
				{SubjectKind: "session", SubjectID: "mac-1/root-1", ProjectID: "persona", State: "assigned"},
				{SubjectKind: "todo", SubjectID: "todo-9", ProjectID: "persona", State: "assigned"},
			},
		})
	})
	mux.HandleFunc("GET /api/v1/projects/unsorted", func(w http.ResponseWriter, r *http.Request) {
		if !requireFull(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(projectAssignmentPage{
			Assignments: []projectAssignmentView{
				{SubjectKind: "session", SubjectID: "linux-1/s-99", State: "unsorted"},
			},
		})
	})
	mux.HandleFunc("GET /api/v1/execution/pools", func(w http.ResponseWriter, r *http.Request) {
		if !requireFull(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(executionPoolCatalogView{
			Pools: []executionPoolView{
				{
					ID:             "fast",
					Name:           "Fast Pool",
					Kind:           "cli",
					Strategy:       "least_loaded",
					ReadyMachines:  []string{"mac-1", "linux-1"},
					ActiveTasks:    1,
					AvailableSlots: 3,
				},
			},
		})
	})
	mux.HandleFunc("GET /api/v1/execution/topology", func(w http.ResponseWriter, r *http.Request) {
		if !requireFull(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(executionTopologyView{
			Zones: []executionTopologyZone{
				{ID: "home", Name: "Home LAN", Machines: []string{"mac-1", "linux-1"}},
			},
		})
	})
	mux.HandleFunc("POST /api/v1/execution/pools/resolve", func(w http.ResponseWriter, r *http.Request) {
		if !requireFull(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(executionPoolResolveResult{
			PoolID:  "fast",
			Machine: "linux-1",
			Spec:    executionSpec{Agent: "claude", Model: "claude-sonnet"},
			Reason:  "lowest load",
			Verdict: "ready",
		})
	})
	return mux
}

func TestProviderPlacesAndSurfaces(t *testing.T) {
	h := newFakeAssistantHandler(t)
	p := New(func() http.Handler { return h })
	ctx := context.Background()

	places := p.Places(ctx, i18n.ZhHans, "", wire.PlatformIos)
	if len(places) != 4 {
		t.Fatalf("expected 4 places, got %d", len(places))
	}
	if places[0].Extension != extmgr.CoreMobileExtension || places[0].Title != "会话树" {
		t.Fatalf("unexpected first place: %+v", places[0])
	}

	// 1. Session Tree root -> drill down -> resume.
	rootRes, err := p.UI(ctx, i18n.ZhHans, uiSessionTree, wire.UIRequest{})
	if err != nil || rootRes.View == nil {
		t.Fatalf("session-tree root failed: %v", err)
	}
	detailRes, err := p.UI(ctx, i18n.En, uiSessionTree, wire.UIRequest{
		State:  rootRes.View.State,
		Action: actTreeOpen + "mac-1/root-1",
	})
	if err != nil || detailRes.View == nil {
		t.Fatalf("session-tree detail failed: %v", err)
	}
	var gotChatOpen, gotTodoOpen bool
	for _, sec := range detailRes.View.Sections {
		for _, it := range sec.Items {
			if it.Action != nil && it.Action.Open == "persona://session/mac-1/root-1" {
				gotChatOpen = true
			}
			if it.Action != nil && it.Action.Open == "persona://task/todo-9" {
				gotTodoOpen = true
			}
		}
	}
	if !gotChatOpen || !gotTodoOpen {
		t.Fatalf("expected native deep links, got chat=%v todo=%v", gotChatOpen, gotTodoOpen)
	}

	// 2. Projects list -> detail -> unsorted.
	projList, err := p.UI(ctx, i18n.ZhHans, uiProjects, wire.UIRequest{})
	if err != nil || projList.View == nil {
		t.Fatalf("projects list failed: %v", err)
	}
	projDetail, err := p.UI(ctx, i18n.En, uiProjects, wire.UIRequest{
		State:  projList.View.State,
		Action: actProjOpen + "persona",
	})
	if err != nil || projDetail.View == nil {
		t.Fatalf("projects detail failed: %v", err)
	}
	var gotMgrOpen bool
	for _, sec := range projDetail.View.Sections {
		for _, it := range sec.Items {
			if it.Action != nil && it.Action.Open == "persona://session/mac-1/mgr-1" {
				gotMgrOpen = true
			}
		}
	}
	if !gotMgrOpen {
		t.Fatalf("expected project manager native chat link")
	}
	if _, err := p.UI(ctx, i18n.En, uiProjects, wire.UIRequest{
		State:  projList.View.State,
		Action: actProjTab,
		Values: map[string]string{"tab": "unsorted"},
	}); err != nil {
		t.Fatalf("projects unsorted tab failed: %v", err)
	}

	// 3. Execution Pools list -> topology -> detail -> resolve.
	poolList, err := p.UI(ctx, i18n.En, uiExecutionPools, wire.UIRequest{})
	if err != nil || poolList.View == nil {
		t.Fatalf("execution-pools list failed: %v", err)
	}
	if _, err := p.UI(ctx, i18n.En, uiExecutionPools, wire.UIRequest{
		State:  poolList.View.State,
		Action: actPoolTab,
		Values: map[string]string{"tab": "topology"},
	}); err != nil {
		t.Fatalf("execution-pools topology failed: %v", err)
	}
	resolved, err := p.UI(ctx, i18n.En, uiExecutionPools, wire.UIRequest{
		State:  poolList.View.State,
		Action: actPoolResolve + "fast",
	})
	if err != nil || !strings.Contains(resolved.Toast, "linux-1") {
		t.Fatalf("execution-pools resolve failed: res=%+v err=%v", resolved, err)
	}

	// 4. Overview card.
	ov, err := p.UI(ctx, i18n.ZhHans, uiSessionOverview, wire.UIRequest{})
	if err != nil || ov.View == nil {
		t.Fatalf("session-overview failed: %v", err)
	}
}
