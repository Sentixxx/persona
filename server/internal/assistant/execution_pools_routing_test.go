package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// poolRoutingFleet is two online computers that both run Claude Code and Codex, and the shared channel gw.
func poolRoutingFleet(t *testing.T) (*Service, http.Handler) {
	t.Helper()
	s, f, _ := modelService(t)
	ctx := context.Background()
	f.devices = []Device{
		{ID: "m1", Name: "box-1", Online: true, Home: "/home/u1"},
		{ID: "m2", Name: "box-2", Online: true, Home: "/home/u2"},
	}
	if err := s.store().PutSetting(ctx, launchersZshrcKey, map[string][]proto.Launcher{
		"m1": {{Name: "claude", Agent: "claude"}, {Name: "codex", Agent: "codex"}},
		"m2": {{Name: "claude", Agent: "claude"}, {Name: "codex", Agent: "codex"}},
	}); err != nil {
		t.Fatal(err)
	}
	if code, raw := launcherCall(t, s, "PUT", "/api/v1/execution/channels/gw", testChannel); code != 200 {
		t.Fatalf("seed channel: %d %s", code, raw)
	}
	return s, s
}

func resolvePool(t *testing.T, mux http.Handler, body string) proto.ExecutionPoolResolveResult {
	t.Helper()
	code, raw := launcherCall(t, mux, "POST", "/api/v1/execution/pools/resolve", body)
	if code != 200 {
		t.Fatalf("resolve %s = %d %s", body, code, raw)
	}
	var res proto.ExecutionPoolResolveResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// A candidate that names its launcher never starts under another one: a launcher that is gone blocks the candidate
// and the pool's next one is tried.
func TestExecutionPoolNamedLauncherIsNeverReplaced(t *testing.T) {
	_, mux := poolRoutingFleet(t)
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/gone", `{"launcher":"deleted-launcher"}`); code != 200 {
		t.Fatalf("save pool: %d %s", code, raw)
	}
	res := resolvePool(t, mux, `{"pool":"gone"}`)
	if res.Verdict.Level != proto.CombinationBlocked || res.Reason != poolReasonNoReadyMachine {
		t.Fatalf("a pool whose only launcher is gone resolved to %s on %q (%s): %+v", res.Launcher, res.Machine, res.Reason, res.Verdict)
	}

	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/next", `{"candidates":[
		{"launcher":"deleted-launcher"},
		{"launcher":"gw-codex","spec":{"model":"m1"}}]}`); code != 200 {
		t.Fatalf("save pool: %d %s", code, raw)
	}
	res = resolvePool(t, mux, `{"pool":"next"}`)
	if res.Machine == "" || res.Candidate != 1 || res.Launcher != "gw-codex" {
		t.Fatalf("the next candidate was not taken: candidate %d, launcher %q on %q", res.Candidate, res.Launcher, res.Machine)
	}
}

// A project route that names where its project runs holds while nothing is there.
func TestExecutionPoolProjectRouteToAnEmptyZone(t *testing.T) {
	_, mux := poolRoutingFleet(t)
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/coding", `{"spec":{"runtime":"codex","channel":"gw","model":"m1"}}`); code != 200 {
		t.Fatalf("save pool: %d %s", code, raw)
	}
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/topology", `{
		"zones": [{"id":"lab","name":"Lab","machines":[]}, {"id":"office","name":"Office","machines":["m2"]}],
		"project_routes": [{"id":"secret","name":"Secret","zone":"lab"}, {"id":"site","name":"Site","zone":"office"}]}`); code != 200 {
		t.Fatalf("save topology: %d %s", code, raw)
	}
	if res := resolvePool(t, mux, `{"pool":"coding","project":"secret"}`); res.Machine != "" || res.Reason != poolReasonNoReadyMachine {
		t.Fatalf("a project routed to an empty zone resolved to %q (%s)", res.Machine, res.Reason)
	}
	if res := resolvePool(t, mux, `{"pool":"coding","project":"site"}`); res.Machine != "m2" {
		t.Fatalf("a project routed to a zone resolved to %q, want m2", res.Machine)
	}
	if res := resolvePool(t, mux, `{"pool":"coding","project":"elsewhere"}`); res.Machine != "m1" {
		t.Fatalf("a project no route names resolved to %q, want m1", res.Machine)
	}
}

// A plan task in a pool runs on one of the pool's computers, in the mode the pool gave it.
func TestApplyTaskPoolStaysInsideThePool(t *testing.T) {
	s, mux := poolRoutingFleet(t)
	ctx := context.Background()
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/only-m1", `{
		"member_mode":"explicit","machines":["m1"],
		"spec":{"runtime":"codex","channel":"gw","model":"m1"},"permission_mode":"plan"}`); code != 200 {
		t.Fatalf("save pool: %d %s", code, raw)
	}

	outside := PlanTask{Pool: "only-m1", Machine: "box-2"}
	if err := s.applyTaskPool(ctx, &outside); err == nil {
		t.Fatalf("a task naming a computer outside its pool was placed on %q", outside.Machine)
	}

	none := ""
	inside := PlanTask{Pool: "only-m1", Machine: "box-1", MachinePolicy: machineFlexible, CallerPermission: &none}
	if err := s.applyTaskPool(ctx, &inside); err != nil {
		t.Fatal(err)
	}
	if inside.Machine != "m1" || inside.Launcher != "gw-codex" {
		t.Errorf("placed on %q with %q, want m1 with gw-codex", inside.Machine, inside.Launcher)
	}
	if inside.MachinePolicy != machineFixed {
		t.Errorf("machine_policy = %q: a detour could move the task to a computer outside its pool", inside.MachinePolicy)
	}
	if inside.Permission != proto.ModePlan || inside.CallerPermission == nil || *inside.CallerPermission != proto.ModePlan {
		t.Errorf("permission = %q, the start's own = %v: the start would not settle from the pool's mode", inside.Permission, inside.CallerPermission)
	}

	own := "acceptEdits"
	named := PlanTask{Pool: "only-m1", Permission: own, CallerPermission: &own}
	if err := s.applyTaskPool(ctx, &named); err != nil {
		t.Fatal(err)
	}
	if named.Permission != own || *named.CallerPermission != own {
		t.Errorf("a mode the task named was replaced: %q / %q", named.Permission, *named.CallerPermission)
	}
	readonly := PlanTask{Pool: "only-m1", Readonly: true, CallerPermission: &none}
	if err := s.applyTaskPool(ctx, &readonly); err != nil {
		t.Fatal(err)
	}
	if readonly.Permission != "" || *readonly.CallerPermission != "" {
		t.Errorf("a read-only task took the pool's mode: %q / %q", readonly.Permission, *readonly.CallerPermission)
	}
}

// A candidate cannot name a launcher and a runtime that launcher does not run.
func TestExecutionPoolRejectsALauncherOfAnotherRuntime(t *testing.T) {
	_, mux := poolRoutingFleet(t)
	for body, want := range map[string]int{
		`{"launcher":"gw-codex","spec":{"runtime":"codex","channel":"gw","model":"m1"}}`:  200,
		`{"launcher":"gw-codex","spec":{"model":"m1"}}`:                                   200,
		`{"launcher":"gw-codex","spec":{"runtime":"claude","channel":"gw","model":"m1"}}`: 400,
		// The same runtime on another channel: the pool would check one account and start on the other.
		`{"launcher":"gw-codex","spec":{"runtime":"codex","channel":"native:codex"}}`: 400,
	} {
		if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/coding", body); code != want {
			t.Errorf("PUT %s = %d %s, want %d", body, code, raw, want)
		}
	}
}

// When an agent/caller passes a model override matching one of the pool's fallback candidates, resolution picks that
// exact candidate (and its matching engine/channel) rather than blindly overriding candidate 0.
func TestExecutionPoolResolveMatchesFallbackModelOverride(t *testing.T) {
	s, mux := poolRoutingFleet(t)
	ctx := context.Background()

	// Seed a two-model channel so the pool can declare distinct primary + fallback models.
	const multiModelChannel = `{"base_url":"https://gw.example.com","api_key":"` + fakeKey + `",
		"endpoints":["anthropic_messages","openai_responses"],
		"models":[{"canonical":"m-opus","efforts":["low","high"]},{"canonical":"m-gpt","efforts":["low","high"]}],
		"bindings":[{"runtime":"claude","alias":"gw-claude"},{"runtime":"codex","alias":"gw-codex","model":"m-gpt"}]}`
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw", multiModelChannel); code != 200 {
		t.Fatalf("seed multi-model channel: %d %s", code, raw)
	}

	// Mixed node pool: candidate 0 is claude + m-opus, candidate 1 is codex + m-gpt.
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/multi", `{"name":"Multi","candidates":[
		{"spec":{"runtime":"claude","channel":"gw","model":"m-opus"}},
		{"spec":{"runtime":"codex","channel":"gw","model":"m-gpt"}}
	]}`); code != 200 {
		t.Fatalf("save multi pool: %d %s", code, raw)
	}
	resDefault := resolvePool(t, mux, `{"pool":"multi"}`)
	if resDefault.Candidate != 0 || resDefault.Spec.Model != "m-opus" {
		t.Fatalf("default resolve = candidate %d model %q, want 0 / m-opus", resDefault.Candidate, resDefault.Spec.Model)
	}
	resPicked := resolvePool(t, mux, `{"pool":"multi","spec_override":{"model":"m-gpt"}}`)
	if resPicked.Candidate != 1 || resPicked.Spec.Runtime != "codex" || resPicked.Spec.Model != "m-gpt" {
		t.Fatalf("override resolve = candidate %d runtime %q model %q, want 1 / codex / m-gpt", resPicked.Candidate, resPicked.Spec.Runtime, resPicked.Spec.Model)
	}

	// Pure API pool with multiple fallback models: override selects matching candidate index.
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/api-multi", `{"kind":"api","candidates":[
		{"spec":{"channel":"gw","model":"m-opus"}},
		{"spec":{"channel":"gw","model":"m-gpt"}}
	]}`); code != 200 {
		t.Fatalf("save api-multi pool: %d %s", code, raw)
	}
	resAPI := resolvePool(t, mux, `{"pool":"api-multi","spec_override":{"model":"m-gpt"}}`)
	if resAPI.Candidate != 1 || resAPI.Spec.Model != "m-gpt" {
		t.Fatalf("api override resolve = candidate %d model %q, want 1 / m-gpt", resAPI.Candidate, resAPI.Spec.Model)
	}

	// Progressive-disclosure snapshot index lists node pools concisely (id + name only).
	snapPools := s.executionPoolsContext(ctx)
	if len(snapPools) != 1 || snapPools[0].ID != "multi" || snapPools[0].Name != "Multi" {
		t.Fatalf("executionPoolsContext = %+v, want [{ID:multi Name:Multi}]", snapPools)
	}
}

// Native local-login pool candidates stay late-bound when no launcher is pinned so companion-named native launchers
// and managed launchers shadowing nativeRT both save, re-save, and resolve cleanly.
func TestExecutionPoolNativeChannelUsesLateBoundLauncher(t *testing.T) {
	s, f, _ := modelService(t)
	mux := http.Handler(s)
	ctx := context.Background()
	f.devices = []Device{{ID: "m1", Name: "box-1", Online: true, Home: "/home/u1"}}
	if err := s.store().PutSetting(ctx, launchersZshrcKey, map[string][]proto.Launcher{
		"m1": {
			{Name: "antigravity", Agent: "agy", BuiltinCompanion: true},
			{Name: "claude-native", Agent: "claude", BuiltinCompanion: true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.store().PutSetting(ctx, launchersManagedKey, []storedLauncher{{
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "claude",
			Agent:   "claude",
			BaseURL: "https://gw.example.com",
		},
	}}); err != nil {
		t.Fatal(err)
	}

	// 1. Companion-named native launcher ("antigravity" for native:agy).
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/agy-local", `{
		"name":"Agy Local",
		"kind":"node",
		"spec":{"runtime":"agy","channel":"native:agy"}
	}`); code != 200 {
		t.Fatalf("save agy-local: %d %s", code, raw)
	}
	code, raw := launcherCall(t, mux, "GET", "/api/v1/execution/pools/agy-local", "")
	if code != 200 {
		t.Fatalf("GET agy-local: %d %s", code, raw)
	}
	var agyView proto.ExecutionPoolView
	if err := json.Unmarshal([]byte(raw), &agyView); err != nil {
		t.Fatal(err)
	}
	if agyView.Launcher != "" {
		t.Fatalf("saved native pool launcher = %q, want empty", agyView.Launcher)
	}
	res := resolvePool(t, mux, `{"pool":"agy-local"}`)
	if res.Verdict.Level != proto.CombinationAllowed || res.Machine != "m1" || res.Launcher != "antigravity" || res.Spec.Channel != "native:agy" {
		t.Fatalf("resolve agy-local = %+v", res)
	}

	// 2. Shadowed managed launcher named "claude" must not block native:claude resolution or re-save.
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/claude-local", `{
		"name":"Claude Local",
		"kind":"node",
		"spec":{"runtime":"claude","channel":"native:claude"}
	}`); code != 200 {
		t.Fatalf("save claude-local: %d %s", code, raw)
	}
	res = resolvePool(t, mux, `{"pool":"claude-local"}`)
	if res.Verdict.Level != proto.CombinationAllowed || res.Machine != "m1" || res.Launcher != "claude-native" || res.Spec.Channel != "native:claude" {
		t.Fatalf("resolve claude-local = %+v", res)
	}
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/claude-local", `{
		"name":"Claude Local Renamed",
		"kind":"node",
		"spec":{"runtime":"claude","channel":"native:claude"}
	}`); code != 200 {
		t.Fatalf("re-save claude-local: %d %s", code, raw)
	}

	// 3. Unreported native channel still saves cleanly and strips placeholder "default".
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/codex-unreported", `{
		"name":"Codex Pending",
		"kind":"node",
		"spec":{"channel":"native:codex","model":"default"}
	}`); code != 200 {
		t.Fatalf("save unreported native:codex: %d %s", code, raw)
	}
	code, raw = launcherCall(t, mux, "GET", "/api/v1/execution/pools/codex-unreported", "")
	if code != 200 {
		t.Fatalf("GET codex-unreported: %d %s", code, raw)
	}
	var codexView proto.ExecutionPoolView
	if err := json.Unmarshal([]byte(raw), &codexView); err != nil {
		t.Fatal(err)
	}
	if codexView.Launcher != "" || codexView.Spec.Runtime != "codex" || codexView.Spec.Model != "" {
		t.Fatalf("saved unreported native:codex = launcher:%q spec:%+v", codexView.Launcher, codexView.Spec)
	}
}

// Native and gateway candidates normalize placeholder/listed models consistently on save, and runtime-optional
// passthrough channels with discovered models accept arbitrary custom model IDs while fixed channels reject them.
func TestExecutionPoolCandidateModelNormalizationAndPassthroughPolicy(t *testing.T) {
	s, mux := poolRoutingFleet(t)
	ctx := context.Background()

	s.cacheLauncherModelRows(ctx, "m1", "claude", []proto.AgentModel{
		{ID: "claude-sonnet-4-6", Name: "Claude Sonnet 4.6", Efforts: []string{"low", "medium", "high"}},
	})

	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/native-norm", `{
		"name":"Native Norm",
		"kind":"node",
		"candidates":[
			{"spec":{"runtime":"claude","channel":"native:claude","model":"claude-sonnet-4-6-high"}},
			{"spec":{"runtime":"claude","channel":"native:claude","model":"default"}},
			{"spec":{"runtime":"claude","channel":"native:claude","model":"custom-unlisted-model"}}
		]
	}`); code != 200 {
		t.Fatalf("save native-norm: %d %s", code, raw)
	}
	code, raw := launcherCall(t, mux, "GET", "/api/v1/execution/pools/native-norm", "")
	if code != 200 {
		t.Fatalf("GET native-norm: %d %s", code, raw)
	}
	var normView proto.ExecutionPoolView
	if err := json.Unmarshal([]byte(raw), &normView); err != nil {
		t.Fatal(err)
	}
	if len(normView.Candidates) != 3 ||
		normView.Candidates[0].Spec.Model != "claude-sonnet-4-6" || normView.Candidates[0].Spec.Effort != "high" ||
		normView.Candidates[1].Spec.Model != "" ||
		normView.Candidates[2].Spec.Model != "custom-unlisted-model" {
		t.Fatalf("native-norm candidates = %+v", normView.Candidates)
	}

	passthroughChannel := `{
		"display_name":"Open Gateway",
		"base_url":"https://open-gw.example.com",
		"endpoints":["anthropic_messages","openai_responses"],
		"model_policy":{"mode":"passthrough"},
		"models":[{"canonical":"m1","efforts":["low","high"]}]
	}`
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/open-gw", passthroughChannel); code != 200 {
		t.Fatalf("seed open-gw: %d %s", code, raw)
	}
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/gw-passthrough", `{
		"name":"Gateway Passthrough",
		"kind":"node",
		"candidates":[
			{"spec":{"channel":"open-gw","model":"super-relay/model_api/seed-serving-dev-test-20261128"}},
			{"spec":{"channel":"open-gw","model":"m1-high"}},
			{"spec":{"channel":"open-gw","model":"default"}}
		]
	}`); code != 200 {
		t.Fatalf("save gw-passthrough: %d %s", code, raw)
	}
	code, raw = launcherCall(t, mux, "GET", "/api/v1/execution/pools/gw-passthrough", "")
	if code != 200 {
		t.Fatalf("GET gw-passthrough: %d %s", code, raw)
	}
	var gwView proto.ExecutionPoolView
	if err := json.Unmarshal([]byte(raw), &gwView); err != nil {
		t.Fatal(err)
	}
	if gwView.Candidates[0].Spec.Model != "super-relay/model_api/seed-serving-dev-test-20261128" ||
		gwView.Candidates[1].Spec.Model != "m1" || gwView.Candidates[1].Spec.Effort != "high" ||
		gwView.Candidates[2].Spec.Model != "" {
		t.Fatalf("gw-passthrough candidates = %+v", gwView.Candidates)
	}

	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/gw-fixed-bad", `{
		"name":"Gateway Fixed Bad",
		"kind":"node",
		"spec":{"channel":"gw","model":"not-offered-model"}
	}`); code != 400 {
		t.Fatalf("PUT fixed gateway unlisted model = %d %s, want 400", code, raw)
	}
}

// Effort-suffixed native models (such as Antigravity's gemini-4-neon-low/medium/high/xhigh) normalize and resolve
// to the exact concrete wire variant matching the requested effort across save, resolve, and applyTaskPool.
func TestExecutionPoolResolvesSuffixedEffortVariantsEndToEnd(t *testing.T) {
	s, f, _ := modelService(t)
	mux := http.Handler(s)
	ctx := context.Background()

	f.devices = []Device{{ID: "m1", Name: "box-1", Online: true, Home: "/home/u1"}}
	f.sessions["m1"] = nil
	if err := s.store().PutSetting(ctx, launchersZshrcKey, map[string][]proto.Launcher{
		"m1": {{Name: "agy", Agent: "agy"}},
	}); err != nil {
		t.Fatal(err)
	}
	s.cacheLauncherModelRows(ctx, "m1", "agy", []proto.AgentModel{
		{ID: "gemini-4-neon-low", Name: "Gemini 4 Neon (Low)", Efforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "low"},
		{ID: "gemini-4-neon-medium", Name: "Gemini 4 Neon (Medium)", Efforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "medium"},
		{ID: "gemini-4-neon-high", Name: "Gemini 4 Neon (High)", Efforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "high"},
		{ID: "gemini-4-neon-xhigh", Name: "Gemini 4 Neon (XHigh)", Efforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "xhigh"},
		{ID: "claude-opus-5-5-low", Name: "Claude Opus 5.5 (Low)", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "low"},
		{ID: "claude-opus-5-5-medium", Name: "Claude Opus 5.5 (Medium)", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium"},
		{ID: "claude-opus-5-5-high", Name: "Claude Opus 5.5 (High)", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "high"},
	})

	// 1. Folded base model + xhigh effort saves and resolves to concrete gemini-4-neon-xhigh.
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/pools/agy-folded", `{
		"name":"Agy Folded",
		"kind":"node",
		"candidates":[
			{"spec":{"runtime":"agy","channel":"native:agy","model":"gemini-4-neon","effort":"xhigh"}},
			{"spec":{"runtime":"agy","channel":"native:agy","model":"gemini-4-neon-medium","effort":"high"}},
			{"spec":{"runtime":"agy","channel":"native:agy","model":"claude-opus-5-5","effort":"xhigh"}},
			{"spec":{"runtime":"agy","channel":"native:agy","model":"gemini-4-neon-low"}}
		]
	}`); code != 200 {
		t.Fatalf("save agy-folded: %d %s", code, raw)
	}
	code, raw := launcherCall(t, mux, "GET", "/api/v1/execution/pools/agy-folded", "")
	if code != 200 {
		t.Fatalf("GET agy-folded: %d %s", code, raw)
	}
	var view proto.ExecutionPoolView
	if err := json.Unmarshal([]byte(raw), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Candidates) != 4 ||
		view.Candidates[0].Spec.Model != "gemini-4-neon-xhigh" ||
		view.Candidates[1].Spec.Model != "gemini-4-neon-high" ||
		view.Candidates[2].Spec.Model != "claude-opus-5-5-high" ||
		view.Candidates[3].Spec.Model != "gemini-4-neon-low" {
		t.Fatalf("saved candidates = %+v", view.Candidates)
	}

	// 2. Resolve and applyTaskPool emit the concrete variant ID and wire model.
	res := resolvePool(t, mux, `{"pool":"agy-folded"}`)
	if res.Verdict.Level == proto.CombinationBlocked || res.Spec.Model != "gemini-4-neon-xhigh" ||
		res.Verdict.WireModel != "gemini-4-neon-xhigh" || res.Verdict.WireEffort != "" {
		t.Fatalf("resolve agy-folded = spec:%+v verdict:%+v", res.Spec, res.Verdict)
	}
	task := &PlanTask{Pool: "agy-folded"}
	if err := s.applyTaskPool(ctx, task); err != nil {
		t.Fatalf("applyTaskPool agy-folded: %v", err)
	}
	if task.Model != "gemini-4-neon-xhigh" || task.Launcher != "agy" {
		t.Fatalf("applied task = model:%q effort:%q launcher:%q", task.Model, task.Effort, task.Launcher)
	}

	// 3. Effort clamping notice when base model lacks requested effort level.
	decl := s.execDecl(ctx)
	clamped := decl.judge(proto.ExecutionSpec{Runtime: "agy", Channel: "native:agy", Model: "claude-opus-5-5", Effort: "xhigh"}, "m1")
	if clamped.wireModel != "claude-opus-5-5-high" || clamped.wireEffort != "" || !slices.ContainsFunc(clamped.reasons, func(r execReason) bool {
		return r.code == proto.ReasonEffortClamped
	}) {
		t.Fatalf("clamped verdict = wireModel:%q wireEffort:%q reasons:%+v", clamped.wireModel, clamped.wireEffort, clamped.reasons)
	}
}
