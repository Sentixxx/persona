package rolecap_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/rolecap"
)

func TestPresetMatrix(t *testing.T) {
	tools := [...]string{"project_list", "task_update", "project_create", "agent_start", "mail_read", "message_send", "ask_user"}
	allow, ask, deny := rolecap.EffectAllow(), rolecap.EffectAskOwner(), rolecap.EffectDeny()
	none, read, write := rolecap.ExecLevelNone(), rolecap.ExecLevelReadonly(), rolecap.ExecLevelIsolatedWrite()
	for _, row := range []struct {
		name    string
		preset  rolecap.Preset
		effects [len(tools)]rolecap.Effect
		exec    rolecap.ExecLevel
	}{
		{"frontline", rolecap.PresetFrontline(), [len(tools)]rolecap.Effect{deny, deny, deny, deny, deny, deny, deny}, none},
		{"global_assistant", rolecap.PresetGlobalAssistant(), [len(tools)]rolecap.Effect{allow, allow, allow, allow, allow, ask, allow}, write},
		{"project_master", rolecap.PresetProjectMaster(), [len(tools)]rolecap.Effect{allow, allow, ask, allow, deny, ask, allow}, read},
		{"dispatcher", rolecap.PresetDispatcher(), [len(tools)]rolecap.Effect{allow, allow, deny, allow, deny, deny, allow}, read},
		{"verifier", rolecap.PresetVerifier(), [len(tools)]rolecap.Effect{allow, deny, deny, deny, deny, deny, allow}, read},
		{"worker", rolecap.PresetWorker(), [len(tools)]rolecap.Effect{allow, deny, deny, deny, deny, deny, allow}, write},
		{"operator", rolecap.PresetOperator(), [len(tools)]rolecap.Effect{allow, allow, ask, ask, deny, ask, allow}, write},
	} {
		t.Run(row.name, func(t *testing.T) {
			global := rolecap.ScopeGlobal()
			project := projectScope(t, "p")
			for _, scope := range []rolecap.Scope{global, project} {
				policy := rolecap.PolicyIn(row.preset, scope)
				for index, name := range tools {
					tool := domaintest.Ok(t, rolecap.ParseTool(name))
					if got := rolecap.Decide(policy, tool, scope); got != row.effects[index] {
						t.Errorf("%s = %v, want %v", name, got, row.effects[index])
					}
					if got := rolecap.DecideHere(policy, tool); got != row.effects[index] {
						t.Errorf("DecideHere(%s) = %v, want %v", name, got, row.effects[index])
					}
				}
				for _, limit := range []rolecap.ExecLevel{none, read, write} {
					if got := policy.ExecAtMost(limit); got != row.exec.AtMost(limit) {
						t.Errorf("ExecAtMost(%v) = %t, want execution level %v", limit, got, row.exec)
					}
				}
				if policy.AllowsRead() != row.exec.AllowsRead() || policy.AllowsWrite() != row.exec.AllowsWrite() {
					t.Errorf("read=%t, write=%t, want execution level %v", policy.AllowsRead(), policy.AllowsWrite(), row.exec)
				}
			}
		})
	}
}

func TestEffectAndExecOrder(t *testing.T) {
	effects := []rolecap.Effect{rolecap.EffectDeny(), rolecap.EffectAskOwner(), rolecap.EffectAllow()}
	for index, effect := range effects {
		if effect.IsDeny() != (index == 0) || effect.IsAskOwner() != (index == 1) || effect.IsAllow() != (index == 2) {
			t.Errorf("effect %d has incorrect predicates", index)
		}
		for otherIndex, other := range effects {
			if effect.AtMost(other) != (index <= otherIndex) || effect.Meet(other) != effects[min(index, otherIndex)] {
				t.Errorf("incorrect effect order for %d and %d", index, otherIndex)
			}
		}
	}
	levels := []rolecap.ExecLevel{rolecap.ExecLevelNone(), rolecap.ExecLevelReadonly(), rolecap.ExecLevelIsolatedWrite()}
	for index, level := range levels {
		if level.AllowsRead() != (index > 0) || level.AllowsWrite() != (index == 2) {
			t.Errorf("execution level %d has incorrect predicates", index)
		}
		for otherIndex, other := range levels {
			if level.AtMost(other) != (index <= otherIndex) || level.Meet(other) != levels[min(index, otherIndex)] {
				t.Errorf("incorrect execution order for %d and %d", index, otherIndex)
			}
		}
	}
}

