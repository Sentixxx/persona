package rolecapadapt_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rolecap"
	"github.com/nwverse/persona/server/internal/rolecap/rolecapadapt"
)

func TestToolClassificationCoverage(t *testing.T) {
	names := prompts.ToolNames()
	slices.Sort(names)
	frontline := restore(t, rolecapadapt.Record{Preset: "frontline"})
	counts := make(map[string]int)
	for _, name := range names {
		tool := domaintest.Ok(t, rolecapadapt.Tool(name))
		if !tool.HasClassification() {
			t.Errorf("%s has no classification rule", name)
		}
		counts[rolecapadapt.DomainWord(tool).Domain]++
		if got := rolecapadapt.ToolEffect(frontline, name, "").Effect; got != "deny" {
			t.Errorf("frontline effect for %s = %q, want deny", name, got)
		}
	}
	if exec := rolecapadapt.ExecWord(frontline).Exec; exec != "none" {
		t.Errorf("frontline execution level = %q, want none", exec)
	}
	for _, domain := range []string{"observe", "issue_manage", "project_admin", "dispatch", "personal_io", "outward", "report"} {
		t.Logf("%s: %d", domain, counts[domain])
	}
}

func TestDomainWords(t *testing.T) {
	for _, row := range []struct {
		name, word string
		classified bool
	}{
		{"project_list", "observe", true},
		{"todo_create", "issue_manage", true},
		{"project_create", "project_admin", true},
		{"task_plan", "dispatch", true},
		{"phone_x", "personal_io", true},
		{"mail_read", "personal_io", true},
		{"iphone_status", "personal_io", true},
		{"kb_update", "personal_io", true},
		{"message_send", "outward", true},
		{"agent_communication", "outward", true}, // its send action speaks outward
		{"mail_send", "outward", true},
		{"iphone_do", "outward", true},
		{"todo_workspace", "outward", true},
		{"browser_fetch_download", "outward", true},
		{"report_to_supervisor", "report", true},
		{"unknown_ext_tool", "outward", false},
		{"extension_get", "outward", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			tool := domaintest.Ok(t, rolecapadapt.Tool(row.name))
			if got := rolecapadapt.DomainWord(tool).Domain; got != row.word {
				t.Errorf("domain = %q, want %q", got, row.word)
			}
			if got := tool.HasClassification(); got != row.classified {
				t.Errorf("explicit classification = %t, want %t", got, row.classified)
			}
		})
	}
}

func TestRestorePresets(t *testing.T) {
	for _, row := range []struct {
		word   string
		preset rolecap.Preset
	}{
		{"frontline", rolecap.PresetFrontline()},
		{"global_assistant", rolecap.PresetGlobalAssistant()},
		{"project_master", rolecap.PresetProjectMaster()},
		{"dispatcher", rolecap.PresetDispatcher()},
		{"verifier", rolecap.PresetVerifier()},
		{"worker", rolecap.PresetWorker()},
		{"operator", rolecap.PresetOperator()},
	} {
		t.Run(row.word, func(t *testing.T) {
			global := restore(t, rolecapadapt.Record{Preset: row.word})
			if global != rolecap.PolicyIn(row.preset, rolecap.ScopeGlobal()) {
				t.Error("restored global policy differs from preset")
			}
			project := restore(t, rolecapadapt.Record{Preset: row.word, Project: "project-a"})
			scope := domaintest.Ok(t, rolecapadapt.ProjectScope("project-a"))
			if project != rolecap.PolicyIn(row.preset, scope) {
				t.Error("restored project policy differs from preset")
			}
		})
	}
}

func TestRestoreOverrides(t *testing.T) {
	for _, row := range []struct{ domain, tool string }{
		{"observe", "project_list"},
		{"issue_manage", "todo_create"},
		{"project_admin", "project_create"},
		{"dispatch", "agent_start"},
		{"personal_io", "mail_read"},
		{"outward", "message_send"},
		{"report", "ask_user"},
	} {
		t.Run(row.domain, func(t *testing.T) {
			for _, effect := range []string{"allow", "ask_owner", "deny"} {
				base := "frontline"
				if effect == "deny" {
					base = "global_assistant"
				}
				policy := restore(t, rolecapadapt.Record{Preset: base, Domains: map[string]string{row.domain: effect}})
				if got := rolecapadapt.ToolEffect(policy, row.tool, "").Effect; got != effect {
					t.Errorf("effect = %q, want %q", got, effect)
				}
			}
		})
	}
	for _, word := range []string{"none", "readonly", "isolated_write"} {
		base := "global_assistant"
		if word == "isolated_write" {
			base = "frontline"
		}
		policy := restore(t, rolecapadapt.Record{Preset: base, Exec: word})
		if got := rolecapadapt.ExecWord(policy).Exec; got != word {
			t.Errorf("execution level = %q, want %q", got, word)
		}
	}
}

