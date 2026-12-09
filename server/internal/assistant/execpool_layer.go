package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/execpoolhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// The execution pools module (internal/modules/execution-pools, docs/architecture/core-and-modules.md "The switch"):
// named capability pools, network topology zones, cross-machine pool resolution/reservation, task pool routing and
// pool admission caps. The core reaches it only through internal/execpoolhost; s.execPools is nil when the module is
// left out of the build (persona_without_execution_pools, persona_core_only) or switched off (the modules row), and
// then the core serves no pool or topology routes, announces no execution_pools or execution_pool_reserve capability,
// refuses pool bus methods and task pool assignments, and applies no pool admission cap while keeping any saved pool
// rows untouched.

// errPoolsOff is a pool asked for while the module is off.
var errPoolsOff = i18n.ErrEnglish("assistant-execution.err_pools_off")

// poolCapabilities are the hello capabilities only a manager with pools on announces.
var poolCapabilities = []string{assistantwire.CapabilityExecutionPools, assistantwire.CapabilityExecutionPoolReserve}

// executionPoolRoutes loads the execution pools module layer, unless the build omits it or the modules row leaves it
// off, and registers its HTTP routes in the core's order.
func (s *Service) executionPoolRoutes() {
	if l, ok := execpoolhost.New(s.moduleSwitch, execPoolHost{s}); ok {
		s.execPools = l
		l.Routes(s.handle)
	}
}

// poolsOn says whether the execution pools module is loaded.
func (s *Service) poolsOn() bool { return s.execPools != nil }

// validPoolID reports whether id is a valid execution pool identifier.
func validPoolID(id string) bool { return execpoolhost.ValidPoolID(id) }

// withPools leaves the pool capabilities out of caps when svc has no execution-pools layer (or, before construction,
// when the build omits the module).
func withPools(caps []string, svc *Service) []string {
	on := execpoolhost.InBuild(moduleswitch.Set{})
	if svc != nil {
		on = svc.poolsOn()
	}
	if on {
		return caps
	}
	return slices.DeleteFunc(caps, func(c string) bool { return slices.Contains(poolCapabilities, c) })
}

// effectiveExecutionPools returns the saved execution pools in deterministic order, or nil when the module is off.
func (s *Service) effectiveExecutionPools(ctx context.Context) []proto.ExecutionPoolConfig {
	if s.execPools == nil {
		return nil
	}
	return s.execPools.ListEffective(ctx)
}

// lookupEffectivePool finds a saved execution pool by exact ID first, then by alias.
func (s *Service) lookupEffectivePool(ctx context.Context, idOrAlias string) (proto.ExecutionPoolConfig, bool) {
	if s.execPools == nil {
		return proto.ExecutionPoolConfig{}, false
	}
	return s.execPools.Lookup(ctx, idOrAlias)
}

// resolveExecutionPool resolves a pool request to a concrete target with full diagnostics without taking a reservation.
func (s *Service) resolveExecutionPool(ctx context.Context, req proto.ExecutionPoolResolveRequest, lang i18n.Lang) (proto.ExecutionPoolResolveResult, error) {
	if s.execPools == nil {
		return proto.ExecutionPoolResolveResult{}, errPoolsOff
	}
	return s.execPools.Resolve(ctx, req, lang)
}

type poolLauncherOption struct {
	poolID  string
	name    string
	agent   string
	managed bool
}

