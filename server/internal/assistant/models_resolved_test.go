package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestModelsResolvedChainWarningsAndDeduplicatedProbe(t *testing.T) {
	s, f, st := modelService(t)
	ctx := context.Background()
	f.hello.Models.Launchers = map[string][]ConfiguredLauncher{
		"server": {{Launcher: proto.Launcher{Name: "codex", Agent: "codex"}, AgentType: "codex"}},
	}
	f.zshrc = map[string][]proto.Launcher{
		"server": {{Name: "codex", Agent: "codex", Source: "zshrc"}},
	}
	if err := st.PutSetting(ctx, modelRecordKey("assistant"), modelRecord{
		Revision: 0,
		Binding:  ModelBinding{Provider: "launcher.codex"},
	}); err != nil {
		t.Fatal(err)
	}

	codexSettingsCalls := 0
	f.answerNode("codex.settings", func(_ string, _ json.RawMessage) (any, error) {
		codexSettingsCalls++
		return map[string]any{
			"settings": []map[string]any{
				{
					"key":           "model",
					"value":         nil,
					"ignored_value": "GPT-6.2 Sol",
					"options":       []string{"gpt-6.2-sol", "gpt-5.5"},
					"detail":        `Saved model "GPT-6.2 Sol" in config.toml is invalid and cannot be sent by Codex. Use "gpt-6.2-sol" instead, or clear it.`,
				},
				{
					"key":     "model_reasoning_effort",
					"value":   "high",
					"default": "medium",
				},
			},
		}, nil
	})
	f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, _ json.RawMessage) (any, error) {
		return proto.LauncherModels{
			Agent: "codex",
			Models: []proto.AgentModel{
				{ID: "gpt-6.2-sol", Name: "GPT-6.2 Sol", Efforts: []string{"low", "high"}, DefaultEffort: "low", Default: true},
			},
			LocalDefault: &proto.LocalCLIDefault{
				Model:          "gpt-6.2-sol",
				ModelName:      "GPT-6.2 Sol",
				Effort:         "high",
				OriginFile:     "~/.codex/config.toml",
				SettingsTarget: "codex",
				Warning:        `Saved model "GPT-6.2 Sol" in config.toml is invalid and cannot be sent by Codex. Use "gpt-6.2-sol" instead, or clear it.`,
				IgnoredModel:   "GPT-6.2 Sol",
				SuggestedModel: "gpt-6.2-sol",
			},
		}, nil
	})

	r := request(s, http.MethodGet, "/api/v1/model-config", "")
	if r.Code != http.StatusOK {
		t.Fatalf("GET /model-config = %d %s", r.Code, r.Body.String())
	}
	if codexSettingsCalls != 1 {
		t.Fatalf("expected request-scoped memo to call codex.settings once, got %d", codexSettingsCalls)
	}
	var catalog struct {
		Purposes []ModelPurpose `json:"purposes"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	var assistantPurpose ModelPurpose
	for _, p := range catalog.Purposes {
		if p.ID == "assistant" {
			assistantPurpose = p
			break
		}
	}
	er := assistantPurpose.EffectiveResolved
	if er == nil || er.OriginKind != "local_cli" || er.OriginFile != "~/.codex/config.toml" ||
		er.JumpTarget != "agent:codex" || er.WarningTarget != "agent:codex" ||
		er.IgnoredModel != "GPT-6.2 Sol" || er.SuggestedModel != "gpt-6.2-sol" ||
		er.Effort != "high" || !strings.Contains(er.Warning, "gpt-6.2-sol") {
		t.Fatalf("unexpected assistant effective_resolved: %+v", er)
	}

	// Resolved warning localizes with Accept-Language rather than leaking raw English node detail.
	for _, tc := range []struct {
		lang string
		want string
	}{
		{"zh-Hans", "请改用“gpt-6.2-sol”"},
		{"ja", "代わりに「gpt-6.2-sol」"},
	} {
		lrec := httptest.NewRecorder()
		lreq := httptest.NewRequest(http.MethodGet, "/api/v1/model-config", nil)
		lreq.Header.Set("Accept-Language", tc.lang)
		s.ServeHTTP(lrec, withRequestLang(lreq))
		if lrec.Code != http.StatusOK {
			t.Fatalf("%s GET /model-config = %d %s", tc.lang, lrec.Code, lrec.Body.String())
		}
		var lcat struct {
			Purposes []ModelPurpose `json:"purposes"`
		}
		if err := json.Unmarshal(lrec.Body.Bytes(), &lcat); err != nil {
			t.Fatal(err)
		}
		var localizedAssistant ModelPurpose
		for _, p := range lcat.Purposes {
			if p.ID == "assistant" {
				localizedAssistant = p
				break
			}
		}
		if localizedAssistant.EffectiveResolved == nil || !strings.Contains(localizedAssistant.EffectiveResolved.Warning, tc.want) {
			t.Fatalf("%s expected warning containing %q, got %+v", tc.lang, tc.want, localizedAssistant.EffectiveResolved)
		}
	}

	// Scheduled tasks inherits assistant -> carries JumpTarget purpose:assistant + WarningTarget agent:codex.
	sched := purposeOf(t, s, "schedule")
	if sched.EffectiveResolved == nil || sched.EffectiveResolved.OriginKind != "purpose" ||
		sched.EffectiveResolved.JumpTarget != "purpose:assistant" ||
		sched.EffectiveResolved.WarningTarget != "agent:codex" ||
		sched.EffectiveResolved.IgnoredModel != "GPT-6.2 Sol" {
		t.Fatalf("unexpected schedule effective_resolved: %+v", sched.EffectiveResolved)
	}

	// Once launchers.models populates the cache with a clean LocalDefault & model rows, model_efforts & model_name resolve cleanly.
	s.models.cacheMu.Lock()
	s.models.localDefaults = nil
	s.models.localDefaultsAt = nil
	s.models.cacheMu.Unlock()
	mr := request(s, http.MethodGet, "/api/v1/model-config/providers/launcher.codex/models", "")
	if mr.Code != http.StatusOK {
		t.Fatalf("GET provider models = %d %s", mr.Code, mr.Body.String())
	}
	updated := purposeOf(t, s, "assistant")
	if updated.EffectiveResolved == nil || updated.EffectiveResolved.Model != "gpt-6.2-sol" ||
		updated.EffectiveResolved.ModelName != "GPT-6.2 Sol" ||
		!slices.Equal(updated.EffectiveResolved.ModelEfforts, []string{"low", "high"}) {
		t.Fatalf("expected cached launcher rows + local_default in effective_resolved, got %+v", updated.EffectiveResolved)
	}
}

func TestModelsResolvedManagedProviderAndProfilesPinResolved(t *testing.T) {
	s, _, st := modelService(t)
	ctx := context.Background()
	sealed, err := s.sealKey("sk-test")
	if err != nil {
		t.Fatal(err)
	}
	putLaunchers(t, s, storedLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name:   "fast",
			Kind:   "api",
			API:    "responses",
			Model:  "gpt-6.2-sol",
			Effort: "high",
			Models: []proto.ProviderModel{{ID: "gpt-6.2-sol", Name: "GPT-6.2 Sol", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium"}},
		},
		KeySealed: sealed,
	})
	if err := st.PutSetting(ctx, modelRecordKey("assistant"), modelRecord{
		Revision: 1,
		Binding:  ModelBinding{Provider: "launcher.fast"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, modelRecordKey("agent.new"), modelRecord{
		Revision: 1,
		Binding:  ModelBinding{Provider: "launcher.fast"},
	}); err != nil {
		t.Fatal(err)
	}

	// Capture with pin_resolved: true freezes concrete provider/model/effort on purposes and tiers.
	r := request(s, http.MethodPut, "/api/v1/model-profiles/pinned", `{"revision":0,"name":"Pinned","capture":true,"pin_resolved":true}`)
	if r.Code != http.StatusOK {
		t.Fatalf("capture pin_resolved = %d %s", r.Code, r.Body.String())
	}
	v := profilesOf(t, s)
	if len(v.Profiles) != 1 {
		t.Fatalf("expected 1 profile, got %d", len(v.Profiles))
	}
	prof := v.Profiles[0]
	if prof.Purposes["assistant"].Provider != "launcher.fast" || prof.Purposes["assistant"].Model != "gpt-6.2-sol" ||
		prof.Purposes["assistant"].Effort != "high" {
		t.Fatalf("expected pinned concrete fields on captured purpose, got %+v", prof.Purposes["assistant"])
	}
	if prof.Tiers["core"].Model != "gpt-6.2-sol" || prof.Tiers["core"].Effort != "high" {
		t.Fatalf("expected concrete core tier model/effort, got %+v", prof.Tiers["core"])
	}
	pr := prof.PurposesResolved["assistant"]
	if pr.Model != "gpt-6.2-sol" || pr.ModelName != "GPT-6.2 Sol" || pr.Effort != "high" ||
		!slices.Equal(pr.ModelEfforts, []string{"low", "medium", "high"}) {
		t.Fatalf("unexpected PurposesResolved: %+v", prof.PurposesResolved)
	}
	tr := prof.TiersResolved["core"]
	if tr.Model != "gpt-6.2-sol" || tr.ModelName != "GPT-6.2 Sol" || tr.Effort != "high" {
		t.Fatalf("unexpected TiersResolved: %+v", prof.TiersResolved)
	}
}
