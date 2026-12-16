package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Purpose pools (docs/assistant/execution-pools.md "Assistant purposes"): the assistant's own conversations run on an
// execution pool the owner names, as plan tasks do (applyTaskPool). The reference is stored, never a copy of one of
// the pool's options: every start resolves it, so the pool's other options, computers and checks stay in effect.
//
//   - assistant.main, agent.new and assistant.supervise keep a node pool on their model record (modelRecord.Pool);
//     agent.new and assistant.supervise without one of their own and without a model of their own follow assistant.main's.
//   - Sorting and light calls (inbox.triage and its uses, agent.delegate) run on the one API pool session routing
//     names (SessionRoutingConfig.TriagePoolID).
//
// With no pool, or a pool that runs nothing where the start is going, the purpose's model record is what it runs on,
// as before pools: a fresh install has none.

// nodePoolPurpose: a purpose whose own model record may name a node execution pool.
func nodePoolPurpose(id string) bool {
	return id == purposeMain || id == "agent.new" || id == purposeSupervise || id == "schedule" || id == purposeMeetingRoom
}

// apiPoolPurpose: a purpose whose own model record may name an API execution pool.
func apiPoolPurpose(id string) bool {
	return id == "kb" || id == "translate" || id == purposeTeam
}

// poolPurpose: a purpose whose own model record may name an execution pool.
func poolPurpose(id string) bool {
	return nodePoolPurpose(id) || apiPoolPurpose(id)
}

// triagePoolPurpose: an API purpose that runs on SessionRoutingConfig.TriagePoolID while one is set.
func triagePoolPurpose(id string) bool {
	return id == "agent.delegate" || modelCategoryID(id) == "inbox.triage"
}

// patchPurposePool reads a model-config patch's pool for purpose id: nil JSON or "" clears it; otherwise it must name
// a saved pool matching the purpose's kind (node or API), stored by its id.
func (s *Service) patchPurposePool(ctx context.Context, id string, raw json.RawMessage) (*proto.ExecutionPoolID, error) {
	if !poolPurpose(id) {
		return nil, i18n.Err("assistant-models.err_field_invalid")
	}
	var v string
	if string(raw) != "null" {
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, i18n.Err("assistant-models.err_field_type")
		}
	}
	v = strings.TrimSpace(v)
	none := proto.ExecutionPoolID("")
	if v == "" {
		return &none, nil
	}
	ep, ok := s.lookupEffectivePool(ctx, v)
	if !ok {
		return nil, i18n.Err("assistant-execution.err_pool_not_found")
	}
	if apiPoolPurpose(id) {
		if ep.Kind != proto.ExecutionPoolAPI {
			return nil, i18n.Err("assistant-execution.err_pool_not_api", i18n.Args{"pool": v})
		}
	} else if ep.Kind == proto.ExecutionPoolAPI {
		return nil, i18n.Err("assistant-execution.err_pool_not_node", i18n.Args{"pool": v})
	}
	id2 := ep.ID
	return &id2, nil
}

// purposeLaunchPool is the node pool a start of purpose id resolves, "" none.
// Purposes that inherit their launcher record from assistant.main, schedule, or agent.new also inherit its node pool
// unless they carry an explicit model binding of their own.
func (s *Service) purposeLaunchPool(ctx context.Context, id string) string {
	if nodePoolPurpose(id) {
		r, err := s.modelRecord(ctx, id)
		if err != nil {
			return ""
		}
		if r.Pool != "" || id == purposeMain {
			return r.Pool.String()
		}
		if r.Binding != (ModelBinding{}) {
			return "" // the purpose's own model, set apart from the main chat's
		}
		return s.purposeLaunchPool(ctx, purposeMain)
	}
	parent := ""
	switch {
	case isTaskPurpose(id):
		parent = "schedule"
	case id == "inbox.agent" || id == purposeLarkAgent:
		parent = "agent.new"
	default:
		return ""
	}
	if r, err := s.modelRecord(ctx, id); err == nil && r.Binding != (ModelBinding{}) {
		return ""
	}
	return s.purposeLaunchPool(ctx, parent)
}

func withPoolMachine(ctx context.Context, machine string) context.Context {
	return assistantwire.WithPoolMachine(ctx, machine)
}