func TestScopeCovers(t *testing.T) {
	global := rolecap.ScopeGlobal()
	first, second := projectScope(t, "p"), projectScope(t, "q")
	scopes := []rolecap.Scope{global, first, second}
	for index, scope := range scopes {
		for targetIndex, target := range scopes {
			if want := index == 0 || index == targetIndex; scope.Covers(target) != want {
				t.Errorf("scope %d covering target %d = %t, want %t", index, targetIndex, scope.Covers(target), want)
			}
		}
	}
	if !first.Covers(projectScope(t, "p")) {
		t.Fatal("separately parsed IDs for the same project must be equivalent")
	}
}

func TestScopedDecisions(t *testing.T) {
	first, second := projectScope(t, "p"), projectScope(t, "q")
	policy := rolecap.PolicyIn(rolecap.PresetGlobalAssistant(), first).
		WithDomain(rolecap.DomainReport(), rolecap.EffectAskOwner())
	for _, target := range []rolecap.Scope{second, rolecap.ScopeGlobal()} {
		for _, name := range []string{"project_list", "task_update", "project_create", "agent_start", "phone_status", "message_send"} {
			assertDecision(t, policy, target, name, rolecap.EffectDeny())
		}
		assertDecision(t, policy, target, "report_to_supervisor", rolecap.EffectAskOwner())
	}
	assertDecision(t, policy, first, "agent_start", rolecap.EffectAllow())
	assertDecision(t, policy, first, "unknown_ext_tool", rolecap.EffectAskOwner())
}

func TestDelegate(t *testing.T) {
	global := rolecap.ScopeGlobal()
	first, second := projectScope(t, "p"), projectScope(t, "q")
	assistant := rolecap.PolicyIn(rolecap.PresetGlobalAssistant(), global)
	for _, preset := range []rolecap.Preset{
		rolecap.PresetFrontline(), rolecap.PresetGlobalAssistant(), rolecap.PresetProjectMaster(),
		rolecap.PresetDispatcher(), rolecap.PresetVerifier(), rolecap.PresetWorker(), rolecap.PresetOperator(),
	} {
		for _, scope := range []rolecap.Scope{global, first} {
			child := rolecap.PolicyIn(preset, scope)
			if got := domaintest.Ok(t, rolecap.Delegate(assistant, child)); got != child {
				t.Error("delegating a preset changed the child")
			}
			frontline := rolecap.PolicyIn(rolecap.PresetFrontline(), scope)
			if got := domaintest.Ok(t, rolecap.Delegate(child, frontline)); got != frontline {
				t.Error("delegating frontline changed the child")
			}
		}
	}
	worker := rolecap.PolicyIn(rolecap.PresetWorker(), global)
	master := rolecap.PolicyIn(rolecap.PresetProjectMaster(), first)
	for _, row := range []struct {
		name          string
		parent, child rolecap.Policy
		part          string
	}{
		{"worker to global assistant", worker, assistant, "issue_manage"},
		{"project to global", master, rolecap.PolicyIn(rolecap.PresetProjectMaster(), global), "scope"},
		{"project to other project", master, rolecap.PolicyIn(rolecap.PresetProjectMaster(), second), "scope"},
		{"domain override", master, master.WithDomain(rolecap.DomainProjectAdmin(), rolecap.EffectAllow()), "project_admin"},
		{"exec override", master, master.WithExec(rolecap.ExecLevelIsolatedWrite()), "exec"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got, want := domaintest.Fails(t, rolecap.Delegate(row.parent, row.child)), "refused rolecap.escalation."+row.part; got != want {
				t.Fatalf("delegation failure = %q, want %q", got, want)
			}
		})
	}
}

