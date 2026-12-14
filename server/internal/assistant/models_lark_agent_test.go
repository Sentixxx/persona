package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Exercise the actual extension conversation route and the node's launch parameters, not only resolution.
func TestLarkAgentModelOverrideAndReset(t *testing.T) {
	s, f, st := modelService(t)
	ctx := context.Background()
	inherited := ModelBinding{Provider: "launcher.claude", Model: "agents-default", Effort: "medium"}
	setModel(t, s, "agent.new", inherited)
	legacy := modelRecord{Revision: 42, Binding: ModelBinding{Provider: "launcher.retired", Model: "retired", Effort: "low"}}
	if err := st.PutSetting(ctx, modelKey(purposeLarkAgent), legacy); err != nil {
		t.Fatal(err)
	}
	putLaunchers(t, s, storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "lark-custom", Model: "provider-default"}})

	assertState := func(want ModelBinding, revision int64, overridden bool) {
		t.Helper()
		p := purposeOf(t, s, purposeLarkAgent)
		if p.Effective != want || p.Revision != revision || p.CategoryID != "agent.new" || p.Parent != "agent.new" ||
			!slices.Equal(p.Fields, []string{"provider", "model", "effort", "permission_mode"}) {
			t.Fatalf("purpose: %+v; want binding %+v at revision %d", p, want, revision)
		}
		if overridden {
			if p.Override != want || p.InheritedFrom != "" {
				t.Fatalf("independent binding not exposed: %+v", p)
			}
		} else if p.Override != (ModelBinding{}) || p.InheritedFrom == "" {
			t.Fatalf("inheritance not exposed: %+v", p)
		}
		w := request(s, http.MethodPost, "/api/v1/assistant/conversations", `{"purpose":"lark.agent","prompt":"Model configuration test only"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("conversation: %d %s", w.Code, w.Body.String())
		}
		var out struct {
			Session proto.Session `json:"session"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Session.Launcher != want.Provider[len("launcher."):] {
			t.Fatalf("session launcher: %s", out.Session.Launcher)
		}
		f.mu.Lock()
		send := f.sends[len(f.sends)-1]
		f.mu.Unlock()
		if send["launcher"] != want.Provider[len("launcher."):] || send["model"] != want.Model || send["effort"] != want.Effort || send["model_fingerprint"] == "" {
			t.Fatalf("node startup: %+v; want %+v", send, want)
		}
		t.Logf("node startup launcher=%s model=%s effort=%s revision=%d", send["launcher"], send["model"], send["effort"], revision)
		var untouched modelRecord
		if _, err := st.Setting(ctx, modelKey(purposeLarkAgent), &untouched); err != nil || !reflect.DeepEqual(untouched, legacy) {
			t.Fatalf("dormant record changed: %+v %v", untouched, err)
		}
		if b, err := s.resolveModel(ctx, "inbox.agent"); err != nil || b != inherited {
			t.Fatalf("another Agents purpose changed: %+v %v", b, err)
		}
	}

	t.Run("no override ignores dormant record", func(t *testing.T) { assertState(inherited, 0, false) })
	custom := ModelBinding{Provider: "launcher.lark-custom", Model: "lark-selected", Effort: "high"}
	w := modelRequest(s, http.MethodPut, purposeLarkAgent, `{"revision":0,"provider":"launcher.lark-custom","model":"lark-selected","effort":"high"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	t.Run("explicit override reaches node", func(t *testing.T) { assertState(custom, 1, true) })
	// A sparse update keeps the provider and model; both verbs share optimistic locking.
	w = modelRequest(s, http.MethodPatch, purposeLarkAgent, `{"revision":1,"effort":"xhigh"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("sparse update: %d %s", w.Code, w.Body.String())
	}
	custom.Effort = "xhigh"
	assertState(custom, 2, true)
	for _, method := range []string{http.MethodPut, http.MethodPatch} {
		w = modelRequest(s, method, purposeLarkAgent, `{"revision":0,"model":"stale"}`)
		if w.Code != http.StatusConflict {
			t.Fatalf("%s stale write: %d %s", method, w.Code, w.Body.String())
		}
	}
	w = modelRequest(s, http.MethodPut, purposeLarkAgent, `{"revision":2,"provider":null,"model":null,"effort":null}`)
	if w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body.String())
	}
	t.Run("reset follows Agents again", func(t *testing.T) { assertState(inherited, 3, false) })
	inherited.Model = "agents-changed"
	setModel(t, s, "agent.new", inherited)
	assertState(inherited, 3, false)
	// The saved override survives a manager restart, without restoring the retired namespace.
	s2 := newServiceOn(t, f, st)
	p := purposeOf(t, s2, purposeLarkAgent)
	if p.Revision != 3 || p.Override != (ModelBinding{}) || p.Effective != inherited {
		t.Fatalf("restart: %+v", p)
	}
}