// poolEffort is the effort a resolved node pool option runs: a model the verdict rewrote for the wire takes the
// wire's effort only.
func poolEffort(res proto.ExecutionPoolResolveResult) string {
	if res.Verdict.WireModel != "" && res.Verdict.WireModel != res.Spec.Model {
		return res.Verdict.WireEffort
	}
	return cmp.Or(res.Verdict.WireEffort, res.Spec.Effort)
}

// purposePoolBinding resolves purpose p's pool into what a start runs on. machine is where the start goes: the context's
// (withPoolMachine), else the purpose's own computer (the assistant's, for the main chat and the supervisor); for a new
// Agent with neither, the pool's best option on any of its computers names the launcher, as agent.new's record does.
// A pool that runs nothing there is logged and the record stays: the main chat is never refused for a pool.
func (s *Service) purposePoolBinding(ctx context.Context, p ModelPurpose) (ModelBinding, bool) {
	poolID := s.purposeLaunchPool(ctx, p.ID)
	if poolID == "" {
		return ModelBinding{}, false
	}
	machine := cmp.Or(assistantwire.PoolMachine(ctx), p.MachineID)
	req := proto.ExecutionPoolResolveRequest{Pool: poolID}
	if machine != "" {
		req.StickyMachine, req.AllowedMachines = machine, []string{machine}
	}
	res, err := s.resolveExecutionPool(ctx, req, i18n.Lang("en"))
	if err == nil && res.Kind == proto.ExecutionPoolNode && res.Verdict.Level != proto.CombinationBlocked && res.Machine != "" && res.Launcher != "" {
		return ModelBinding{
			Provider:       launcherProvider(res.Launcher),
			Model:          cmp.Or(res.Verdict.WireModel, res.Spec.Model),
			Effort:         poolEffort(res),
			PermissionMode: res.PermissionMode,
		}, true
	}
	if err == nil {
		err = i18n.Err("assistant-execution.err_pool_no_ready_machine", i18n.Args{"pool": poolID})
	}
	s.logf("purpose %s: pool %s runs nothing on %q (%v); using its model configuration", p.ID, poolID, machine, err)
	return ModelBinding{}, false
}

// resolveModelWithPool returns the effective binding for purpose id, honoring any node execution pool
// bound to (or inherited by) id on the target machine in ctx (withPoolMachine) before falling back
// to resolveModel.
func (s *Service) resolveModelWithPool(ctx context.Context, id string) (ModelBinding, error) {
	b, err := s.resolveModel(ctx, id)
	if err != nil {
		return ModelBinding{}, err
	}
	if p, perr := s.modelPurposeDef(ctx, id); perr == nil {
		if pooled, ok := s.purposePoolBinding(ctx, p); ok {
			pooled.ConfigDir = b.ConfigDir
			pooled.PermissionMode = cmp.Or(pooled.PermissionMode, b.PermissionMode)
			return pooled, nil
		}
	}
	return b, nil
}

// apiPoolClient resolves a saved API pool into a direct-API client for purpose, trying its candidates in order with the
// purpose health circuit breaker. False when the pool is not an API pool or none of its candidates can be called now,
// letting the caller fall back to the purpose's own model.
func (s *Service) apiPoolClient(ctx context.Context, poolID, purpose, operation string) (*ai.Client, ai.Config, string, bool) {
	poolID = strings.TrimSpace(poolID)
	if poolID == "" {
		return nil, ai.Config{}, "", false
	}
	ep, ok := s.lookupEffectivePool(ctx, poolID)
	if !ok || ep.Kind != proto.ExecutionPoolAPI {
		return nil, ai.Config{}, "", false
	}
	for _, cand := range purposePoolCandidates(ep) {
		provider := strings.TrimSpace(cmp.Or(cand.Launcher, cand.Spec.Channel))
		if provider == "" {
			continue
		}
		if !strings.HasPrefix(provider, "launcher.") && !strings.HasPrefix(provider, "legacy.") {
			provider = launcherProvider(provider)
		}
		b := ModelBinding{
			Provider: provider,
			Model:    strings.TrimSpace(cand.Spec.Model),
			Effort:   cmp.Or(strings.TrimSpace(cand.Spec.Effort), "off"),
		}
		c, err := s.apiConfig(ctx, b)
		if err != nil || !c.Configured() || c.RunLauncher != "" {
			continue
		}
		if pause := ai.Held(c); pause != nil {
			continue
		}
		modelLabel := cmp.Or(c.Model, b.Model)
		key := purposeHealthKey{Purpose: purpose, Provider: b.Provider, Model: modelLabel}
		decision, probeToken := s.purposeHealth.acquire(key)
		if decision == purposeRouteFallback {
			continue // circuit open on this candidate; try next pool candidate
		}
		return s.countedClientWithHealth(purpose, operation, b.Provider, c, key, decision == purposeRouteProbe, probeToken, false),
			c, cmp.Or(modelLabel, b.Provider), true
	}
	return nil, ai.Config{}, "", false
}