// nodePoolLaunchersOn reports whether any saved node execution pools exist and
// returns the deduplicated launchers backed by node pools that are ready on
// machine (never API pools), walking all ordered candidates of each pool so a
// failed primary still exposes its pool's fallback candidates. When hasNodePools
// is true, dispatch fallbacks and launcher suggestions scope to pool-backed
// launchers instead of surfacing bare unmanaged machine launchers.
func (s *Service) nodePoolLaunchersOn(ctx context.Context, machine string) (launchers []poolLauncherOption, hasNodePools bool) {
	effective := s.effectiveExecutionPools(ctx)
	if len(effective) == 0 {
		return nil, false
	}
	decl := s.execDecl(ctx)
	seen := map[string]bool{}
	for _, ep := range effective {
		if ep.Kind != proto.ExecutionPoolNode {
			continue
		}
		hasNodePools = true
		if ep.MemberMode == proto.PoolMembersExplicit && !slices.Contains(ep.Machines, machine) {
			continue
		}
		cands := ep.Candidates
		if len(cands) == 0 {
			cands = []proto.ExecutionPoolCandidate{{Launcher: ep.Launcher, Spec: ep.Spec}}
		}
		for _, cand := range cands {
			spec := cand.Spec.Trimmed()
			launcher := strings.TrimSpace(cand.Launcher)
			if launcher != "" {
				alias, ok := decl.alias(launcher)
				if !ok {
					continue
				}
				if spec.Runtime != "" && alias.spec.Runtime != "" && spec.Runtime != alias.spec.Runtime {
					continue
				}
				if spec.Channel != "" && alias.spec.Channel != "" && spec.Channel != alias.spec.Channel {
					continue
				}
				spec.Runtime = cmp.Or(spec.Runtime, alias.spec.Runtime)
				spec.Channel = cmp.Or(spec.Channel, alias.spec.Channel)
			}
			v := decl.resolve(spec, machine)
			if v.blocked() {
				continue
			}
			if launcher == "" {
				launcher = v.launcher
			}
			if launcher == "" || seen[launcher] {
				continue
			}
			seen[launcher] = true
			resolvedSpec := v.spec
			_, isNative := proto.NativeChannelRuntime(resolvedSpec.Channel)
			isShell := strings.HasPrefix(resolvedSpec.Channel, "shell:")
			launchers = append(launchers, poolLauncherOption{
				poolID:  ep.ID.String(),
				name:    launcher,
				agent:   cmp.Or(resolvedSpec.Runtime, inferAgentFromLauncherName(launcher)),
				managed: s.managedLauncher(ctx, launcher) || (resolvedSpec.Channel != "" && !isNative && !isShell),
			})
		}
	}
	return launchers, hasNodePools
}

func poolLauncherNames(opts []poolLauncherOption) []string {
	names := make([]string, 0, len(opts))
	for _, opt := range opts {
		if opt.name != "" {
			names = append(names, opt.name)
		}
	}
	return names
}

// resolveProjectPlacement matches a project id, name, or directory path against saved topology project routes.
func (s *Service) resolveProjectPlacement(ctx context.Context, projectOrPath string) (*proto.ProjectRoute, []string) {
	if s.execPools == nil {
		return nil, nil
	}
	return s.execPools.ResolveProjectPlacement(ctx, projectOrPath)
}

// handleExecPoolBus dispatches the execution.pool_* bus methods to the module when loaded, or refuses them when off.
func (s *Service) handleExecPoolBus(ctx context.Context, method string, decode func(any) error) (any, error) {
	if s.execPools == nil {
		if method == assistantwire.MethodExecutionPoolRelease {
			var raw json.RawMessage
			if err := decode(&raw); err != nil {
				return nil, err
			}
			return map[string]any{"released": false}, nil
		}
		return nil, badRequest(errPoolsOff)
	}
	return s.execPools.HandleBus(ctx, method, decode)
}

// applyTaskPool resolves an optional PlanTask.Pool into machine and launch defaults.
// Explicit task fields (model, effort, speed, permission, launcher) always win over pool defaults.
// When PlanTask.Pool, Launcher, Model, and Tier are all omitted, the task inherits any matched
// directory/master rule's or topology project route's default Node Execution Pool.
func (s *Service) applyTaskPool(ctx context.Context, t *PlanTask) error {
	return s.applyTaskPoolWithSupervisor(ctx, t, t.Supervisor)
}

