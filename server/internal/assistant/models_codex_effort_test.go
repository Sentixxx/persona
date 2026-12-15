package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskLaunchModelEffortPreflight(t *testing.T) {
	service, hub, _ := modelService(t)
	hub.launcherList = []proto.Launcher{{Name: "codex", Agent: "codex"}, {Name: "claude", Agent: "claude"}}
	saveTiers(t, service, map[string]ModelTier{
		"review": {Launcher: "codex", Model: "example-model", Effort: "max"},
		"dev":    {Launcher: "claude", Model: "example-model", Effort: "high"},
	})
	setModel(t, service, "agent.new", ModelBinding{Provider: "launcher.codex", Model: "example-model", Effort: "max"})
	ctx := context.Background()
	service.cacheLauncherModelRows(ctx, "server", "codex", []proto.AgentModel{{ID: "example-model", Default: true, Efforts: []string{"low", "medium"}}})
	service.cacheLauncherModelRows(ctx, "server", "claude", []proto.AgentModel{{ID: "example-model", Efforts: []string{"high"}}})
	for _, test := range []struct{ name, launcher, tier, effort, refused, wantLauncher, wantEffort string }{
		{name: "explicit high", launcher: "codex", effort: "high", refused: "high"},
		{name: "inherits default max", refused: "max"},
		{name: "inherits profile preset max", tier: "review", refused: "max"},
		{name: "explicit effort overrides profile", tier: "review", effort: "medium", wantLauncher: "codex", wantEffort: "medium"},
		{name: "Claude Code profile supports high", tier: "dev", wantLauncher: "claude", wantEffort: "high"},
	} {
		t.Run(test.name, func(t *testing.T) {
			task := PlanTask{Machine: "server", Launcher: test.launcher, Tier: test.tier, Effort: test.effort, Readonly: true}
			_, params, ok, err := service.resolveFitPlanTask(ctx, &task)
			if test.refused != "" {
				var refusal *launchEffortRefusal
				if !errors.As(err, &refusal) || !strings.Contains(err.Error(), test.refused) || !strings.Contains(err.Error(), "medium") {
					t.Fatalf("resolved %+v, want refusal for %s, got %v", params, test.refused, err)
				}
			} else if err != nil || !ok || params["launcher"] != test.wantLauncher || params["effort"] != test.wantEffort {
				t.Fatalf("read-only launch = %+v, error = %v", params, err)
			}
		})
	}
}

func TestDispatchEffortPreflightReadsTargetCatalog(t *testing.T) {
	service, hub, _ := modelService(t)
	hub.launcherList = []proto.Launcher{{Name: "codex", Agent: "codex"}}
	ctx := context.Background()
	service.cacheLauncherModelRows(withLauncherPurpose(ctx, "assistant"), "server", "codex", []proto.AgentModel{{ID: "example-model", Efforts: []string{"max"}}})
	hub.answerNode(assistantwire.DeviceLaunchersModels, func(machine string, raw json.RawMessage) (any, error) {
		if machine != "server" || strings.Contains(string(raw), `"assistant"`) {
			t.Errorf("wrong target %q, %s", machine, raw)
		}
		return proto.LauncherModels{Models: []proto.AgentModel{{ID: "example-model", Efforts: []string{"medium"}}}}, nil
	})
	launch := a2aLaunch{Launcher: "codex", Run: a2aRun{Launcher: "codex", Model: "example-model", Effort: "max"}}
	var refusal *launchEffortRefusal
	if err := service.dispatchStartRefusal(ctx, Device{ID: "server"}, launch); !errors.As(err, &refusal) {
		t.Fatalf("dispatch preflight = %v, want refusal with the target launcher catalog", err)
	}
	launch.Run.Effort = "medium"
	if err := service.dispatchStartRefusal(ctx, Device{ID: "server"}, launch); err != nil {
		t.Fatal(err)
	}
}

func TestUnplacedTaskEffortPreflightChecksOtherComputers(t *testing.T) {
	service, hub, _ := modelService(t)
	hub.sessions["other"] = nil
	hub.launcherList = []proto.Launcher{{Name: "codex", Agent: "codex"}}
	ctx := context.Background()
	task := PlanTask{Launcher: "codex", Model: "example-model", Effort: "max"}
	limited := []proto.AgentModel{{ID: task.Model, Efforts: []string{"medium"}}}
	service.cacheLauncherModelRows(ctx, "server", "codex", limited)
	service.cacheLauncherModelRows(ctx, "other", "codex", []proto.AgentModel{{ID: task.Model, Efforts: []string{"max"}}})
	if err := service.preflightTaskEffort(ctx, task); err != nil {
		t.Fatalf("preflight refused with another compatible computer: %v", err)
	}
	service.cacheLauncherModelRows(ctx, "other", "codex", limited)
	var refusal *launchEffortRefusal
	if err := service.preflightTaskEffort(ctx, task); !errors.As(err, &refusal) {
		t.Fatalf("preflight = %v, want refusal when every computer rules out this effort", err)
	}
}

func TestModelCodexAgentCategoryAcceptsExplicitEffort(t *testing.T) {
	s, f, _ := modelService(t)
	f.mu.Lock()
	f.launcherList = []proto.Launcher{{Name: "codex", Agent: "codex"}}
	f.mu.Unlock()
	r := modelRequest(s, http.MethodPatch, "agent.new", `{"revision":0,"provider":"launcher.codex","model":"specific","effort":"high"}`)
	if r.Code != http.StatusOK {
		t.Fatalf("save: %d %s", r.Code, r.Body.String())
	}
	ctx := context.Background()
	b, err := s.resolveModel(ctx, "agent.new")
	if err != nil || b.Provider != "launcher.codex" || b.Model != "specific" || b.Effort != "high" {
		t.Fatalf("saved binding: %+v, %v", b, err)
	}
	if inherited, err := s.resolveModel(ctx, "inbox.agent"); err != nil || inherited != b {
		t.Fatalf("child did not inherit the Agents binding: %+v, %v", inherited, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if call.Method == assistantwire.DeviceLaunchersModelCheck {
			return
		}
	}
	t.Fatal("saved binding without exercising online launcher validation")
}
