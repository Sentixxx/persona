package assistant

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Cross-machine execution pool resolver (docs/assistant/execution-pools.md):
// given a pool id (or alias), optional sticky machine, optional allowed machine filter, and optional spec override,
// picks the best runnable (machine, candidate) pair using execDecl combination checks, online readiness, sticky
// affinity, quota headroom, and concurrency saturation accounting.

const (
	poolReasonAPI            = "api"
	poolReasonSticky         = "sticky"
	poolReasonFirst          = "first"
	poolReasonHeadroom       = "headroom"
	poolReasonFailover       = "failover"
	poolReasonNoReadyMachine = "no_ready_machine"
)

// poolCandidateMachines returns the ordered list of computers eligible for pool p, narrowed by allowed when non-empty.
func poolCandidateMachines(p proto.ExecutionPoolConfig, decl execDecl, allowed []string) []string {
	var base []string
	if p.MemberMode == proto.PoolMembersExplicit {
		base = slices.Clone(p.Machines)
	} else {
		base = slices.Sorted(maps.Keys(decl.machines))
	}
	if len(allowed) == 0 {
		return base
	}
	allowSet := map[string]bool{}
	for _, m := range allowed {
		if m = strings.TrimSpace(m); m != "" {
			allowSet[m] = true
		}
	}
	if len(allowSet) == 0 {
		return base
	}
	var out []string
	for _, m := range base {
		if allowSet[m] {
			out = append(out, m)
		}
	}
	return out
}

// resolvePoolCandidateVerdict evaluates one pool candidate on machine using the four-dimension matrix.
func resolvePoolCandidateVerdict(decl execDecl, cand proto.ExecutionPoolCandidate, machine string, override proto.ExecutionSpec) execVerdict {
	spec := override.Trimmed().Inherit(cand.Spec.Trimmed())
	if cand.Launcher == "" {
		return decl.resolve(spec, machine)
	}
	// A candidate that names its launcher runs under that launcher and nothing else: the runtime and channel it leaves
	// out are the launcher's, and the start keeps its name even where another launcher runs the same pair. One that is
	// gone blocks the candidate, so the pool's next one is tried instead of whatever else happens to run.
	a, ok := decl.alias(cand.Launcher)
	if !ok || !launcherAgrees(a, spec) { // gone, or no longer what the candidate says beside it (a save refuses that)
		v := execVerdict{spec: spec, launcher: cand.Launcher}
		v.add(proto.ReasonChannelUnknown, "channel", i18n.Args{"channel": cand.Launcher})
		return v
	}
	spec.Runtime, spec.Channel = cmp.Or(spec.Runtime, a.spec.Runtime), cmp.Or(spec.Channel, a.spec.Channel)
	v := decl.resolve(spec, machine)
	v.launcher = cand.Launcher
	return v
}

// countPoolActiveTasks counts currently working sessions across the pool's member scope and launchers.
func (s *Service) countPoolActiveTasks(ctx context.Context, p proto.ExecutionPoolConfig) int {
	if p.Kind != proto.ExecutionPoolNode {
		return 0
	}
	cands := poolCandidates(p)
	launchers := map[string]bool{}
	runtimes := map[string]bool{}
	models := map[string]bool{}
	var decl *execDecl
	for _, c := range cands {
		if c.Launcher != "" {
			launchers[c.Launcher] = true
			continue
		}
		if c.Spec.Runtime != "" && c.Spec.Channel == "" {
			runtimes[c.Spec.Runtime] = true
			continue
		}
		if c.Spec.Runtime == "" && c.Spec.Model != "" {
			models[c.Spec.Model] = true
		}
		// Native channel candidates keep the launcher open until placement. Count the aliases of that
		// channel, since another channel can launch the same runtime.
		if c.Spec.Channel != "" {
			if decl == nil {
				d := s.execDecl(ctx)
				decl = &d
			}
			for _, a := range decl.aliases {
				if a.spec.Channel == c.Spec.Channel && (c.Spec.Runtime == "" || a.spec.Runtime == c.Spec.Runtime) {
					launchers[a.name] = true
				}
			}
		}
	}
	var machineIDs []string
	if p.MemberMode == proto.PoolMembersExplicit {
		machineIDs = p.Machines
	} else {
		for _, dev := range s.devices(ctx) {
			machineIDs = append(machineIDs, dev.ID)
		}
	}
	count := 0
	for _, mID := range machineIDs {
		sessions, err := s.sessions(ctx, mID)
		if err != nil {
			continue
		}
		for _, sess := range sessions {
			if sess.State != proto.StateWorking {
				continue
			}
			matched := false
			if sess.Launcher != "" {
				matched = launchers[sess.Launcher]
			} else if sess.Agent != "" && launchers[sess.Agent] {
				matched = true
			}
			if !matched && sess.Agent != "" && runtimes[sess.Agent] {
				matched = true
			}
			if !matched && sess.Model != "" && models[sess.Model] {
				matched = true
			}
			if matched {
				count++
			}
		}
	}
	return count
}