func TestLarkAgentModelValidationAndProviderUse(t *testing.T) {
	s, _, _ := modelService(t)
	putLaunchers(t, s, storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "lark-custom"}})
	for _, body := range []string{
		`{"provider":"launcher.lark-custom"}`,
		`{"revision":0,"provider":"launcher.missing"}`,
		`{"revision":0,"effort":"unsupported"}`,
		`{"revision":0,"effort":"off"}`,
		`{"revision":0,"effort":"none"}`,
	} {
		if w := modelRequest(s, http.MethodPut, purposeLarkAgent, body); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid %s: %d %s", body, w.Code, w.Body.String())
		}
	}
	putLaunchers(t, s, storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "lark-custom"}}, storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "codex-custom"}})
	if w := modelRequest(s, http.MethodPut, purposeLarkAgent, `{"revision":0,"provider":"launcher.codex-custom","model":"selected","effort":"high"}`); w.Code != http.StatusOK {
		t.Fatalf("Codex effort rejected: %d %s", w.Code, w.Body.String())
	}
	if w := modelRequest(s, http.MethodPut, purposeLarkAgent, `{"revision":1,"provider":"launcher.lark-custom","model":"selected"}`); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	uses, err := s.providerModelUses(context.Background(), "launcher.lark-custom")
	if err != nil || len(uses) != 1 {
		t.Fatalf("override provider not protected: %v %v", uses, err)
	}
	if w := request(s, http.MethodDelete, "/api/v1/launchers/lark-custom", ""); w.Code == http.StatusOK {
		t.Fatalf("provider in use deleted: %s", w.Body.String())
	}
	for _, id := range []string{"inbox.judge", "translate"} {
		p := purposeOf(t, s, id)
		w := modelRequest(s, http.MethodPut, id, fmt.Sprintf(`{"revision":%d,"model":"other"}`, p.Revision))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s became writable: %d %s", id, w.Code, w.Body.String())
		}
	}
}