// triagePoolClient is the client of the sorting pool for an API purpose that runs on it (triagePoolPurpose).
func (s *Service) triagePoolClient(ctx context.Context, id, operation string) (*ai.Client, ai.Config, bool) {
	if !triagePoolPurpose(id) {
		return nil, ai.Config{}, false
	}
	poolID := s.sessionRoutingConfig(ctx).TriagePoolID
	if poolID == "" {
		return nil, ai.Config{}, false
	}
	client, c, _, ok := s.apiPoolClient(ctx, poolID, id, operation)
	return client, c, ok
}

// purposeAPIPoolClient resolves the API execution pool for purpose id: triagePoolPurpose uses
// SessionRoutingConfig.TriagePoolID, while apiPoolPurpose categories (kb and its children, translate) use the
// category's saved modelRecord.Pool unless a child purpose carries its own explicit model override.
func (s *Service) purposeAPIPoolClient(ctx context.Context, id, operation string) (*ai.Client, ai.Config, bool) {
	if client, c, ok := s.triagePoolClient(ctx, id, operation); ok {
		return client, c, true
	}
	cat := modelCategoryID(id)
	if !apiPoolPurpose(cat) {
		return nil, ai.Config{}, false
	}
	if id != cat && ownModelRecord(id) {
		if r, err := s.modelRecord(ctx, id); err == nil && r.Binding != (ModelBinding{}) {
			return nil, ai.Config{}, false
		}
	}
	r, err := s.modelRecord(ctx, cat)
	if err != nil || r.Pool == "" {
		return nil, ai.Config{}, false
	}
	client, c, _, ok := s.apiPoolClient(ctx, r.Pool.String(), id, operation)
	return client, c, ok
}

// namingPoolClient resolves the dedicated automatic session-naming API pool (SessionRoutingConfig.NamingPoolID).
// When unset or unavailable, callers fall back to purposeModel("inbox.triage") (which itself honors TriagePoolID).
func (s *Service) namingPoolClient(ctx context.Context, operation string) (*ai.Client, ai.Config, bool) {
	poolID := strings.TrimSpace(s.sessionRoutingConfig(ctx).NamingPoolID)
	if poolID == "" {
		return nil, ai.Config{}, false
	}
	client, c, _, ok := s.apiPoolClient(ctx, poolID, "session.naming", operation)
	return client, c, ok
}

// namingModel resolves the AI client for automatic session naming: dedicated NamingPoolID first,
// then inbox.triage (which honors TriagePoolID and configured direct-API fallbacks).
func (s *Service) namingModel() *ai.Client {
	return ai.NewResolved(func(ctx context.Context) (*ai.Client, error) {
		if client, _, ok := s.namingPoolClient(ctx, ""); ok {
			return client, nil
		}
		client, _, err := s.resolvePurposeClient(ctx, "inbox.triage", "")
		return client, err
	})
}

func purposePoolCandidates(p proto.ExecutionPoolConfig) []proto.ExecutionPoolCandidate {
	if len(p.Candidates) > 0 {
		return p.Candidates
	}
	return []proto.ExecutionPoolCandidate{{
		Launcher:       p.Launcher,
		Spec:           p.Spec,
		Speed:          p.Speed,
		PermissionMode: p.PermissionMode,
	}}
}