func TestRestoreRejectsInvalidAssignments(t *testing.T) {
	for _, row := range []struct {
		name       string
		assignment rolecapadapt.Record
		want       string
	}{
		{"missing preset", rolecapadapt.Record{}, `unknown role preset ""`},
		{"unknown preset", rolecapadapt.Record{Preset: "lead"}, `unknown role preset "lead"`},
		{"invalid project", rolecapadapt.Record{Preset: "worker", Project: "my project"}, `invalid project ID "my project"`},
		{"unknown exec", rolecapadapt.Record{Preset: "worker", Exec: "write"}, `unknown execution level "write"`},
		{"unknown domain", rolecapadapt.Record{Preset: "worker", Domains: map[string]string{"unknown": "allow"}}, `unknown capability domain "unknown"`},
		{"unknown effect", rolecapadapt.Record{Preset: "worker", Domains: map[string]string{"observe": "ok"}}, `domain "observe": unknown capability effect "ok"`},
		{"empty effect", rolecapadapt.Record{Preset: "worker", Domains: map[string]string{"observe": ""}}, `domain "observe": unknown capability effect ""`},
		{"sorted errors", rolecapadapt.Record{Preset: "worker", Domains: map[string]string{"z": "bad", "dispatch": "bad"}}, `domain "dispatch": unknown capability effect "bad"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := rolecapadapt.RestorePolicy(row.assignment); err == nil || err.Error() != row.want {
				t.Errorf("error = %v, want %q", err, row.want)
			}
		})
	}
}

func TestToolEffect(t *testing.T) {
	policy := restore(t, rolecapadapt.Record{Preset: "project_master", Project: "project-a"})
	for _, row := range []struct{ tool, project, want string }{
		{"project_list", "", "allow"},
		{"project_create", "", "ask_owner"},
		{"project_list", "project-a", "allow"},
		{"project_list", "project-b", "deny"},
		{"ask_user", "project-b", "allow"},
		{"ask_user", "invalid project", "deny"},
		{"unknown_ext_tool", "", "ask_owner"},
		{"invalid tool", "", "deny"},
		{"invalid tool", "project-a", "deny"},
		{"", "", "deny"},
	} {
		if got := rolecapadapt.ToolEffect(policy, row.tool, row.project).Effect; got != row.want {
			t.Errorf("ToolEffect(%q, %q) = %q, want %q", row.tool, row.project, got, row.want)
		}
	}
}

func TestDelegationErrors(t *testing.T) {
	project := restore(t, rolecapadapt.Record{Preset: "project_master", Project: "project-a"})
	for _, row := range []struct {
		child rolecap.Policy
		part  string
	}{
		{project.WithDomain(rolecap.DomainProjectAdmin(), rolecap.EffectAllow()), "project_admin"},
		{project.WithExec(rolecap.ExecLevelIsolatedWrite()), "exec"},
		{restore(t, rolecapadapt.Record{Preset: "project_master"}), "scope"},
	} {
		err := rolecapadapt.Delegate(project, row.child)
		if err == nil || !strings.Contains(err.Error(), "delegation exceeds the parent's authority for "+row.part) {
			t.Errorf("error = %v, want English message naming %s", err, row.part)
		}
	}
	if err := rolecapadapt.Delegate(project, project); err != nil {
		t.Errorf("delegation within current authority failed: %v", err)
	}
}

func restore(t *testing.T, assignment rolecapadapt.Record) rolecap.Policy {
	t.Helper()
	policy, err := rolecapadapt.RestorePolicy(assignment)
	if err != nil {
		t.Fatalf("restore %q: %v", assignment.Preset, err)
	}
	return policy
}