func TestLarkAgentModelConfigCompatibilityAndInheritance(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	l := s.requestCtxLang(ctx)
	f.mu.Lock()
	f.hello.Models.AI.API = "messages"
	f.hello.Models.AI.BaseURL = "https://api.example.invalid"
	f.hello.Models.AI.Model = "legacy-model"
	f.zshrc = map[string][]proto.Launcher{
		"server": {
			{Name: "claude", Source: "zshrc", Agent: "claude"},
			{Name: "codex", Source: "zshrc", Agent: "codex"},
			{Name: "traex", Source: "zshrc", Agent: "traex"},
			{Name: "pi", Source: "zshrc", Agent: "pi"},
			{Name: "cursor", Source: "zshrc", Agent: "cursor"},
			{Name: "omp", Source: "zshrc", Agent: "omp"},
			{Name: "codex-app", Source: proto.SourceCodexApp, Agent: "codex"},
			{Name: "claude-desktop", Source: proto.SourceClaudeDesktop, Agent: "claude"},
			{Name: "agy-shell", Source: "zshrc", Agent: "agy", DisplayName: "Plain AGY"},
			{Name: "agy", Source: "agy", Agent: "agy", DisplayName: "Antigravity", Assistant: true},
		},
	}
	f.mu.Unlock()
	putLaunchers(t, s, apiProvider(t, s, "msgs", "messages"), apiProvider(t, s, "resp", "responses"))

	p := purposeOf(t, s, purposeLarkAgent)
	for _, want := range []string{"launcher.claude", "launcher.codex", "launcher.msgs", "launcher.agy"} {
		if !slices.Contains(p.ProviderIDs, want) {
			t.Fatalf("lark.agent missing compatible provider %s: %v", want, p.ProviderIDs)
		}
	}
	for _, forbid := range []string{"launcher.traex", "launcher.pi", "launcher.cursor", "launcher.omp", "launcher.codex-app", "launcher.claude-desktop", "launcher.agy-shell", "launcher.resp", "legacy.ai"} {
		if slices.Contains(p.ProviderIDs, forbid) {
			t.Fatalf("lark.agent offered incompatible provider %s: %v", forbid, p.ProviderIDs)
		}
	}

	wantErr := i18n.T(l, "assistant-models.err_lark_agent_launcher")
	// Direct saves without a model must reject traex, pi, cursor, plain agy, omp, and non-Messages APIs.
	for _, bad := range []string{"launcher.traex", "launcher.pi", "launcher.cursor", "launcher.omp", "launcher.agy-shell", "launcher.resp", "legacy.ai"} {
		w := modelRequest(s, http.MethodPatch, purposeLarkAgent, fmt.Sprintf(`{"revision":0,"provider":%q}`, bad))
		if w.Code != http.StatusBadRequest || errorOf(t, w.Body.Bytes()) != wantErr {
			t.Fatalf("save %s on lark.agent = %d %s; want 400 %q", bad, w.Code, w.Body.String(), wantErr)
		}
	}

	// Online modelCheck must also reject a wrapper whose probed agent is traex.
	f.mu.Lock()
	f.zshrc["server"] = append(f.zshrc["server"], proto.Launcher{Name: "mystery-wrap", Source: "zshrc"})
	f.mu.Unlock()
	s.invalidateLauncherListCache("server")
	s.zshrcLaunchers(ctx, true)
	f.answerNode(assistantwire.DeviceLaunchersModelCheck, func(string, json.RawMessage) (any, error) {
		return map[string]any{"agent": "traex"}, nil
	})
	if w := modelRequest(s, http.MethodPatch, purposeLarkAgent, `{"revision":0,"provider":"launcher.mystery-wrap","model":"m1"}`); w.Code != http.StatusBadRequest || errorOf(t, w.Body.Bytes()) != wantErr {
		t.Fatalf("modelCheck traex on lark.agent = %d %s; want 400 %q", w.Code, w.Body.String(), wantErr)
	}
	f.answerNode(assistantwire.DeviceLaunchersModelCheck, nil)

	// Inheriting traex or pi from agent.new surfaces clear incompatibility status (never "未验证").
	for _, tc := range []struct {
		provider string
		label    string
	}{
		{"launcher.traex", "traex"},
		{"launcher.pi", "pi"},
	} {
		setModel(t, s, "agent.new", ModelBinding{Provider: tc.provider})
		got := purposeOf(t, s, purposeLarkAgent)
		wantStatus := mc(l, "status_lark_agent_incompatible", i18n.Args{"launcher": tc.label})
		if got.Effective.Provider != tc.provider || got.Status != wantStatus || got.Status == modelUnverified || !got.ProviderIncompatible {
			t.Fatalf("inherited %s on lark.agent: effective=%+v status=%q incompatible=%v, want %q / true", tc.provider, got.Effective, got.Status, got.ProviderIncompatible, wantStatus)
		}
	}
	// Companion agy (Assistant=true) is compatible with lark.agent and clears the status.
	setModel(t, s, "agent.new", ModelBinding{Provider: "launcher.agy"})
	if got := purposeOf(t, s, purposeLarkAgent); got.Status != modelUnverified || got.ProviderIncompatible {
		t.Fatalf("lark.agent inheriting companion agy status = %q incompatible=%v, want %q / false", got.Status, got.ProviderIncompatible, modelUnverified)
	}
}

