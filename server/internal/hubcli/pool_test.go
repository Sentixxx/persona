package hubcli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPoolCLIListShowResolve(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/execution/pools":
			_ = json.NewEncoder(w).Encode(proto.ExecutionPoolCatalogView{
				Pools: []proto.ExecutionPoolView{
					{
						ExecutionPoolConfig: proto.ExecutionPoolConfig{
							ID:   "coding",
							Name: "Coding Pool",
							Kind: proto.ExecutionPoolNode,
							Candidates: []proto.ExecutionPoolCandidate{
								{Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "claude-opus-5"}},
								{Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "claude-sonnet-5"}},
							},
						},
						ReadyMachines: []string{"devbox", "local"},
					},
					{
						ExecutionPoolConfig: proto.ExecutionPoolConfig{
							ID:   "fast-api",
							Kind: proto.ExecutionPoolAPI,
							Candidates: []proto.ExecutionPoolCandidate{
								{Spec: proto.ExecutionSpec{Channel: "gw", Model: "haiku-5"}},
							},
						},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/execution/pools/coding":
			_ = json.NewEncoder(w).Encode(proto.ExecutionPoolView{
				ExecutionPoolConfig: proto.ExecutionPoolConfig{
					ID:   "coding",
					Name: "Coding Pool",
					Kind: proto.ExecutionPoolNode,
					Candidates: []proto.ExecutionPoolCandidate{
						{Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "claude-opus-5"}},
						{Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "claude-sonnet-5"}},
					},
				},
				ReadyMachines: []string{"devbox"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/execution/pools/resolve":
			var req proto.ExecutionPoolResolveRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(proto.ExecutionPoolResolveResult{
				PoolID:    "coding",
				Kind:      proto.ExecutionPoolNode,
				Machine:   "devbox",
				Candidate: 1,
				Of:        2,
				Spec:      proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: req.SpecOverride.Model},
				Reason:    "first",
				Verdict:   proto.CombinationVerdict{Level: proto.CombinationAllowed},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Setenv(poolTokenEnv, "test-secret")

	var out bytes.Buffer
	if err := Pool(context.Background(), []string{"list", "--hub", srv.URL}, &out); err != nil {
		t.Fatalf("pool list default: %v", err)
	}
	if !strings.Contains(out.String(), "coding (Coding Pool)") || !strings.Contains(out.String(), "+1 fallback: claude-sonnet-5") || strings.Contains(out.String(), "fast-api") {
		t.Fatalf("default pool list should hide api pools:\n%s", out.String())
	}

	out.Reset()
	if err := Pool(context.Background(), []string{"list", "--hub", srv.URL, "--kind", "api"}, &out); err != nil {
		t.Fatalf("pool list api: %v", err)
	}
	if !strings.Contains(out.String(), "fast-api") || strings.Contains(out.String(), "coding (Coding Pool)") {
		t.Fatalf("pool list --kind api output:\n%s", out.String())
	}

	out.Reset()
	if err := Pool(context.Background(), []string{"list", "--hub", srv.URL, "--kind", "all"}, &out); err != nil {
		t.Fatalf("pool list all: %v", err)
	}
	if !strings.Contains(out.String(), "coding (Coding Pool)") || !strings.Contains(out.String(), "fast-api") {
		t.Fatalf("pool list --kind all output:\n%s", out.String())
	}

	out.Reset()
	if err := Pool(context.Background(), []string{"show", "--hub", srv.URL, "coding"}, &out); err != nil {
		t.Fatalf("pool show: %v", err)
	}
	if !strings.Contains(out.String(), "#1 [primary]") || !strings.Contains(out.String(), "#2 [fallback]") || !strings.Contains(out.String(), "model=claude-sonnet-5") {
		t.Fatalf("unexpected pool show output:\n%s", out.String())
	}

	out.Reset()
	if err := Pool(context.Background(), []string{"resolve", "--hub", srv.URL, "--model", "claude-sonnet-5", "coding"}, &out); err != nil {
		t.Fatalf("pool resolve: %v", err)
	}
	if !strings.Contains(out.String(), "candidate: #2 / 2") || !strings.Contains(out.String(), "model=claude-sonnet-5") {
		t.Fatalf("unexpected pool resolve output:\n%s", out.String())
	}
}