func (s *Service) applyTaskPoolWithSupervisor(ctx context.Context, t *PlanTask, supervisor string) error {
	poolID := strings.TrimSpace(t.Pool)
	explicitPool := poolID != ""
	if !explicitPool && strings.TrimSpace(t.Launcher) == "" && strings.TrimSpace(t.Model) == "" && strings.TrimSpace(t.Tier) == "" {
		pathHint := cmp.Or(strings.TrimSpace(t.Cwd), strings.TrimSpace(t.Repo), strings.TrimSpace(t.Project))
		poolID = s.routedPoolForWork(ctx, t.Machine, pathHint, cmp.Or(strings.TrimSpace(t.Supervisor), strings.TrimSpace(supervisor)))
		if poolID == "" {
			poolID = s.purposeLaunchPool(ctx, "agent.new")
		}
	}
	if poolID == "" {
		return nil
	}
	if s.execPools == nil {
		if !explicitPool {
			return nil
		}
		return errPoolsOff
	}
	sticky := ""
	if m := strings.TrimSpace(t.Machine); m == "" || m == "auto" {
		if cont := strings.TrimSpace(t.Continues); cont != "" {
			if prevTodo, ok := s.todoNow(cont); ok {
				for i := len(prevTodo.Agents) - 1; i >= 0; i-- {
					if mid := strings.TrimSpace(prevTodo.Agents[i].MachineID); mid != "" {
						sticky = mid
						break
					}
				}
			}
		}
	}
	cwdHint := cmp.Or(strings.TrimSpace(t.Cwd), strings.TrimSpace(t.Repo))
	machine, cwd, launcher, model, effort, speed, permMode, err := s.execPools.ResolveTask(
		ctx, poolID, t.Project, cwdHint, t.Machine, sticky, t.Model, t.Effort,
	)
	if err != nil {
		// When the pool conflicts with the task's project/machine placement, prefer cloning the task's repository onto
		// a pool machine that supports node-prepared workspaces; otherwise fail the dispatch.
		if clonedMachine, clonedCwd, clonedLauncher, clonedModel, clonedEffort, clonedSpeed, clonedPerm, ok := s.tryResolvePoolViaClone(ctx, t, poolID, sticky); ok {
			machine, cwd, launcher, model, effort, speed, permMode = clonedMachine, clonedCwd, clonedLauncher, clonedModel, clonedEffort, clonedSpeed, clonedPerm
			if t.Workspace == nil || t.Workspace.Mode == workspaceNone {
				t.Workspace = &TaskWorkspace{Mode: workspaceNew}
			}
		} else {
			return err
		}
	}
	t.Pool = poolID
	t.Machine = machine
	// The pool chose the computer among its own; the load and health detours choose among every computer, so they
	// leave a pool's task where it is (a full computer queues it, admission.go).
	t.MachinePolicy = machineFixed
	if cwd != "" && strings.TrimSpace(t.Cwd) == "" {
		t.Cwd = cwd
	}
	if t.Launcher == "" && launcher != "" {
		t.Launcher = launcher
	}
	if t.Model == "" && model != "" {
		t.Model = model
	}
	if t.Effort == "" && effort != "" {
		t.Effort = effort
	}
	if t.Speed == "" && speed != "" {
		t.Speed = speed
	}
	if t.Permission == "" && !t.Readonly && permMode != "" {
		// The pool's mode is the one this start asks for, as if the caller had named it: a start settles its mode from
		// CallerPermission, and from an empty one a runtime that allows everything starts wider than the plan showed.
		mode := permMode
		t.Permission, t.CallerPermission = mode, &mode
	}
	return nil
}

// taskHasCloneableRepository reports whether the task carries a linked repository with a clone URL that a node can
// clone automatically into a new task workspace.
func (s *Service) taskHasCloneableRepository(ctx context.Context, t PlanTask) bool {
	if t.Workspace != nil && t.Workspace.Mode != workspaceNone && t.Workspace.Mode != workspaceNew {
		return false
	}
	todoID := firstNonEmpty(t.TodoID, t.ReuseTodo, t.ReservedTodoID)
	if todoID == "" {
		return false
	}
	set, err := s.savedTodoRepositories(ctx, todoID)
	if err != nil {
		return false
	}
	for _, row := range set.Repositories {
		if row.SourceSnapshot.CloneURL != "" && automaticWorkspaceRepository(row) {
			return true
		}
	}
	return false
}

