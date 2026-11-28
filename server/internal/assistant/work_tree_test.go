package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestWorkTreeHierarchyAggregationResourcesAndPerMachineCwd(t *testing.T) {
	s, f, _ := modelService(t)
	mux := http.Handler(s)
	ctx := context.Background()

	f.devices = []Device{
		{ID: "devbox-1", Name: "DevBox 1", Online: true, Home: "/home/dev"},
		{ID: "mac-studio", Name: "Mac Studio", Online: true, Home: "/Users/dev"},
	}
	if err := s.store().PutSetting(ctx, launchersZshrcKey, map[string][]proto.Launcher{
		"devbox-1":   {{Name: "claude", Agent: "claude"}, {Name: "codex", Agent: "codex"}},
		"mac-studio": {{Name: "claude", Agent: "claude"}},
	}); err != nil {
		t.Fatal(err)
	}
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/topology", `{
		"zones": [
			{"id": "corp-lan", "name": "Corp LAN", "machines": ["devbox-1"]},
			{"id": "personal-mac", "name": "Personal Mac", "machines": ["mac-studio"]}
		]
	}`); code != 200 {
		t.Fatalf("seed topology: %d %s", code, raw)
	}
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/claude-local", `{
		"name": "Claude Local",
		"kind": "node",
		"member_mode": "auto_matching",
		"spec": {"runtime": "claude", "channel": "native:claude", "model": "claude-sonnet-4-6"}
	}`); code != 200 {
		t.Fatalf("seed pool: %d %s", code, raw)
	}

	// 1. Create Project owning its topology placement & per-machine working directories.
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/work/projects/persona", `{
		"name": "Persona Core",
		"repo": "github.com/nwverse/persona",
		"zone": "corp-lan",
		"machine_dirs": {
			"devbox-1": "/data00/work/persona",
			"mac-studio": "/Users/dev/code/persona"
		},
		"default_pool": "claude-local"
	}`); code != 200 {
		t.Fatalf("PUT project: %d %s", code, raw)
	}

	// 2. Create parent + child Issues inside Project.
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/work/issues/exec-pools", `{
		"project": "persona",
		"title": "Execution Pool Refactor",
		"status": "in_progress"
	}`); code != 200 {
		t.Fatalf("PUT issue: %d %s", code, raw)
	}
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/work/issues/exec-pools-ui", `{
		"project": "persona",
		"parent": "exec-pools",
		"title": "Core Panel UI",
		"status": "open"
	}`); code != 200 {
		t.Fatalf("PUT child issue: %d %s", code, raw)
	}

	// 3. Create one direct Session under Project (no Issue) and one Session aggregated under Issue.
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/work/sessions/sess-direct", `{
		"project": "persona",
		"title": "Investigate CI slow tests",
		"machine": "devbox-1",
		"runtime": "claude",
		"model": "claude-sonnet-4-6"
	}`); code != 200 {
		t.Fatalf("PUT direct session: %d %s", code, raw)
	}
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/work/sessions/sess-backend", `{
		"project": "persona",
		"issue": "exec-pools",
		"title": "Backend pool resolver",
		"machine": "devbox-1",
		"runtime": "claude",
		"model": "claude-sonnet-4-6"
	}`); code != 200 {
		t.Fatalf("PUT issue session: %d %s", code, raw)
	}

	// 4. Attach polymorphic Resources (doc on project, MR on issue, branch+MR on session).
	for _, tc := range []struct {
		id   string
		body string
	}{
		{"res-arch", `{"target_kind":"project","target_ref":"persona","kind":"doc","title":"Architecture RFC","url":"https://docs.example.com/rfc"}`},
		{"res-pr", `{"target_kind":"session","target_ref":"sess-backend","kind":"mr","title":"PR #17648 Execution Pools","url":"https://github.com/nwverse/persona/pull/17648","status":"open"}`},
		{"res-issue-doc", `{"target_kind":"issue","target_ref":"exec-pools","kind":"doc","title":"Rollout Plan","url":"https://docs.example.com/rollout"}`},
	} {
		if code, raw := launcherCall(t, mux, "PUT", "/api/v1/work/resources/"+tc.id, tc.body); code != 200 {
			t.Fatalf("PUT resource %s: %d %s", tc.id, code, raw)
		}
	}

	// 5. Verify GET /api/v1/work/tree returns the full tree.
	code, body := launcherCall(t, mux, "GET", "/api/v1/work/tree", "")
	if code != 200 {
		t.Fatalf("GET work/tree = %d %s", code, body)
	}
	var tree proto.WorkTreeView
	if err := json.Unmarshal([]byte(body), &tree); err != nil {
		t.Fatal(err)
	}
	if len(tree.Projects) != 1 || len(tree.Issues) != 2 || len(tree.Sessions) != 2 || len(tree.Resources) != 3 {
		t.Fatalf("unexpected tree counts: %+v", tree)
	}

	// 6. Deleting an Issue detaches its sessions back to direct-under-Project (never deletes sessions!).
	if code, raw := launcherCall(t, mux, "DELETE", "/api/v1/work/issues/exec-pools", ""); code != 200 {
		t.Fatalf("DELETE issue = %d %s", code, raw)
	}
	code, body = launcherCall(t, mux, "GET", "/api/v1/work/tree", "")
	tree = proto.WorkTreeView{}
	if err := json.Unmarshal([]byte(body), &tree); err != nil {
		t.Fatal(err)
	}
	if len(tree.Sessions) != 2 {
		t.Fatalf("sessions must survive issue deletion: %+v", tree.Sessions)
	}
	for _, sess := range tree.Sessions {
		if sess.Issue != "" || sess.Project != "persona" {
			t.Fatalf("session after issue delete = %+v", sess)
		}
	}

	// 7. Pool resolve with project="persona" uses Project.MachineDirs to pick per-machine ResolvedCwd!
	code, body = launcherCall(t, mux, "POST", "/api/v1/execution/pools/resolve", `{"pool":"claude-local","project":"persona","sticky_machine":"mac-studio"}`)
	var res proto.ExecutionPoolResolveResult
	if err := json.Unmarshal([]byte(body), &res); err != nil || code != 200 {
		t.Fatalf("resolve project mac-studio = %d %s", code, body)
	}
	if res.Machine != "mac-studio" || res.ResolvedCwd != "/Users/dev/code/persona" {
		t.Fatalf("resolved mac-studio cwd = %q (machine=%q), want /Users/dev/code/persona", res.ResolvedCwd, res.Machine)
	}
	// Cross-machine cwd translation via applyTaskPool: passing devbox-1's path resolves to mac-studio's path when routed there.
	task := PlanTask{Pool: "claude-local", Machine: "mac-studio", Cwd: "/data00/work/persona"}
	if err := s.applyTaskPool(ctx, &task); err != nil {
		t.Fatalf("applyTaskPool cross-machine cwd: %v", err)
	}
	if task.Cwd != "/Users/dev/code/persona" {
		t.Fatalf("applyTaskPool translated cwd = %q, want /Users/dev/code/persona", task.Cwd)
	}
}