// resolveExecutionPool resolves a pool request to a concrete target with full diagnostics without taking a reservation.
func (s *Service) resolveExecutionPool(ctx context.Context, req proto.ExecutionPoolResolveRequest, lang i18n.Lang) (proto.ExecutionPoolResolveResult, error) {
	out, workingActive, err := s.resolveExecutionPoolWorking(ctx, req, lang)
	if err != nil {
		return out, err
	}
	if out.Kind == proto.ExecutionPoolNode {
		total := workingActive + s.poolGroupClaims(poolAdmissionGroupName(out.PoolID))
		out.ActiveTasks = total
		out.Saturated = out.MaxConcurrentTasks > 0 && total >= out.MaxConcurrentTasks
	}
	return out, nil
}

// reserveExecutionPool resolves a pool request and, for runnable capped node pools, atomically claims one slot in
// admission.groupClaims under admission.mu so concurrent HTTP starts cannot oversubscribe max_concurrent_tasks.
func (s *Service) reserveExecutionPool(ctx context.Context, req proto.ExecutionPoolResolveRequest, lang i18n.Lang) (proto.ExecutionPoolResolveResult, assistantwire.ExecutionPoolReservationID, error) {
	out, workingActive, err := s.resolveExecutionPoolWorking(ctx, req, lang)
	if err != nil {
		return out, "", err
	}
	if out.Kind != proto.ExecutionPoolNode {
		return out, "", nil
	}
	if out.Machine == "" || out.Verdict.Level == proto.CombinationBlocked || out.MaxConcurrentTasks <= 0 {
		total := workingActive + s.poolGroupClaims(poolAdmissionGroupName(out.PoolID))
		out.ActiveTasks = total
		out.Saturated = out.MaxConcurrentTasks > 0 && total >= out.MaxConcurrentTasks
		return out, "", nil
	}
	id, inFlight, ok := s.reservePoolGroupSlot(out.PoolID, workingActive, out.MaxConcurrentTasks)
	out.ActiveTasks = inFlight
	out.Saturated = !ok
	return out, id, nil
}