// taskCanCloneOnMachine reports whether the task has a cloneable repository and machine can prepare a cloned workspace.
func (s *Service) taskCanCloneOnMachine(ctx context.Context, t PlanTask, machine string) bool {
	if strings.TrimSpace(machine) == "" || !s.taskHasCloneableRepository(ctx, t) {
		return false
	}
	support, err := s.backendWorkspaceCapabilities(ctx, machine, "", "")
	return err == nil && nodePreparesTaskWorkspaces(support)
}

// tryResolvePoolViaClone resolves poolID without conflicting project/machine placement constraints when the task can
// clone its repository onto a pool machine that supports node-prepared workspaces.
func (s *Service) tryResolvePoolViaClone(ctx context.Context, t *PlanTask, poolID, sticky string) (
	machine, cwd, launcher, model, effort, speed, permMode string, ok bool,
) {
	if !s.taskHasCloneableRepository(ctx, *t) {
		return "", "", "", "", "", "", "", false
	}
	machine, cwd, launcher, model, effort, speed, permMode, err := s.execPools.ResolveTask(
		ctx, poolID, "", "", "", sticky, t.Model, t.Effort,
	)
	if err != nil || strings.TrimSpace(machine) == "" {
		return "", "", "", "", "", "", "", false
	}
	if !s.taskCanCloneOnMachine(ctx, *t, machine) {
		return "", "", "", "", "", "", "", false
	}
	return machine, cwd, launcher, model, effort, speed, permMode, true
}

// withPoolLimit applies an execution pool's max_concurrent_tasks cap as a synthetic launcher group when no explicit
// admission launcher_group already governs this start, letting pool saturation reuse claimIfAllowed and TaskQueue.
func (s *Service) withPoolLimit(ctx context.Context, lim admissionLimits, poolID, launcher string) admissionLimits {
	if lim.grouped || strings.TrimSpace(poolID) == "" || s.execPools == nil {
		return lim
	}
	name, launchers, capVal, ok := s.execPools.AdmissionLimit(ctx, poolID, launcher)
	if !ok {
		return lim
	}
	lim.grouped = true
	lim.group = LauncherGroup{
		Name:      name,
		Launchers: launchers,
		Cap:       capVal,
	}
	return lim
}

// execPoolHost is the core as the execution pools module reaches it (execpoolhost.Host).
type execPoolHost struct{ s *Service }

func (h execPoolHost) Logf(format string, args ...any) { h.s.logf(format, args...) }

func (h execPoolHost) Settings() execpoolhost.Settings {
	if st := h.s.store(); st != nil {
		return st
	}
	return nil
}

func (h execPoolHost) Setting(ctx context.Context, key string, out any) (bool, error) {
	st := h.s.store()
	if st == nil {
		return false, nil
	}
	return memoSetting(ctx, st, key, out)
}

func (h execPoolHost) PutSettings(ctx context.Context, values map[string]any) error {
	st := h.s.store()
	if st == nil {
		return errors.New("settings store is unavailable")
	}
	if batch, ok := st.(interface {
		PutSettings(context.Context, map[string]any) error
	}); ok {
		return batch.PutSettings(ctx, values)
	}
	for _, k := range slices.Sorted(maps.Keys(values)) {
		if err := st.PutSetting(ctx, k, values[k]); err != nil {
			return err
		}
	}
	return nil
}

func (h execPoolHost) ExecDecl(ctx context.Context) execpoolhost.ExecDecl {
	return execDeclAdapter{h.s.execDecl(ctx)}
}

func (h execPoolHost) DeviceIDs(ctx context.Context) []string {
	devs := h.s.devices(ctx)
	out := make([]string, 0, len(devs))
	for _, dev := range devs {
		out = append(out, dev.ID)
	}
	return out
}

func (h execPoolHost) MachineIDByName(ctx context.Context, name string) (string, bool) {
	m, ok := h.s.machineByName(ctx, name)
	if !ok {
		return "", false
	}
	return m.ID, true
}

