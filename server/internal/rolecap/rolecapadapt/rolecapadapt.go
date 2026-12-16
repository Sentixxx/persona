package rolecapadapt

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/rolecap"
)

// Record carries a stored role assignment or a rendered capability word.
// RestorePolicy uses Preset, Domains, Exec and Project. Word queries populate the field they describe.
type Record struct {
	Preset  string
	Domains map[string]string
	Exec    string
	Project string
	Domain  string
	Effect  string
	// Machines are the machine words a policy may run on (MachineWords); nil means any machine.
	Machines []string
}

// RestorePolicy restores a preset with optional domain and execution overrides.
// An empty Project means global scope. An empty Exec uses the preset's execution level.
func RestorePolicy(assignment Record) (rolecap.Policy, error) {
	var zero rolecap.Policy
	preset, err := parsePreset(assignment.Preset)
	if err != nil {
		return zero, err
	}
	scope := rolecap.ScopeGlobal()
	if assignment.Project != "" {
		project, failure := outcome.Unpack(ProjectScope(assignment.Project))
		if failure != nil {
			return zero, fmt.Errorf("invalid project ID %q", assignment.Project)
		}
		scope = project
	}
	policy := rolecap.PolicyIn(preset, scope)
	for _, word := range slices.Sorted(maps.Keys(assignment.Domains)) {
		domain, err := parseDomain(word)
		if err != nil {
			return zero, err
		}
		effect, err := parseEffect(assignment.Domains[word])
		if err != nil {
			return zero, fmt.Errorf("domain %q: %w", word, err)
		}
		policy = policy.WithDomain(domain, effect)
	}
	if assignment.Exec != "" {
		exec, err := parseExec(assignment.Exec)
		if err != nil {
			return zero, err
		}
		policy = policy.WithExec(exec)
	}
	return policy, nil
}

// Tool parses an MCP tool name for application code.
func Tool(name string) outcome.Of[rolecap.Tool, rolecap.Fail] {
	return rolecap.ParseTool(name)
}

// ProjectScope parses the ID of a project target for application code.
func ProjectScope(id string) outcome.Of[rolecap.Scope, rolecap.Fail] {
	return outcome.Map(rolecap.ParseProjectID(id), rolecap.ScopeProject)
}

// DomainWord renders the tool's classified domain in Record.Domain.
func DomainWord(tool rolecap.Tool) Record {
	var word domainWord
	rolecap.ClassifyTool(tool).Accept(&word)
	return Record{Domain: word.word}
}

// ExecWord renders the policy's execution level in Record.Exec.
func ExecWord(policy rolecap.Policy) Record {
	switch {
	case policy.AllowsWrite():
		return Record{Exec: "isolated_write"}
	case policy.AllowsRead():
		return Record{Exec: "readonly"}
	default:
		return Record{Exec: "none"}
	}
}

// EffectWord renders the effect in Record.Effect.
func EffectWord(effect rolecap.Effect) Record {
	var word effectWord
	effect.Accept(&word)
	return Record{Effect: word.word}
}

// ToolEffect renders a tool decision in Record.Effect. An empty project uses the policy's own scope.
// Invalid tool names and project IDs yield deny.
func ToolEffect(policy rolecap.Policy, tool, project string) Record {
	name, failure := outcome.Unpack(Tool(tool))
	if failure != nil {
		return EffectWord(rolecap.EffectDeny())
	}
	if project == "" {
		return EffectWord(rolecap.DecideHere(policy, name))
	}
	target, failure := outcome.Unpack(ProjectScope(project))
	if failure != nil {
		return EffectWord(rolecap.EffectDeny())
	}
	return EffectWord(rolecap.Decide(policy, name, target))
}

// MachineEffect renders in Record.Effect whether a conversation under policy may run on machine: allow or deny.
// machine is a machine word: "local" for the hub's own machine (the application resolves it from the machine's kind,
// never from its configured id), else the machine's id. An empty or malformed word is denied.
func MachineEffect(policy rolecap.Policy, machine string) Record {
	id, failure := outcome.Unpack(rolecap.ParseMachineID(machine))
	return machineEffect(failure == nil && policy.AllowsMachine(id))
}

// PresetMachineEffect is MachineEffect for the preset named by word, before any assignment narrows it. An unknown
// preset is an error.
func PresetMachineEffect(word, machine string) (Record, error) {
	preset, err := parsePreset(word)
	if err != nil {
		return Record{}, err
	}
	id, failure := outcome.Unpack(rolecap.ParseMachineID(machine))
	return machineEffect(failure == nil && preset.AllowsMachine(id)), nil
}

