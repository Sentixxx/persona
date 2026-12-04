//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRefreshNativeChannelModelsMergesMachinesAndHydratesCatalog(t *testing.T) {
	s, f, _ := modelService(t)
	mux := http.Handler(s)
	ctx := context.Background()

	f.devices = []Device{
		{ID: "m1", Name: "box-1", Online: true, Home: "/home/u1"},
		{ID: "m2", Name: "box-2", Online: true, Home: "/home/u2"},
		{ID: "m3", Name: "box-3", Online: false, Home: "/home/u3"},
	}
	f.sessions["m1"] = nil
	f.sessions["m2"] = nil
	if err := s.store().PutSetting(ctx, launchersZshrcKey, map[string][]proto.Launcher{
		"m1": {{Name: "agy", Agent: "agy"}},
		"m2": {{Name: "antigravity", Agent: "agy", BuiltinCompanion: true}},
		"m3": {{Name: "agy", Agent: "agy"}},
	}); err != nil {
		t.Fatal(err)
	}
	f.agentModels = map[string][]proto.AgentModel{
		"agy": {
			{ID: "gemini-4-neon", Name: "Gemini 4 Neon", Efforts: []string{"low", "high"}},
			{ID: "claude-sonnet-4-6"},
		},
		"antigravity": {
			{ID: "claude-sonnet-4-6", Name: "Claude Sonnet 4.6", Efforts: []string{"medium", "high"}},
			{ID: "gemini-4-flash", Name: "Gemini 4 Flash"},
		},
	}

	code, raw := launcherCall(t, mux, "POST", "/api/v1/execution/channels/native:agy/refresh-models", `{}`)
	if code != 200 {
		t.Fatalf("refresh native:agy = %d %s", code, raw)
	}
	var resp struct {
		OK        bool                            `json:"ok"`
		Channel   string                          `json:"channel"`
		Models    []proto.ChannelModel            `json:"models"`
		Machines  []string                        `json:"machines"`
		ByMachine map[string][]proto.ChannelModel `json:"by_machine"`
		Code      string                          `json:"code"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || resp.Channel != "native:agy" || resp.Code != "" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if !slices.Equal(resp.Machines, []string{"m1", "m2"}) {
		t.Fatalf("machines = %v, want [m1 m2]", resp.Machines)
	}
	if len(resp.ByMachine["m1"]) != 2 || len(resp.ByMachine["m2"]) != 2 {
		t.Fatalf("by_machine = %+v, want 2 models on m1 and 2 on m2", resp.ByMachine)
	}

	var queried []string
	for _, c := range f.calls {
		if c.Method != assistantwire.DeviceLaunchersModels {
			continue
		}
		var pm map[string]any
		_ = json.Unmarshal(c.Params, &pm)
		if _, hasCfg := pm["configured"]; hasCfg {
			t.Fatalf("native refresh must never set configured=true on %s: %+v", c.Device, pm)
		}
		name, _ := pm["name"].(string)
		queried = append(queried, c.Device+":"+name)
	}
	if !slices.Equal(queried, []string{"m1:agy", "m2:antigravity"}) {
		t.Fatalf("queried = %v, want [m1:agy m2:antigravity]", queried)
	}
	wantIDs := []string{"gemini-4-neon", "claude-sonnet-4-6", "gemini-4-flash"}
	gotIDs := make([]string, len(resp.Models))
	for i, m := range resp.Models {
		gotIDs[i] = m.Canonical
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("merged models = %v, want %v", gotIDs, wantIDs)
	}
	// Missing name/efforts on m1's claude-sonnet-4-6 are filled from m2.
	if resp.Models[1].Name != "Claude Sonnet 4.6" || !slices.Equal(resp.Models[1].Efforts, []string{"medium", "high"}) {
		t.Fatalf("merged metadata = %+v", resp.Models[1])
	}

	// Subsequent GET /api/v1/execution/catalog hydrates merged multi-machine models from cache.
	code, catRaw := launcherCall(t, mux, "GET", "/api/v1/execution/catalog", "")
	if code != 200 {
		t.Fatalf("GET catalog = %d %s", code, catRaw)
	}
	var cat proto.ExecutionCatalog
	if err := json.Unmarshal([]byte(catRaw), &cat); err != nil {
		t.Fatal(err)
	}
	var nativeAgy *proto.ChannelSupply
	for i := range cat.Channels {
		if cat.Channels[i].Name == "native:agy" {
			nativeAgy = &cat.Channels[i]
			break
		}
	}
	if nativeAgy == nil || len(nativeAgy.Models) != 3 {
		t.Fatalf("hydrated native:agy channel = %+v, want 3 merged models", nativeAgy)
	}

	// Explicit machines filter queries only m2 and respects refresh=false cache hit.
	modelCallsBefore := 0
	for _, c := range f.calls {
		if c.Method == assistantwire.DeviceLaunchersModels {
			modelCallsBefore++
		}
	}
	code, raw = launcherCall(t, mux, "POST", "/api/v1/execution/channels/native:agy/refresh-models", `{"machines":["m2"],"refresh":false}`)
	if code != 200 {
		t.Fatalf("cached refresh m2 = %d %s", code, raw)
	}
	var m2Resp struct {
		Models    []proto.ChannelModel            `json:"models"`
		Machines  []string                        `json:"machines"`
		ByMachine map[string][]proto.ChannelModel `json:"by_machine"`
	}
	if err := json.Unmarshal([]byte(raw), &m2Resp); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m2Resp.Machines, []string{"m2"}) || len(m2Resp.Models) != 2 || len(m2Resp.ByMachine) != 1 || len(m2Resp.ByMachine["m2"]) != 2 {
		t.Fatalf("m2-scoped refresh should only return m2 models, got %+v", m2Resp)
	}
	modelCallsAfter := 0
	for _, c := range f.calls {
		if c.Method == assistantwire.DeviceLaunchersModels {
			modelCallsAfter++
		}
	}
	if modelCallsAfter != modelCallsBefore {
		t.Fatalf("expected cache hit without node launchers.models RPC when refresh=false, got %d new calls", modelCallsAfter-modelCallsBefore)
	}
}

func TestRefreshNativeChannelModelsAntiHijackAndErrorClassification(t *testing.T) {
	s, f, _ := modelService(t)
	mux := http.Handler(s)
	ctx := context.Background()

	f.devices = []Device{
		{ID: "m1", Name: "box-1", Online: true, Home: "/home/u1", ClaudeVersion: "2.1.1"},
	}
	f.sessions["m1"] = nil
	// A managed launcher named "claude" shadows plain claude; m1 has no separate native companion.
	if err := s.store().PutSetting(ctx, launchersManagedKey, []storedLauncher{{
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "claude",
			Agent:   "claude",
			BaseURL: "https://gw.example.com",
		},
	}}); err != nil {
		t.Fatal(err)
	}
	code, raw := launcherCall(t, mux, "POST", "/api/v1/execution/channels/native:claude/refresh-models", `{}`)
	if code != http.StatusUnauthorized {
		t.Fatalf("shadowed native:claude = %d %s, want 401 not_logged_in", code, raw)
	}
	for _, c := range f.calls {
		if c.Method == assistantwire.DeviceLaunchersModels {
			t.Fatalf("managed launcher named claude must never be queried for native:claude: %+v", c)
		}
	}
	var errBody map[string]any
	_ = json.Unmarshal([]byte(raw), &errBody)
	if errBody["code"] != "not_logged_in" {
		t.Fatalf("error code = %v, want not_logged_in", errBody["code"])
	}

	// Register a real native codex launcher and test quota_exhausted (429), models_empty (200), and node_offline (503).
	if err := s.store().PutSetting(ctx, launchersZshrcKey, map[string][]proto.Launcher{
		"m1": {{Name: "codex", Agent: "codex"}},
	}); err != nil {
		t.Fatal(err)
	}
	s.models.zshrcMu.Lock()
	s.models.zshrc = nil
	s.models.zshrcMu.Unlock()

	f.launcherModelsErr = map[string]error{
		"codex": errors.New("upstream 429 quota_exhausted: resets at 14:52 UTC"),
	}
	code, raw = launcherCall(t, mux, "POST", "/api/v1/execution/channels/native:codex/refresh-models", `{}`)
	if code != http.StatusTooManyRequests {
		t.Fatalf("quota error = %d %s, want 429", code, raw)
	}
	errBody = map[string]any{}
	_ = json.Unmarshal([]byte(raw), &errBody)
	if errBody["code"] != "quota_exhausted" {
		t.Fatalf("quota error code = %v, want quota_exhausted", errBody["code"])
	}

	f.launcherModelsErr = nil
	f.agentModels = map[string][]proto.AgentModel{"codex": {}}
	code, raw = launcherCall(t, mux, "POST", "/api/v1/execution/channels/native:codex/refresh-models", `{}`)
	if code != http.StatusOK {
		t.Fatalf("empty models = %d %s, want 200", code, raw)
	}
	var emptyResp map[string]any
	_ = json.Unmarshal([]byte(raw), &emptyResp)
	if emptyResp["code"] != "models_empty" {
		t.Fatalf("empty models code = %v, want models_empty", emptyResp["code"])
	}

	f.devices[0].Online = false
	code, raw = launcherCall(t, mux, "POST", "/api/v1/execution/channels/native:codex/refresh-models", `{}`)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("offline machine = %d %s, want 503", code, raw)
	}
	errBody = map[string]any{}
	_ = json.Unmarshal([]byte(raw), &errBody)
	if errBody["code"] != "node_offline" {
		t.Fatalf("offline error code = %v, want node_offline", errBody["code"])
	}
}

func TestRefreshNativeChannelModelsSeparatesMachinesAndCLIGatewayModels(t *testing.T) {
	s, f, _ := modelService(t)
	mux := http.Handler(s)
	ctx := context.Background()

	f.devices = []Device{
		{ID: "local", Name: "Local Host", Online: true, Home: "/home/local"},
		{ID: "devbox", Name: "Devbox", Online: true, Home: "/home/devbox"},
	}
	f.sessions["local"] = nil
	f.sessions["devbox"] = nil
	if err := s.store().PutSetting(ctx, launchersZshrcKey, map[string][]proto.Launcher{
		"local":  {{Name: "codex", Agent: "codex"}},
		"devbox": {{Name: "codex", Agent: "codex"}},
	}); err != nil {
		t.Fatal(err)
	}
	f.agentModels = map[string][]proto.AgentModel{
		"local:codex": {
			{ID: "gpt-6.2-sol", Name: "GPT-6.2-Sol", Efforts: []string{"low", "medium", "high", "xhigh", "max", "ultra"}},
			{ID: "gpt-6.1-sol", Name: "GPT-6.1-Sol"},
		},
		"devbox:codex": {
			{ID: "gpt-6.2-sol", Name: "GPT-6.2-Sol"},
			{ID: "auto/gpt-6.1-sol", Name: "GPT-6.1 Sol"},
			{ID: "super-relay/model_api/seed-serving-dev-test-20261128", Name: "seed-serving-dev-test-20261128 · Super Relay"},
			{ID: "grok/grok-4.7", Name: "Grok 4.7 · Grok"},
		},
	}

	// 1. All-machines refresh returns first-class per-machine groups and keeps relay aliases out of native models.
	code, raw := launcherCall(t, mux, "POST", "/api/v1/execution/channels/native:codex/refresh-models", `{}`)
	if code != http.StatusOK {
		t.Fatalf("refresh all native:codex = %d %s", code, raw)
	}
	var resp struct {
		OK            bool                            `json:"ok"`
		Models        []proto.ChannelModel            `json:"models"`
		GatewayModels []proto.ChannelModel            `json:"gateway_models"`
		Machines      []string                        `json:"machines"`
		ByMachine     map[string][]proto.ChannelModel `json:"by_machine"`
		MachineGroups []nativeMachineModelGroup       `json:"machine_groups"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || !slices.Equal(resp.Machines, []string{"local", "devbox"}) {
		t.Fatalf("unexpected top-level response: %+v", resp)
	}
	if len(resp.Models) != 2 || resp.Models[0].Canonical != "gpt-6.2-sol" || resp.Models[1].Canonical != "gpt-6.1-sol" {
		t.Fatalf("native merged models leaked relay items: %+v", resp.Models)
	}
	if len(resp.GatewayModels) != 3 {
		t.Fatalf("gateway_models = %+v, want 3 relay items", resp.GatewayModels)
	}
	if len(resp.MachineGroups) != 2 {
		t.Fatalf("machine_groups = %+v, want 2 groups", resp.MachineGroups)
	}
	if resp.MachineGroups[0].MachineID != "local" || resp.MachineGroups[0].Source != "native" ||
		len(resp.MachineGroups[0].Models) != 2 || len(resp.MachineGroups[0].GatewayModels) != 0 {
		t.Fatalf("local group = %+v", resp.MachineGroups[0])
	}
	if resp.MachineGroups[1].MachineID != "devbox" || resp.MachineGroups[1].Source != "native+cli_gateway" ||
		len(resp.MachineGroups[1].Models) != 1 || len(resp.MachineGroups[1].GatewayModels) != 3 {
		t.Fatalf("devbox group = %+v", resp.MachineGroups[1])
	}

	// 2. Hydrated GET /api/v1/execution/catalog native:codex must NOT include CLI relay models.
	code, catRaw := launcherCall(t, mux, "GET", "/api/v1/execution/catalog", "")
	if code != http.StatusOK {
		t.Fatalf("GET catalog = %d %s", code, catRaw)
	}
	var cat proto.ExecutionCatalog
	if err := json.Unmarshal([]byte(catRaw), &cat); err != nil {
		t.Fatal(err)
	}
	var nativeCodex *proto.ChannelSupply
	for i := range cat.Channels {
		if cat.Channels[i].Name == "native:codex" {
			nativeCodex = &cat.Channels[i]
			break
		}
	}
	if nativeCodex == nil || len(nativeCodex.Models) != 2 {
		t.Fatalf("catalog native:codex = %+v, want strictly 2 native models", nativeCodex)
	}

	// 3. Machine-scoped refresh for "local" queries only local and returns only local's group (zero gateway models).
	callsBefore := len(f.calls)
	code, raw = launcherCall(t, mux, "POST", "/api/v1/execution/channels/native:codex/refresh-models", `{"machines":["local"],"refresh":true}`)
	if code != http.StatusOK {
		t.Fatalf("refresh local native:codex = %d %s", code, raw)
	}
	var localResp struct {
		Models        []proto.ChannelModel      `json:"models"`
		GatewayModels []proto.ChannelModel      `json:"gateway_models"`
		Machines      []string                  `json:"machines"`
		MachineGroups []nativeMachineModelGroup `json:"machine_groups"`
	}
	if err := json.Unmarshal([]byte(raw), &localResp); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(localResp.Machines, []string{"local"}) || len(localResp.MachineGroups) != 1 ||
		len(localResp.Models) != 2 || len(localResp.GatewayModels) != 0 {
		t.Fatalf("local-scoped response = %+v", localResp)
	}
	for _, c := range f.calls[callsBefore:] {
		if c.Method == assistantwire.DeviceLaunchersModels && c.Device != "local" {
			t.Fatalf("local-scoped refresh unexpectedly queried %s", c.Device)
		}
	}
}