func (h execPoolHost) Sessions(ctx context.Context, machineID string) ([]proto.Session, error) {
	return h.s.sessions(ctx, machineID)
}

func (h execPoolHost) HeadroomChecker(ctx context.Context) func(machine, launcher, model string, now time.Time) (bool, float64, float64) {
	accounts := h.s.usageAccounts(ctx)
	return func(machine, launcher, model string, now time.Time) (bool, float64, float64) {
		hr := h.s.candidateHeadroomAt(ctx, accounts, machine, launcher, model, now)
		return hr.Known, hr.H, hr.Percent
	}
}

func (h execPoolHost) GroupClaims(group string) int { return h.s.groupClaims(group) }

func (h execPoolHost) TryClaimGroup(group string, active, capVal int) (func(), int, bool) {
	return h.s.tryClaimGroup(group, active, capVal)
}

func (h execPoolHost) RequestLang(r *http.Request) i18n.Lang { return h.s.requestLang(r) }

func (h execPoolHost) AppLang(ctx context.Context, lang string) i18n.Lang {
	return h.s.appLang(ctx, lang)
}

type execDeclAdapter struct{ d execDecl }

func (a execDeclAdapter) Alias(name string) (proto.ExecutionSpec, bool) {
	al, ok := a.d.alias(name)
	if !ok {
		return proto.ExecutionSpec{}, false
	}
	return al.spec, true
}

func (a execDeclAdapter) HasRuntime(runtime string) bool {
	_, ok := a.d.runtimes[runtime]
	return ok
}

func (a execDeclAdapter) CheckChannelModel(channel, model string) (string, bool, bool, bool, string, string) {
	ch, ok := a.d.channels[channel]
	if !ok {
		return "", false, false, false, "", ""
	}
	display := cmp.Or(ch.DisplayName, ch.Name)
	if model == "" {
		return display, true, false, true, "", ""
	}
	if m, suffixEffort, listed := findModel(ch, model); listed {
		return display, true, true, true, m.Canonical, suffixEffort
	}
	allowed := proto.EffectiveModelPolicy(ch.ModelPolicy, ch.Models) != proto.ModelPolicyFixed
	return display, true, false, allowed, "", ""
}

func (a execDeclAdapter) Judge(spec proto.ExecutionSpec, machine string) execpoolhost.ExecVerdict {
	return execVerdictAdapter{a.d.judge(spec, machine)}
}

func (a execDeclAdapter) Resolve(spec proto.ExecutionSpec, machine string) execpoolhost.ExecVerdict {
	return execVerdictAdapter{a.d.resolve(spec, machine)}
}

func (a execDeclAdapter) MachineIDs() []string {
	return slices.Sorted(maps.Keys(a.d.machines))
}

func (a execDeclAdapter) MachineOnline(id string) bool {
	mr, ok := a.d.machines[id]
	return ok && mr.Online
}

func (a execDeclAdapter) LaunchersForChannel(channel, runtime string) []string {
	var out []string
	for _, al := range a.d.aliases {
		if al.spec.Channel == channel && (runtime == "" || al.spec.Runtime == runtime) {
			out = append(out, al.name)
		}
	}
	return out
}

type execVerdictAdapter struct{ v execVerdict }

func (a execVerdictAdapter) Spec() proto.ExecutionSpec                   { return a.v.spec }
func (a execVerdictAdapter) Launcher() string                            { return a.v.launcher }
func (a execVerdictAdapter) WireModel() string                           { return a.v.wireModel }
func (a execVerdictAdapter) Blocked() bool                               { return a.v.blocked() }
func (a execVerdictAdapter) Level() proto.CombinationLevel               { return a.v.level() }
func (a execVerdictAdapter) Rank() int                                   { return a.v.rank() }
func (a execVerdictAdapter) Err() error                                  { return a.v.err() }
func (a execVerdictAdapter) Format(l i18n.Lang) proto.CombinationVerdict { return a.v.wire(l) }
