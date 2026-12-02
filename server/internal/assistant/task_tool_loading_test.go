package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCoreTaskToolLoading(t *testing.T) {
	ft := newFleetTest(t)
	ft.f.hello.Assistant.MachineID = "mac"
	s := ft.s
	setSettings(t, s, func(v *Settings) {
		v.Main = "main0001"
		v.Leaders = []string{"lead0001"}
	})
	discover := func(ctx context.Context, session, revision string) ([]proto.Tool, string) {
		t.Helper()
		in, err := json.Marshal(map[string]any{"assistant": true, "session_id": session, "revision": revision})
		if err != nil {
			t.Fatal(err)
		}
		list := visibilityDiscovery(t, s, ctx, string(in))
		return list.Tools, list.Revision
	}
	setKernel := func(body string) {
		t.Helper()
		w, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "full", body)
		if w.Code != http.StatusOK {
			t.Fatalf("update Task Kernel: %d %s", w.Code, w.Body)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	before, revision := discover(ctx, "main0001", "")
	wantBefore := []string{"task_plan", "task_review", "task_scope", "todo_get", "todo_list", "todo_update"}
	if got := residentTaskToolNames(before); !slices.Equal(got, wantBefore) {
		t.Fatalf("default resident task tools = %v, want %v", got, wantBefore)
	}
	if toolListed(before, "task_get") || s.isOwnTool(ctx, "task_get") {
		t.Fatal("the Task Kernel catalog is visible with the experiment off")
	}

	setKernel(`{"tasks_kernel":true}`)
	main, next := discover(ctx, "main0001", revision)
	if next == revision {
		t.Fatal("enabling Task Kernel did not refresh discovery")
	}
	leader, _ := discover(ctx, "lead0001", "")
	want := []string{"task_get", "task_plan", "task_review"}
	for _, name := range []string{"task_create", "task_update", "task_complete", "task_reopen", "task_delete",
		"task_gates", "task_links", "task_decisions", "task_external_run"} {
		if !toolListed(main, name) || !s.isOwnTool(ctx, name) {
			t.Errorf("deferred Task Kernel tool %s is unavailable", name)
		}
	}
	for _, tools := range [][]proto.Tool{main, leader} {
		if got := residentTaskToolNames(tools); !slices.Equal(got, want) {
			t.Fatalf("resident task tools = %v, want %v", got, want)
		}
		for _, old := range before {
			if strings.HasPrefix(old.Name, "todo_") && (!toolListed(tools, old.Name) || !s.isOwnTool(ctx, old.Name)) {
				t.Errorf("legacy tool %s is unavailable", old.Name)
			}
		}
	}
	for _, name := range []string{"agent_transfer", "leader_progress", "direction_name", "ask_escalate"} {
		index := slices.IndexFunc(leader, func(tool proto.Tool) bool { return tool.Name == name })
		if index < 0 || leader[index].DeferLoading {
			t.Errorf("leader tool %s lost its eager slot", name)
		}
	}
	// Measure the actual definitions handed to the runtime, including schemas.
	beforeBytes, mainBytes := residentTaskToolBytes(t, before), residentTaskToolBytes(t, main)
	t.Logf("resident task definitions: %d -> %d JSON bytes", beforeBytes, mainBytes)
	if mainBytes >= beforeBytes {
		t.Fatalf("resident task definitions grew: %d -> %d bytes", beforeBytes, mainBytes)
	}

	// A consumer without tool discovery uses all of the same definitions.
	catalog := s.withToolLoading(ctx, "main0001", main, false)
	for i, tool := range catalog {
		if tool.DeferLoading || tool.Name != main[i].Name {
			t.Errorf("non-deferred catalog entry %d: %s (deferred=%v)", i, tool.Name, tool.DeferLoading)
		}
	}
	setSettings(t, s, func(v *Settings) { v.LoadAllTools = ptr(true) })
	full, _ := discover(ctx, "main0001", "")
	for _, tool := range full {
		if tool.DeferLoading {
			t.Errorf("load_all_tools deferred %s", tool.Name)
		}
	}
	if len(full) != len(main) || !toolListed(full, "task_get") || !toolListed(full, "todo_create") {
		t.Fatal("load_all_tools changed the visible inventory")
	}
	setSettings(t, s, func(v *Settings) { v.LoadAllTools = nil })
	setKernel(`{"tasks_kernel":false}`)
	rolledBack, _ := discover(ctx, "main0001", next)
	if toolListed(rolledBack, "task_get") || !slices.Equal(residentTaskToolNames(rolledBack), wantBefore) {
		t.Fatal("disabling Task Kernel did not restore the default catalog")
	}
}

func isResidentTaskTool(tool proto.Tool) bool {
	return !tool.DeferLoading && (strings.HasPrefix(tool.Name, "task_") ||
		strings.HasPrefix(tool.Name, "todo_") || strings.HasPrefix(tool.Name, "personal_todo_"))
}

func residentTaskToolNames(tools []proto.Tool) []string {
	var names []string
	for _, tool := range tools {
		if isResidentTaskTool(tool) {
			names = append(names, tool.Name)
		}
	}
	slices.Sort(names)
	return names
}

func residentTaskToolBytes(t *testing.T, tools []proto.Tool) int {
	t.Helper()
	var resident []proto.Tool
	for _, tool := range tools {
		if isResidentTaskTool(tool) {
			resident = append(resident, tool)
		}
	}
	raw, err := json.Marshal(resident)
	if err != nil {
		t.Fatal(err)
	}
	return len(raw)
}