// A larkx request opens a new, separately routed conversation through the same channels.receive path for /agent and
// self-mention. Its first start and later turns use lark.agent; the main chat and another plugin keep their own model.
func TestLarkxChannelNewConversationUsesLarkPurpose(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	f.settings = &Settings{MachineID: "server", Main: "m1"}
	f.setSessions("server", proto.Session{SessionID: "m1", MachineID: "server", Assistant: true, Launcher: "claude"})
	setSettings(t, s, func(v *Settings) { v.Main = "m1"; v.MachineID = "server" })
	f.answerApp(AppChannels, ChannelsList, func(json.RawMessage) (any, error) {
		return map[string]any{"channels": []channel.View{
			{ID: "larkx", Name: "Lark", Kind: channel.KindIM, Source: channel.SourcePlugin, Installed: true, State: channel.StateConnected},
			{ID: "wechat", Name: "WeChat", Kind: channel.KindIM, Source: channel.SourcePlugin, Installed: true, State: channel.StateConnected},
		}}, nil
	})
	f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	putLaunchers(t, s,
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "lark-cheap", Agent: "claude", Model: "kuka"}},
		storedLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "main-opus", Agent: "claude", Model: "opus"}})
	v := channel.View{ID: "larkx", Kind: channel.KindIM, Source: channel.SourcePlugin}
	if err := s.updateChannel(ctx, v, nil, &channel.Target{Kind: channel.TargetNew}, nil); err != nil {
		t.Fatal(err)
	}
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.main-opus", Model: "opus-default", Effort: "high"})
	setModel(t, s, purposeLarkAgent, ModelBinding{Provider: "launcher.lark-cheap", Model: "kuka-t", Effort: "low"})

	if err := s.channelForward(ctx, "larkx", channel.Message{ID: "prefix-1", Text: "hello from /agent"}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if len(f.sends) != 1 {
		f.mu.Unlock()
		t.Fatalf("%d first starts, want one", len(f.sends))
	}
	first := f.sends[0]
	sid := ""
	for id := range f.known {
		sid = id
	}
	f.mu.Unlock()
	if sid == "" || first["launcher"] != "lark-cheap" || first["model"] != "kuka-t" || first["effort"] != "low" {
		t.Fatalf("larkx first start: %+v", first)
	}
	origins, _ := s.conversationOrigins()
	if origin, ref := origins[sid].origin, origins[sid].ref; origin != OriginChannel || ref != "larkx" {
		t.Fatalf("origin/ref = %q/%q, want %q/larkx", origin, ref, OriginChannel)
	}
	if got := s.conversationModelPurpose(ctx, "server", sid); got != purposeLarkAgent {
		t.Fatalf("later-turn purpose = %q, want %q", got, purposeLarkAgent)
	}
	// The next message in the same topic/chain has no explicit pick and must resolve the same purpose.
	params := map[string]any{"session_id": sid, "text": "follow up"}
	if err := s.sendModel(ctx, "server", sid, params, s.lang(ctx)); err != nil {
		t.Fatal(err)
	}
	if params["launcher"] != "lark-cheap" || params["model"] != "kuka-t" || params["effort"] != "low" {
		t.Fatalf("larkx later turn: %+v", params)
	}
	// Changing only the Lark purpose must change a later turn even though the session row still names the old launcher.
	setModel(t, s, purposeLarkAgent, ModelBinding{Provider: "launcher.lark-cheap", Model: "kuka-next", Effort: "high"})
	params = map[string]any{"session_id": sid, "text": "follow up after settings changed"}
	if err := s.sendModel(ctx, "server", sid, params, s.lang(ctx)); err != nil {
		t.Fatal(err)
	}
	if params["model"] != "kuka-next" || params["effort"] != "high" {
		t.Fatalf("larkx later turn did not follow the new purpose: %+v", params)
	}

	// A scheduled-task conversation keeps the ordinary schedule purpose even if Lark's override differs.
	setTasks(s, Task{ID: "task-1", Title: "Morning report", RunMachineID: "server", RunSessionID: "task-chat"})
	if got := s.conversationModelPurpose(ctx, "server", "task-chat"); got != "assistant" {
		t.Fatalf("scheduled conversation purpose = %q, want assistant (task start uses schedule/task binding)", got)
	}

	// After clearing the override, an existing unified-channel topic returns to its pre-change behavior instead of
	// having every send overwritten by the inherited assistant binding.
	setModel(t, s, purposeLarkAgent, ModelBinding{})
	params = map[string]any{"session_id": sid, "text": "back to inherited behavior"}
	if err := s.sendModel(ctx, "server", sid, params, s.lang(ctx)); err != nil {
		t.Fatal(err)
	}
	if params["model"] == "kuka-next" || params["launcher"] == "lark-cheap" {
		t.Fatalf("empty override still forced the Lark purpose on a later send: %+v", params)
	}

	// The main conversation itself keeps Main chat's purpose; this source never rewrites it.
	if got := s.conversationModelPurpose(ctx, "server", "m1"); got != purposeMain {
		t.Fatalf("main purpose = %q, want %q", got, purposeMain)
	}
}