func TestPolicyMeet(t *testing.T) {
	global := rolecap.ScopeGlobal()
	first, second := projectScope(t, "p"), projectScope(t, "q")
	operator := rolecap.PolicyIn(rolecap.PresetOperator(), first)
	verifier := rolecap.PolicyIn(rolecap.PresetVerifier(), global)
	want := rolecap.PolicyIn(rolecap.PresetVerifier(), first)
	for _, result := range []rolecap.Policy{
		operator.Meet(verifier),
		verifier.Meet(operator),
		operator.Meet(want),
	} {
		if result != want {
			t.Error("meet did not retain the narrower scope and the stricter capabilities")
		}
	}
	other := rolecap.PolicyIn(rolecap.PresetGlobalAssistant(), second)
	if got := operator.Meet(other); got != rolecap.PolicyIn(rolecap.PresetFrontline(), first) {
		t.Error("disjoint projects must deny all capabilities within the receiver's scope")
	}
	if got := other.Meet(operator); got != rolecap.PolicyIn(rolecap.PresetFrontline(), second) {
		t.Error("reversing disjoint projects must retain the new receiver's scope")
	}
	assertDecision(t, operator, first, "agent_start", rolecap.EffectAskOwner())
	assertDecision(t, verifier, second, "project_list", rolecap.EffectAllow())
}

func TestParsers(t *testing.T) {
	for _, value := range []string{"", " ", "one two", "leading\t", "two\u00a0words"} {
		if got := domaintest.Fails(t, rolecap.ParseProjectID(value)); got != "invalid rolecap.project.invalid project" {
			t.Errorf("project %q returned %q", value, got)
		}
	}
	for _, value := range []string{"", "one two", "pipe|", "slash/", "mcp:tool", "café", "name\n"} {
		if got := domaintest.Fails(t, rolecap.ParseTool(value)); got != "invalid rolecap.tool.invalid tool" {
			t.Errorf("tool %q returned %q", value, got)
		}
	}
	tool := domaintest.Ok(t, rolecap.ParseTool("Ab0._-Z"))
	if tool.HasClassification() || !rolecap.ClassifyTool(tool).IsOutward() {
		t.Fatal("valid extension tool must use the outward fallback")
	}
}

func TestZeroValuesAreDefects(t *testing.T) {
	var domain rolecap.Domain
	var effect rolecap.Effect
	var exec rolecap.ExecLevel
	var preset rolecap.Preset
	var project rolecap.ProjectID
	var scope rolecap.Scope
	var policy rolecap.Policy
	var tool rolecap.Tool
	for _, row := range []struct {
		name string
		call func()
	}{
		{"domain", func() { domain.IsObserve() }},
		{"effect", func() { effect.IsDeny() }},
		{"exec level", func() { exec.AllowsRead() }},
		{"preset", func() { rolecap.PolicyIn(preset, rolecap.ScopeGlobal()) }},
		{"project", func() { rolecap.ScopeProject(project) }},
		{"scope", func() { rolecap.ScopeGlobal().Covers(scope) }},
		{"policy", func() { policy.AllowsRead() }},
		{"tool", func() { rolecap.ClassifyTool(tool) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			defer func() {
				if caught := recover(); caught == nil {
					t.Error("want a defect")
				} else if _, ok := caught.(defect.Defect); !ok {
					t.Errorf("want a defect, got %v", caught)
				}
			}()
			row.call()
		})
	}
}

func projectScope(t *testing.T, id string) rolecap.Scope {
	t.Helper()
	return rolecap.ScopeProject(domaintest.Ok(t, rolecap.ParseProjectID(id)))
}

func assertDecision(t *testing.T, policy rolecap.Policy, scope rolecap.Scope, name string, want rolecap.Effect) {
	t.Helper()
	tool := domaintest.Ok(t, rolecap.ParseTool(name))
	if got := rolecap.Decide(policy, tool, scope); got != want {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}
