package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func newFakeHubServer(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var calls []string
	ctxPct := 42
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/sessions/tree", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		resp := sessionTreeListResponse{
			Counts: sessionTreeListCounts{
				Total:     2,
				Active:    1,
				Running:   1,
				Attention: 1,
				NeedsYou:  1,
				Trees:     1,
			},
			Trees: []sessionTreeView{
				{
					Node: sessionTreeNode{
						MachineID: "mac-studio",
						SessionID: "root-1",
						Title:     "Refactor Kernel",
						TodoID:    "todo-42",
						State:     "active",
					},
					Projection: &sessionTreeProjection{
						Status:               "working",
						Title:                "Refactor Kernel",
						ProjectName:          "persona",
						Branch:               "feat/ncs-kernel",
						Model:                "claude-sonnet",
						Host:                 "mac-studio",
						ContextPct:           &ctxPct,
						EffectiveDefaultPool: "fast-code",
					},
					Children: []sessionTreeView{
						{
							Node: sessionTreeNode{
								MachineID:  "linux-box",
								SessionID:  "child-1",
								Title:      "Run Storage Tests",
								State:      "hibernated",
								Hibernated: true,
							},
							Projection: &sessionTreeProjection{
								Status:     "needs_you",
								Title:      "Run Storage Tests",
								Host:       "linux-box",
								Hibernated: true,
							},
						},
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc("POST /api/v1/sessions/tree/resume", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("POST /api/v1/sessions/tree/cancel", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("GET /api/v1/execution/pools", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		resp := executionPoolCatalogView{
			Revision: 7,
			Pools: []executionPoolView{
				{
					ID:             "fast-code",
					Name:           "Fast Code",
					Kind:           "cli",
					Strategy:       "least_loaded",
					Description:    "Primary coding pool",
					ReadyMachines:  []string{"mac-studio", "linux-box"},
					ActiveTasks:    2,
					AvailableSlots: 4,
				},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc("GET /api/v1/execution/topology", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		resp := executionTopologyView{
			Revision: 3,
			Zones: []executionTopologyZone{
				{ID: "office", Name: "Office LAN", Machines: []string{"mac-studio", "linux-box"}},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc("POST /api/v1/execution/pools/resolve", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		resp := executionPoolResolveResult{
			PoolID:   "fast-code",
			PoolName: "Fast Code",
			Machine:  "linux-box",
			Launcher: "claude",
			Spec:     executionSpec{Agent: "claude", Model: "claude-sonnet"},
			Reason:   "selected lowest load ready machine",
			Verdict:  "ready",
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &calls
}

func checkValidView(t *testing.T, name string, v *wire.View) {
	t.Helper()
	if v == nil {
		t.Fatalf("%s: nil view", name)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("%s: wire.CheckView failed: %v", name, err)
	}
}

func TestManifestValidJSON(t *testing.T) {
	var parsed map[string]any
	if err := json.Unmarshal(manifest, &parsed); err != nil {
		t.Fatalf("manifest JSON invalid: %v", err)
	}
	if parsed["id"] != "core-mobile-ui" {
		t.Fatalf("unexpected id: %v", parsed["id"])
	}
	clients, ok := parsed["clients"].([]any)
	if !ok || len(clients) != 3 {
		t.Fatalf("expected 3 native clients (ios/android/mac), got %v", parsed["clients"])
	}
}

func TestSessionTreeRenderDrilldownAndActions(t *testing.T) {
	srv, calls := newFakeHubServer(t)
	a := &app{api: newHTTPHubAPI(srv.URL, "test-token")}
	ctx := context.Background()

	// 1. Root render in Chinese.
	rootReq := &ext.UIRequest{UIParams: wire.UIParams{Contribution: "session-tree", Locale: "zh-Hans"}}
	rootView, err := a.renderSessionTree(ctx, rootReq)
	if err != nil {
		t.Fatalf("renderSessionTree root: %v", err)
	}
	checkValidView(t, "session-tree root", rootView)
	if rootView.Title != "会话树" {
		t.Fatalf("unexpected zh title: %q", rootView.Title)
	}

	// 2. Drill down into root-1.
	openRoot, err := a.actSessionTree(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: "session-tree",
			Locale:       "en",
			State:        rootView.State,
			Action:       actTreeOpen + "mac-studio/root-1",
		},
	})
	if err != nil {
		t.Fatalf("actSessionTree open root: %v", err)
	}
	checkValidView(t, "session-tree detail", openRoot.View)

	// Verify native deep links (persona://session/... and persona://task/...).
	var hasSessionOpen, hasTodoOpen bool
	for _, sec := range openRoot.View.Sections {
		for _, item := range sec.Items {
			if item.Action == nil {
				continue
			}
			if item.Action.Open == "persona://session/mac-studio/root-1" {
				hasSessionOpen = true
			}
			if item.Action.Open == "persona://task/todo-42" {
				hasTodoOpen = true
			}
		}
	}
	if !hasSessionOpen || !hasTodoOpen {
		t.Fatalf("expected native deep links, got session=%v todo=%v", hasSessionOpen, hasTodoOpen)
	}

	// 3. Drill down into child-1 (hibernated) and trigger resume.
	openChild, err := a.actSessionTree(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: "session-tree",
			Locale:       "en",
			State:        openRoot.View.State,
			Action:       actTreeOpen + "linux-box/child-1",
		},
	})
	if err != nil {
		t.Fatalf("actSessionTree open child: %v", err)
	}
	checkValidView(t, "session-tree child detail", openChild.View)

	resumed, err := a.actSessionTree(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: "session-tree",
			Locale:       "en",
			State:        openChild.View.State,
			Action:       actTreeResume + "linux-box/child-1",
		},
	})
	if err != nil {
		t.Fatalf("actSessionTree resume: %v", err)
	}
	checkValidView(t, "session-tree after resume", resumed.View)
	if resumed.Toast == "" {
		t.Fatalf("expected toast after resume")
	}

	// 4. Filter switch.
	filtered, err := a.actSessionTree(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: "session-tree",
			Locale:       "en",
			State:        rootView.State,
			Action:       actTreeFilter,
			Values:       map[string]string{"view": "running"},
		},
	})
	if err != nil {
		t.Fatalf("actSessionTree filter: %v", err)
	}
	checkValidView(t, "session-tree filtered", filtered.View)

	foundFilteredCall := false
	for _, c := range *calls {
		if strings.Contains(c, "/api/v1/sessions/tree?view=running") {
			foundFilteredCall = true
		}
	}
	if !foundFilteredCall {
		t.Fatalf("expected filtered hub request, calls=%v", *calls)
	}
}

func TestExecutionPoolsAndOverview(t *testing.T) {
	srv, _ := newFakeHubServer(t)
	a := &app{api: newHTTPHubAPI(srv.URL, "test-token")}
	ctx := context.Background()

	// Pools list.
	poolsView, err := a.renderExecutionPools(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{Contribution: "execution-pools", Locale: "zh-Hans"},
	})
	if err != nil {
		t.Fatalf("renderExecutionPools: %v", err)
	}
	checkValidView(t, "execution-pools list", poolsView)

	// Switch to Topology tab.
	topoRes, err := a.actExecutionPools(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: "execution-pools",
			Locale:       "zh-Hans",
			State:        poolsView.State,
			Action:       actPoolTab,
			Values:       map[string]string{"tab": "topology"},
		},
	})
	if err != nil {
		t.Fatalf("actExecutionPools topology tab: %v", err)
	}
	checkValidView(t, "execution-pools topology", topoRes.View)

	// Open pool detail & run resolve.
	detailRes, err := a.actExecutionPools(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: "execution-pools",
			Locale:       "en",
			State:        poolsView.State,
			Action:       actPoolOpen + "fast-code",
		},
	})
	if err != nil {
		t.Fatalf("actExecutionPools open pool: %v", err)
	}
	checkValidView(t, "execution-pools detail", detailRes.View)

	resolveRes, err := a.actExecutionPools(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: "execution-pools",
			Locale:       "en",
			State:        detailRes.View.State,
			Action:       actPoolResolve + "fast-code",
		},
	})
	if err != nil {
		t.Fatalf("actExecutionPools resolve: %v", err)
	}
	checkValidView(t, "execution-pools after resolve", resolveRes.View)
	if !strings.Contains(resolveRes.Toast, "linux-box") {
		t.Fatalf("expected resolved machine in toast, got %q", resolveRes.Toast)
	}

	// Overview card.
	ov, err := a.renderSessionOverview(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{Contribution: "session-overview", Locale: "zh-Hans"},
	})
	if err != nil {
		t.Fatalf("renderSessionOverview: %v", err)
	}
	checkValidView(t, "session-overview", ov)
}