func TestLarkxChannelExistingTopicKeepsItsModelUntilOverridden(t *testing.T) {
	service, hub, _ := modelService(t)
	ctx := t.Context()
	hub.setSessions("server", proto.Session{SessionID: "topic", MachineID: "server", Assistant: true, Agent: "claude", Launcher: "claude", Model: "existing"})
	service.originSet(ctx, "server", "topic", OriginChannel, "larkx", "")
	setModel(t, service, "agent.new", ModelBinding{Provider: "launcher.claude", Model: "agent-default"})
	setModel(t, service, "assistant", ModelBinding{Provider: "launcher.claude", Model: "default"})
	check := func(model string) {
		t.Helper()
		params := map[string]any{}
		if err := service.sendModel(ctx, "server", "topic", params, service.lang(ctx)); err != nil {
			t.Fatal(err)
		}
		if params["model"] != model {
			t.Fatalf("topic send = %+v, want model %q", params, model)
		}
	}
	check("existing")
	setModel(t, service, purposeLarkAgent, ModelBinding{Provider: "launcher.claude", Model: "override"})
	check("override")
	if got := service.conversationModelPurpose(ctx, "other", "topic"); got != "assistant" {
		t.Fatalf("wrong machine used %q", got)
	}
	setModel(t, service, purposeLarkAgent, ModelBinding{})
	check("existing")
	setModel(t, service, purposeLarkAgent, ModelBinding{Provider: "launcher.claude", Model: "override"})
	setSettings(t, service, func(cfg *Settings) {
		cfg.Main, cfg.MainMachineID, cfg.MachineID = "topic", "server", "other"
	})
	if service.larkAgentConversation(ctx, "server", "topic") {
		t.Fatal("a topic promoted to main still follows the channel override")
	}
}

func TestOtherPluginNewChannelConversationDoesNotUseLarkPurpose(t *testing.T) {
	s, f, _ := channelServiceForKind(t, channel.KindIM)
	ctx := context.Background()
	v := channel.View{ID: "examplechat", Kind: channel.KindIM, Source: channel.SourcePlugin}
	if err := s.updateChannel(ctx, v, nil, &channel.Target{Kind: channel.TargetNew}, nil); err != nil {
		t.Fatal(err)
	}
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.claude", Model: "ordinary-default", Effort: "medium"})
	setModel(t, s, purposeLarkAgent, ModelBinding{Provider: "launcher.claude", Model: "must-not-leak"})
	if err := s.channelForward(ctx, "examplechat", channel.Message{ID: "other-1", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sends) != 1 {
		t.Fatalf("%d starts, want one: %+v", len(f.sends), f.sends)
	}
	if f.sends[0]["model"] == "must-not-leak" || f.sends[0]["launcher"] == "other" {
		t.Fatalf("another channel inherited lark.agent: %+v", f.sends[0])
	}
}