func machineEffect(allowed bool) Record {
	if allowed {
		return EffectWord(rolecap.EffectAllow())
	}
	return EffectWord(rolecap.EffectDeny())
}

// MachineWords renders the machines policy may run on in Record.Machines: nil for any machine.
func MachineWords(policy rolecap.Policy) Record {
	if policy.AnyMachine() {
		return Record{}
	}
	return Record{Machines: []string{"local"}} // the only bound: rolecap.MachineIDLocal
}

// Delegate reports an error when the child exceeds the parent's authority.
func Delegate(parent, child rolecap.Policy) error {
	return outcome.Fold(rolecap.Delegate(parent, child), delegationError, func(rolecap.Policy) error { return nil })
}

func delegationError(failure rolecap.Fail) error {
	var detail failureWord
	failure.Accept(&detail)
	return fmt.Errorf("delegation exceeds the parent's authority for %s", detail.word)
}

type failureWord struct{ word string }

func (w *failureWord) VisitInvalid(_ fail.Code, part fail.Part) { w.word = part.Wire() }
func (w *failureWord) VisitRefused(code fail.Code) {
	w.word = strings.TrimPrefix(code.Wire(), "rolecap.escalation.")
}
func (w *failureWord) VisitMissing(code fail.Code)  { w.word = code.Wire() }
func (w *failureWord) VisitConflict(code fail.Code) { w.word = code.Wire() }

type domainWord struct{ word string }

func (w *domainWord) VisitObserve()      { w.word = "observe" }
func (w *domainWord) VisitIssueManage()  { w.word = "issue_manage" }
func (w *domainWord) VisitProjectAdmin() { w.word = "project_admin" }
func (w *domainWord) VisitDispatch()     { w.word = "dispatch" }
func (w *domainWord) VisitPersonalIO()   { w.word = "personal_io" }
func (w *domainWord) VisitOutward()      { w.word = "outward" }
func (w *domainWord) VisitReport()       { w.word = "report" }

type effectWord struct{ word string }

func (w *effectWord) VisitAllow()    { w.word = "allow" }
func (w *effectWord) VisitAskOwner() { w.word = "ask_owner" }
func (w *effectWord) VisitDeny()     { w.word = "deny" }

func parsePreset(word string) (rolecap.Preset, error) {
	switch word {
	case "frontline":
		return rolecap.PresetFrontline(), nil
	case "global_assistant":
		return rolecap.PresetGlobalAssistant(), nil
	case "project_master":
		return rolecap.PresetProjectMaster(), nil
	case "dispatcher":
		return rolecap.PresetDispatcher(), nil
	case "verifier":
		return rolecap.PresetVerifier(), nil
	case "worker":
		return rolecap.PresetWorker(), nil
	case "operator":
		return rolecap.PresetOperator(), nil
	case "deployer":
		return rolecap.PresetDeployer(), nil
	}
	var zero rolecap.Preset
	return zero, fmt.Errorf("unknown role preset %q", word)
}

func parseDomain(word string) (rolecap.Domain, error) {
	switch word {
	case "observe":
		return rolecap.DomainObserve(), nil
	case "issue_manage":
		return rolecap.DomainIssueManage(), nil
	case "project_admin":
		return rolecap.DomainProjectAdmin(), nil
	case "dispatch":
		return rolecap.DomainDispatch(), nil
	case "personal_io":
		return rolecap.DomainPersonalIO(), nil
	case "outward":
		return rolecap.DomainOutward(), nil
	case "report":
		return rolecap.DomainReport(), nil
	}
	var zero rolecap.Domain
	return zero, fmt.Errorf("unknown capability domain %q", word)
}

func parseEffect(word string) (rolecap.Effect, error) {
	switch word {
	case "allow":
		return rolecap.EffectAllow(), nil
	case "ask_owner":
		return rolecap.EffectAskOwner(), nil
	case "deny":
		return rolecap.EffectDeny(), nil
	}
	var zero rolecap.Effect
	return zero, fmt.Errorf("unknown capability effect %q", word)
}

func parseExec(word string) (rolecap.ExecLevel, error) {
	switch word {
	case "none":
		return rolecap.ExecLevelNone(), nil
	case "readonly":
		return rolecap.ExecLevelReadonly(), nil
	case "isolated_write":
		return rolecap.ExecLevelIsolatedWrite(), nil
	}
	var zero rolecap.ExecLevel
	return zero, fmt.Errorf("unknown execution level %q", word)
}