func (s *Service) resolveExecutionPoolWorking(ctx context.Context, req proto.ExecutionPoolResolveRequest, lang i18n.Lang) (proto.ExecutionPoolResolveResult, int, error) {
	ep, ok := s.lookupEffectivePool(ctx, req.Pool)
	if !ok {
		return proto.ExecutionPoolResolveResult{}, 0, errPoolNotFound
	}
	p := ep.config
	cands := poolCandidates(p)
	override := req.SpecOverride.Trimmed()
	out := proto.ExecutionPoolResolveResult{
		PoolID:             p.ID,
		PoolName:           p.Name,
		Kind:               p.Kind,
		Of:                 len(cands),
		MaxConcurrentTasks: p.MaxConcurrentTasks,
	}

	if p.Kind == proto.ExecutionPoolAPI {
		pickedIdx := 0
		if override.Model != "" {
			for i, c := range cands {
				if strings.EqualFold(strings.TrimSpace(c.Spec.Model), override.Model) {
					pickedIdx = i
					break
				}
			}
		}
		chosen := cands[pickedIdx]
		spec := override.Inherit(chosen.Spec.Trimmed())
		out.Candidate = pickedIdx
		out.Spec = spec
		out.Launcher = chosen.Launcher
		out.Speed = chosen.Speed
		out.PermissionMode = chosen.PermissionMode
		out.Reason = poolReasonAPI
		out.Verdict = proto.CombinationVerdict{
			Spec:        spec,
			Level:       proto.CombinationAllowed,
			Recommended: true,
		}
		return out, 0, nil
	}

	decl := s.execDecl(ctx)
	active := s.countPoolActiveTasks(ctx, p)
	out.ActiveTasks = active
	if p.MaxConcurrentTasks > 0 && active >= p.MaxConcurrentTasks {
		out.Saturated = true
	}

	sticky := strings.TrimSpace(req.StickyMachine)
	if sticky != "" {
		if m, ok := s.machineByName(ctx, sticky); ok {
			sticky = m.ID
		}
	}
	allowed := cleanUniqueStrings(req.AllowedMachines)
	projectConstrained := false
	if proj := strings.TrimSpace(req.Project); proj != "" {
		if route, projMachines := s.resolveProjectPlacement(ctx, proj); route != nil {
			out.MatchedProject = route.ID
			// A route that names where its project runs holds even while nothing is there (an empty zone): the
			// project then has no computer, rather than every computer of the pool.
			if route.Zone != "" || len(route.Machines) > 0 {
				projectConstrained = true
				if len(projMachines) == 0 {
					allowed = nil
				} else {
					allowed = intersectMachineLists(allowed, projMachines)
				}
			}
		}
	}
	if len(allowed) > 0 {
		out.AllowedMachines = slices.Clone(allowed)
	}
	var machines []string
	if projectConstrained && len(allowed) == 0 {
		machines = nil
	} else {
		machines = poolCandidateMachines(p, decl, allowed)
	}
	accounts := s.usageAccounts(ctx)
	now := time.Now()

	type option struct {
		machine    string
		online     bool
		stickyHit  bool
		modelMatch bool
		candIdx    int
		cand       proto.ExecutionPoolCandidate
		verdict    execVerdict
		headroom   candidateHeadroom
		check      proto.ExecutionPoolCandidateCheck
	}

	var viable []option
	var firstBlocked *option

	for _, mID := range machines {
		mr := decl.machines[mID]
		for ci, cand := range cands {
			v := resolvePoolCandidateVerdict(decl, cand, mID, override)
			h := s.candidateHeadroomAt(ctx, accounts, mID, v.launcher, cmp.Or(v.wireModel, v.spec.Model), now)
			chk := proto.ExecutionPoolCandidateCheck{
				Machine:         mID,
				Online:          mr.Online,
				Candidate:       ci,
				Launcher:        v.launcher,
				Spec:            v.spec,
				Level:           v.level(),
				HeadroomKnown:   h.Known,
				HeadroomPercent: h.Percent,
			}
			if v.blocked() {
				w := v.wire(lang)
				if len(w.Reasons) > 0 {
					chk.Reason = w.Reasons[0].Text
				}
			} else if !mr.Online {
				chk.Reason = "offline"
			} else if h.Known && h.H <= 0 {
				chk.Reason = "quota_exhausted"
			}
			out.Checks = append(out.Checks, chk)

			opt := option{
				machine:    mID,
				online:     mr.Online,
				stickyHit:  sticky != "" && mID == sticky,
				modelMatch: override.Model != "" && strings.EqualFold(strings.TrimSpace(cand.Spec.Model), override.Model),
				candIdx:    ci,
				cand:       cand,
				verdict:    v,
				headroom:   h,
				check:      chk,
			}
			if v.blocked() {
				if firstBlocked == nil {
					cp := opt
					firstBlocked = &cp
				}
				continue
			}
			viable = append(viable, opt)
		}
	}

	if len(viable) == 0 {
		out.Reason = poolReasonNoReadyMachine
		if firstBlocked != nil {
			out.Machine = firstBlocked.machine
			out.Candidate = firstBlocked.candIdx
			out.Spec = firstBlocked.verdict.spec
			out.Launcher = firstBlocked.verdict.launcher
			out.Verdict = firstBlocked.verdict.wire(lang)
		} else {
			out.Verdict = proto.CombinationVerdict{
				Spec:  override.Inherit(cands[0].Spec),
				Level: proto.CombinationBlocked,
				Reasons: []proto.CombinationReason{{
					Code:      proto.ReasonMachineUnknown,
					Dimension: "machine",
					Text:      i18n.T(lang, "assistant-execution.err_pool_no_ready_machine", i18n.Args{"pool": p.ID.String()}),
				}},
			}
		}
		return out, active, nil
	}

	// Deterministic ranking:
	// 1. Online before offline
	// 2. Healthy quota headroom (unknown or H > 0) before known exhausted (H <= 0)
	// 3. Sticky machine hit (when online & healthy headroom)
	// 4. Verdict quality (allowed before notice, native before bridged)
	// 5. Declared candidate order
	// 6. Known headroom before unknown, and higher known H first
	// 7. Machine ID (stable deterministic tie-break)
	slices.SortStableFunc(viable, func(a, b option) int {
		aExhausted := a.headroom.Known && a.headroom.H <= 0
		bExhausted := b.headroom.Known && b.headroom.H <= 0
		if a.online != b.online {
			if a.online {
				return -1
			}
			return 1
		}
		if aExhausted != bExhausted {
			if !aExhausted {
				return -1
			}
			return 1
		}
		if a.stickyHit != b.stickyHit {
			if a.stickyHit {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(a.verdict.rank(), b.verdict.rank()); c != 0 {
			return c
		}
		if a.modelMatch != b.modelMatch {
			if a.modelMatch {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(a.candIdx, b.candIdx); c != 0 {
			return c
		}
		if a.headroom.Known != b.headroom.Known {
			if a.headroom.Known {
				return -1
			}
			return 1
		}
		if a.headroom.Known {
			if c := cmp.Compare(b.headroom.H, a.headroom.H); c != 0 {
				return c
			}
		}
		return cmp.Compare(a.machine, b.machine)
	})

	best := viable[0]
	out.Machine = best.machine
	if dir := strings.TrimSpace(req.MachineDirs[best.machine]); dir != "" {
		out.ResolvedCwd = dir
	}
	out.StickyHit = best.stickyHit
	out.Candidate = best.candIdx
	out.Spec = best.verdict.spec
	out.Launcher = best.verdict.launcher
	out.Speed = best.cand.Speed
	out.PermissionMode = best.cand.PermissionMode
	out.Verdict = best.verdict.wire(lang)

	switch {
	case best.stickyHit:
		out.Reason = poolReasonSticky
	case sticky != "" && !best.stickyHit:
		out.Reason = poolReasonFailover
	case best.candIdx > 0:
		out.Reason = poolReasonHeadroom
	default:
		out.Reason = poolReasonFirst
	}
	return out, active, nil
}

// applyTaskPool resolves an optional PlanTask.Pool into machine and launch defaults.
// Explicit task fields (model, effort, speed, permission, launcher) always win over pool defaults.
// When PlanTask.Pool, Launcher, and Model are all omitted and Project Master session routing is
// enabled, the task inherits the matched directory/master rule's default Node Execution Pool.
func (s *Service) applyTaskPool(ctx context.Context, t *PlanTask) error {
	poolID := strings.TrimSpace(t.Pool)
	if poolID == "" && strings.TrimSpace(t.Launcher) == "" && strings.TrimSpace(t.Model) == "" {
		poolID = s.routedPoolForWork(ctx, t.Machine, cmp.Or(strings.TrimSpace(t.Cwd), strings.TrimSpace(t.Project)), t.Supervisor)
	}
	if poolID == "" {
		return nil
	}
	t.Pool = poolID
	req := proto.ExecutionPoolResolveRequest{
		Pool:    poolID,
		Project: cmp.Or(strings.TrimSpace(t.Project), strings.TrimSpace(t.Cwd)),
		SpecOverride: proto.ExecutionSpec{
			Model:  strings.TrimSpace(t.Model),
			Effort: strings.TrimSpace(t.Effort),
		},
	}
	explicit := ""
	if m := strings.TrimSpace(t.Machine); m != "" && m != "auto" {
		// A computer the task names is where it runs, as POST /api/v1/sessions holds machine_id: the pool chooses
		// what runs there, and refuses a computer that is not one of its own.
		explicit = m
		if named, ok := s.machineByName(ctx, m); ok {
			explicit = named.ID
		}
		req.StickyMachine, req.AllowedMachines = explicit, []string{explicit}
	} else if cont := strings.TrimSpace(t.Continues); cont != "" {
		if prevTodo, ok := s.todoNow(cont); ok {
			for i := len(prevTodo.Agents) - 1; i >= 0; i-- {
				if mid := strings.TrimSpace(prevTodo.Agents[i].MachineID); mid != "" {
					req.StickyMachine = mid
					break
				}
			}
		}
	}
	res, err := s.resolveExecutionPool(ctx, req, i18n.Lang("en"))
	if err != nil {
		return fmt.Errorf("pool %q: %w", poolID, poolErr(err))
	}
	if res.Kind != proto.ExecutionPoolNode {
		return fmt.Errorf("pool %q: %w", poolID, i18n.Err("assistant-execution.err_pool_not_node", i18n.Args{"pool": poolID}))
	}
	if res.Verdict.Level == proto.CombinationBlocked || res.Machine == "" {
		msg := i18n.T(i18n.Lang("en"), "assistant-execution.err_pool_no_ready_machine", i18n.Args{"pool": poolID})
		if len(res.Verdict.Reasons) > 0 && res.Verdict.Reasons[0].Text != "" {
			msg = res.Verdict.Reasons[0].Text
		}
		return fmt.Errorf("pool %q: %s", poolID, msg)
	}
	if explicit != "" && res.Machine != explicit {
		return fmt.Errorf("pool %q: %s", poolID, i18n.T(i18n.Lang("en"), "assistant-execution.err_pool_no_ready_machine", i18n.Args{"pool": poolID}))
	}
	t.Machine = res.Machine
	// The pool chose the computer among its own; the load and health detours choose among every computer, so they
	// leave a pool's task where it is (a full computer queues it, admission.go).
	t.MachinePolicy = machineFixed
	if res.ResolvedCwd != "" {
		t.Cwd = res.ResolvedCwd
	}
	if t.Launcher == "" && res.Launcher != "" {
		t.Launcher = res.Launcher
	}
	if t.Model == "" {
		t.Model = cmp.Or(res.Verdict.WireModel, res.Spec.Model)
	}
	if t.Effort == "" {
		if res.Verdict.WireModel != "" && res.Verdict.WireModel != res.Spec.Model {
			t.Effort = res.Verdict.WireEffort
		} else {
			t.Effort = cmp.Or(res.Verdict.WireEffort, res.Spec.Effort)
		}
	}
	if t.Speed == "" && res.Speed != "" {
		t.Speed = res.Speed
	}
	if t.Permission == "" && !t.Readonly && res.PermissionMode != "" {
		// The pool's mode is the one this start asks for, as if the caller had named it: a start settles its mode from
		// CallerPermission, and from an empty one a runtime that allows everything starts wider than the plan showed.
		mode := res.PermissionMode
		t.Permission, t.CallerPermission = mode, &mode
	}
	return nil
}
