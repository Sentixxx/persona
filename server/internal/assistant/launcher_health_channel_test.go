package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestNativeNotLoggedInVsManagedAuthFailure(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	f.mu.Lock()
	f.sessions["worker"] = nil
	f.devices = []Device{
		{ID: "worker", Name: "Worker", Home: "/home/me", Online: true, Reachable: true, ClaudeVersion: "2.1.50"},
	}
	f.zshrc = map[string][]proto.Launcher{
		"worker": {
			{Name: "claude", Source: "builtin", Agent: "claude"},
			{Name: "codex", Source: "zshrc", Agent: "codex"},
			{Name: "agy", Source: "antigravity", Agent: "agy", BuiltinCompanion: true},
		},
	}
	f.checks = map[string]proto.LauncherCheck{
		"worker/claude": {Agent: "claude", Error: "Not logged in · Please run /login"},
		"worker/codex":  {Agent: "codex", NotLoggedIn: true, Error: "not logged in"},
		"worker/agy":    {Agent: "agy", Error: "⚠ UNAUTHENTICATED (code 401): Please sign in."},
		"worker/gw":     {Agent: "claude", Error: `API Error: 401 {"error":"invalid or missing API key"}`},
	}
	f.mu.Unlock()
	if err := s.putSetting(ctx, launchersManagedKey, []storedLauncher{{
		ManagedLauncher: proto.ManagedLauncher{Name: "gw", BaseURL: "https://gw.example", Model: "claude-opus-5-5"},
		Share:           "all",
	}}); err != nil {
		t.Fatal(err)
	}

	s.healthRound(ctx, true)
	// Also record a native agy failure directly (agy is a runtime launcher, so periodic round skips until asked/failed).
	s.recordHealth(ctx, "worker", "agy", healthResult{agent: "agy", err: "⚠ UNAUTHENTICATED (code 401): Please sign in.", source: healthSourceCheck})

	for _, tc := range []struct {
		launcher string
		channel  string
	}{
		{"claude", "native:claude"},
		{"codex", "native:codex"},
		{"agy", "native:agy"},
	} {
		r, ok := s.launcherHealth(ctx, "worker", tc.launcher)
		if !ok {
			t.Fatalf("%s: missing record", tc.launcher)
		}
		if r.Channel != tc.channel || r.ChannelKind != proto.ChannelNative {
			t.Fatalf("%s: channel=%q kind=%q, want %q native", tc.launcher, r.Channel, r.ChannelKind, tc.channel)
		}
		if r.State != healthNotLoggedIn || r.Kind != errKindNotLoggedIn || r.Fails != 0 || r.Repairs != 0 || r.BlockedReason != "" {
			t.Fatalf("%s: want neutral not_logged_in with zero fails/repairs, got %+v", tc.launcher, r)
		}
		if r.failing() {
			t.Fatalf("%s: not_logged_in must never be failing()", tc.launcher)
		}
		if !r.unusableForDispatch() {
			t.Fatalf("%s: not_logged_in must be unusableForDispatch()", tc.launcher)
		}
		if r.repairNow() {
			t.Fatalf("%s: not_logged_in must never trigger repairNow()", tc.launcher)
		}
	}

	// Managed channel encountering 401 MUST stay failing/blocked red alert.
	gw, ok := s.launcherHealth(ctx, "worker", "gw")
	if !ok {
		t.Fatal("gw: missing record")
	}
	if gw.Channel != "gw" || gw.ChannelKind != proto.ChannelManaged {
		t.Fatalf("gw: channel=%q kind=%q, want gw managed", gw.Channel, gw.ChannelKind)
	}
	if !gw.failing() || gw.Kind != errKindAuth || gw.Fails < 1 {
		t.Fatalf("gw: managed 401 must remain failing(auth), got %+v", gw)
	}
	if gw.State != healthBlocked { // no repair skill configured -> repairMachine blocks managed failing(auth)
		t.Fatalf("gw: want blocked after unconfigured repair, got %+v", gw)
	}

	// GET /api/v1/launchers/health?state=failing and GET /api/v1/execution/health?state=failing NEVER include not_logged_in.
	for _, endpoint := range []string{"/api/v1/launchers/health?state=failing", "/api/v1/execution/health?state=failing"} {
		body := string(getJSON(t, s, endpoint))
		if strings.Contains(body, `"not_logged_in"`) || strings.Contains(body, `"native:claude"`) {
			t.Fatalf("%s leaked not_logged_in: %s", endpoint, body)
		}
	}

	// GET /api/v1/execution/health supports ?machine=, ?channel=, ?state=.
	var resp struct {
		Records []LauncherHealth `json:"records"`
	}
	if err := json.Unmarshal(getJSON(t, s, "/api/v1/execution/health?machine=worker&state=not_logged_in"), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Records) != 3 {
		t.Fatalf("want 3 not_logged_in records, got %+v", resp.Records)
	}
	if err := json.Unmarshal(getJSON(t, s, "/api/v1/execution/health?channel=native:codex"), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Records) != 1 || resp.Records[0].Channel != "native:codex" {
		t.Fatalf("channel filter mismatch: %+v", resp.Records)
	}

	// healthLines (agents_list) must exclude not_logged_in, while still showing managed gw fault.
	lines := s.healthLines(ctx, "worker")
	if strings.Contains(lines, "claude") || strings.Contains(lines, "codex") || strings.Contains(lines, "agy") {
		t.Fatalf("healthLines leaked not_logged_in: %s", lines)
	}
	if !strings.Contains(lines, "launcher=gw") {
		t.Fatalf("healthLines dropped managed failure: %s", lines)
	}

	// Native Codex coded start error (CodeCodexNotLoggedIn) normalizes to not_logged_in, not red alert.
	s.recordStartFailure(ctx, "worker", "codex", fmt.Errorf("session.start: %w", &rpc.Error{
		Code:    proto.CodeCodexNotLoggedIn,
		Message: "Codex stopped on sign-in screen",
	}))
	if r := healthState(s, "worker", "codex"); r.State != healthNotLoggedIn || r.Kind != errKindNotLoggedIn || r.Fails != 0 {
		t.Fatalf("native codex coded sign-in error did not normalize: %+v", r)
	}
}

func TestHealthLoadLockedMigratesLegacyNativeAuthIdempotently(t *testing.T) {
	st := &memStore{}
	f := newFakeHub().withMachine()
	ctx := context.Background()
	now := time.Now().UTC()

	// Seed pre-PR-2 persisted records: native claude/codex blocked with auth, plus managed gw blocked with auth.
	seed := healthStore{
		Records: []LauncherHealth{
			{Machine: "worker", Launcher: "claude", Agent: "claude", State: healthBlocked, Kind: errKindAuth, Error: "Not logged in · Please run /login", CheckedAt: now, Source: healthSourceCheck, Fails: 4, Repairs: 2, BlockedReason: "no repair agent"},
			{Machine: "worker", Launcher: "codex", Agent: "codex", State: healthFailing, Kind: errKindAuth, Error: "401 Unauthorized", CheckedAt: now, Source: healthSourceCheck, Fails: 2},
			{Machine: "worker", Launcher: "gw", Agent: "claude", Channel: "gw", ChannelKind: proto.ChannelManaged, State: healthBlocked, Kind: errKindAuth, Error: "401 invalid API key", CheckedAt: now, Source: healthSourceCheck, Fails: 3, BlockedReason: "no repair agent"},
		},
	}
	if err := st.PutSetting(ctx, launchersHealthKey, seed); err != nil {
		t.Fatal(err)
	}

	s1 := newServiceOn(t, f, st)
	for _, launcher := range []string{"claude", "codex"} {
		r, ok := s1.launcherHealth(ctx, "worker", launcher)
		if !ok || r.State != healthNotLoggedIn || r.Kind != errKindNotLoggedIn || r.Fails != 0 || r.Repairs != 0 || r.BlockedReason != "" {
			t.Fatalf("first load %s: got %+v (ok=%v)", launcher, r, ok)
		}
		if r.Channel != proto.NativeChannel(launcher) || r.ChannelKind != proto.ChannelNative {
			t.Fatalf("first load %s: channel=%q kind=%q", launcher, r.Channel, r.ChannelKind)
		}
	}
	if gw, ok := s1.launcherHealth(ctx, "worker", "gw"); !ok || gw.State != healthBlocked || gw.Kind != errKindAuth || gw.Fails != 3 {
		t.Fatalf("first load managed gw must stay blocked(auth): %+v (ok=%v)", gw, ok)
	}

	// Second reload from persisted store must be completely idempotent.
	s2 := newServiceOn(t, f, st)
	for _, launcher := range []string{"claude", "codex"} {
		r, ok := s2.launcherHealth(ctx, "worker", launcher)
		if !ok || r.State != healthNotLoggedIn || r.Kind != errKindNotLoggedIn || r.Fails != 0 {
			t.Fatalf("second load %s: got %+v (ok=%v)", launcher, r, ok)
		}
	}
}

func multiProtocolHealthService(t *testing.T, seed ...LauncherHealth) *Service {
	t.Helper()
	store := &memStore{}
	hub := newFakeHub().withMachine()
	hub.setSessions("box")
	service := New(Options{Hub: hub, Store: func() Store { return store }, Logf: testLogf(t)})
	if err := store.PutSetting(t.Context(), launchersManagedKey, []storedLauncher{
		{ManagedLauncher: proto.ManagedLauncher{Name: "relay-claude", Agent: "claude", Channel: "relay-mp", BaseURL: "https://gw.example"}, Share: "all"},
		{ManagedLauncher: proto.ManagedLauncher{Name: "relay-codex", Agent: "codex", Channel: "relay-mp", BaseURL: "https://gw.example/v1"}, Share: "all"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(t.Context(), launchersHealthKey, healthStore{Records: seed}); err != nil {
		t.Fatal(err)
	}
	return service
}

func TestMultiProtocolRecordHealthEmptyEndpointsAndUsageLimitIsolation(t *testing.T) {
	ctx := t.Context()
	service := multiProtocolHealthService(t, LauncherHealth{Machine: "box", Launcher: "relay-claude", Channel: "relay-mp", ChannelKind: proto.ChannelManaged, Agent: "claude", State: healthFailing, Kind: errKindTimeout, CheckedAt: time.Now().Add(-5 * time.Minute)})
	observed, ok := service.launcherHealth(ctx, "box", "relay-claude")
	if !ok || observed.State != healthFailing {
		t.Fatalf("legacy health missing: %+v", observed)
	}
	stale := observed
	stale.CheckedAt = stale.CheckedAt.Add(-time.Minute)
	if got := service.recordHealth(ctx, "box", "relay-claude", healthResult{ok: true, observed: &stale}); got.State != healthFailing {
		t.Fatalf("accepted stale observation: %+v", got)
	}
	if got := service.recordHealth(ctx, "box", "relay-claude", healthResult{ok: true, observed: &observed}); got.State != healthOK || len(got.Endpoints) != 1 {
		t.Fatalf("rejected matching observation: %+v", got)
	}
	for _, test := range []struct {
		limit            string
		failure, recover bool
	}{
		{"usage limit reached", false, false}, {"usage limit reached", true, false}, {"Opus limit reached", true, true},
	} {
		service := multiProtocolHealthService(t)
		reset := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
		service.recordHealth(ctx, "box", "relay-claude", healthResult{agent: "claude", kind: errKindUsageLimit, err: test.limit, resetsAt: &reset, source: healthSourceSession})
		if test.failure {
			service.recordHealth(ctx, "box", "relay-codex", healthResult{agent: "codex", kind: errKindAuth, err: "401 invalid api key", source: healthSourceCheck})
		}
		if !test.failure || test.recover {
			service.recordHealth(ctx, "box", "relay-codex", healthResult{agent: "codex", ok: true, model: "gpt-5.4", source: healthSourceCheck})
		}
		codex, ok := service.launcherHealth(ctx, "box", "relay-codex")
		if !ok || codex.ResetsAt != nil || (test.failure && !test.recover && codex.Kind != errKindAuth) || ((!test.failure || test.recover) && codex.State != healthOK) {
			t.Fatalf("unexpected sibling state: %+v", codex)
		}
		claude, ok := service.launcherHealth(ctx, "box", "relay-claude")
		if !ok || claude.State != healthFailing || claude.Kind != errKindUsageLimit || claude.ResetsAt == nil || !claude.ResetsAt.Equal(reset) || test.recover && !slices.Equal(claude.limitModels(), []string{"opus"}) {
			t.Fatalf("lost quota: %+v", claude)
		}
	}
}

func expiredProtocolHealth(t *testing.T) *Service {
	t.Helper()
	service := multiProtocolHealthService(t)
	expired := time.Now().UTC().Add(-time.Minute)
	service.recordHealth(t.Context(), "box", "relay-claude", healthResult{agent: "claude", kind: errKindUsageLimit, err: "usage limit reached", resetsAt: &expired, at: expired.Add(-4 * time.Minute), source: healthSourceSession})
	return service
}

func TestMultiProtocolExpiredUsageLimitAcceptsAuthFailure(t *testing.T) {
	service := expiredProtocolHealth(t)
	service.recordHealth(t.Context(), "box", "relay-claude", healthResult{agent: "claude", kind: errKindAuth, err: "401 invalid api key", source: healthSourceCheck})
	if got, ok := service.launcherHealth(t.Context(), "box", "relay-claude"); !ok || got.State != healthFailing || got.Kind != errKindAuth {
		t.Fatalf("expired quota obscured auth failure: %+v", got)
	}
}

func TestMultiProtocolPrunesExpiredSiblingLimit(t *testing.T) {
	reset := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	for _, result := range []healthResult{
		{agent: "codex", ok: true},
		{agent: "codex", kind: errKindAuth, err: "401 invalid api key"},
		{agent: "codex", kind: errKindUsageLimit, err: "usage limit reached", resetsAt: &reset},
	} {
		service := expiredProtocolHealth(t)
		record := service.recordHealth(t.Context(), "box", "relay-codex", result)
		if len(record.Endpoints) != 1 || record.Endpoints[0].Protocol != proto.ProtocolOpenAIResponses || record.Kind != result.kind || record.failing() == result.ok {
			t.Fatalf("expired sibling survived: %+v", record)
		}
		if result.resetsAt != nil && (record.ResetsAt == nil || !record.ResetsAt.Equal(reset)) {
			t.Fatalf("lost new reset: %+v", record)
		}
	}
}

func TestMultiProtocolChannelEndpointsAndInstalledRuntimeFiltering(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	f.mu.Lock()
	f.sessions["worker"] = nil
	f.devices = []Device{
		{ID: "worker", Name: "Worker", Home: "/home/me", Online: true, Reachable: true, ClaudeVersion: "2.1.50"},
	}
	// worker has claude and codex installed, NOT agy.
	f.zshrc = map[string][]proto.Launcher{
		"worker": {
			{Name: "claude", Source: "builtin", Agent: "claude"},
			{Name: "codex", Source: "zshrc", Agent: "codex"},
		},
	}
	f.checks = map[string]proto.LauncherCheck{
		"worker/claude":      {Agent: "claude", NotLoggedIn: true, Error: "not logged in"},
		"worker/codex":       {Agent: "codex", NotLoggedIn: true, Error: "not logged in"},
		"worker/relay":       {OK: true, Agent: "claude", Model: "claude-opus-5-5", Millis: 120},
		"worker/relay-codex": {OK: false, Agent: "codex", Error: `API Error: 401 {"error":"invalid API key"}`},
	}
	f.mu.Unlock()

	if err := s.saveChannel(ctx, proto.ChannelConfig{
		Name:    "relay",
		BaseURL: "https://gw.example",
		APIKey:  "test-key",
		Share:   "all",
		Endpoints: []proto.ChannelEndpoint{
			{Protocol: proto.ProtocolAnthropicMessages},
			{Protocol: proto.ProtocolOpenAIResponses, BaseURL: "https://gw.example/v1"},
			{Protocol: proto.ProtocolGeminiNative},
		},
		Aliases: []proto.LauncherAlias{},
	}, nil); err != nil {
		t.Fatal(err)
	}
	// Configure explicit alias names for the three runtimes.
	catalog, _ := s.readChannelCatalog(ctx)
	catalog[0].AliasNames = []channelAliasName{
		{Runtime: "claude", Name: "relay"},
		{Runtime: "codex", Name: "relay-codex"},
		{Runtime: "agy", Name: "agy-relay"},
	}
	if err := s.putSetting(ctx, execChannelsKey, catalog); err != nil {
		t.Fatal(err)
	}
	s.execChannels.set(catalog)

	// Trigger POST /api/v1/execution/health/check for channel=relay on worker.
	raw := postJSON(t, s, "/api/v1/execution/health/check?machine=worker&channel=relay")
	var resp struct {
		Records []LauncherHealth `json:"records"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode response: %v (%s)", err, raw)
	}
	if len(resp.Records) != 1 || resp.Records[0].Channel != "relay" {
		t.Fatalf("want 1 deduplicated channel record for relay, got %+v", resp.Records)
	}
	// agy is NOT installed on worker, so agy-relay must NOT have been probed!
	if slices.Contains(f.checked, "worker/agy-relay") {
		t.Fatalf("probed uninstalled runtime protocol agy-relay: %v", f.checked)
	}
	if !slices.Contains(f.checked, "worker/relay") || !slices.Contains(f.checked, "worker/relay-codex") {
		t.Fatalf("missing expected protocol probes: %v", f.checked)
	}
	rec := resp.Records[0]
	if rec.State != healthFailing || rec.Kind != errKindAuth {
		t.Fatalf("aggregate channel state = %q (%q), want failing(auth): %+v", rec.State, rec.Kind, rec)
	}
	if len(rec.Endpoints) != 2 {
		t.Fatalf("want 2 protocol endpoints, got %+v", rec.Endpoints)
	}
	// Protocol endpoints do not overwrite each other: anthropic_messages stays ok while openai_responses is failing(auth).
	claudeView, ok := s.launcherHealth(ctx, "worker", "relay")
	if !ok || claudeView.State != healthOK || claudeView.Model != "claude-opus-5-5" {
		t.Fatalf("anthropic_messages endpoint projection = %+v (ok=%v), want ok", claudeView, ok)
	}
	codexView, ok := s.launcherHealth(ctx, "worker", "relay-codex")
	if !ok || codexView.State != healthFailing || codexView.Kind != errKindAuth {
		t.Fatalf("openai_responses endpoint projection = %+v (ok=%v), want failing(auth)", codexView, ok)
	}
	if _, exists := s.launcherHealth(ctx, "worker", "agy-relay"); exists {
		t.Fatal("unprobed gemini_native endpoint should not exist")
	}
}

func TestNotLoggedInKeepsRuntimesAndAllowsManagedChannelInJudgeMachine(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	f.mu.Lock()
	f.sessions["worker"] = nil
	f.devices = []Device{
		{ID: "worker", Name: "Worker", Home: "/home/me", Online: true, Reachable: true, ClaudeVersion: "2.1.50"},
	}
	f.zshrc = map[string][]proto.Launcher{
		"worker": {
			{Name: "claude", Source: "builtin", Agent: "claude"},
			{Name: "codex", Source: "zshrc", Agent: "codex"},
		},
	}
	f.mu.Unlock()
	// Save seen launchers snapshot so execDeclOf sees worker as Known with claude and codex installed.
	if err := s.putSetting(ctx, launchersZshrcKey, map[string][]proto.Launcher{
		"worker": {
			{Name: "claude", Source: "builtin", Agent: "claude"},
			{Name: "codex", Source: "zshrc", Agent: "codex"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.saveChannel(ctx, proto.ChannelConfig{
		Name:    "relay",
		BaseURL: "https://gw.example",
		APIKey:  "test-key",
		Share:   "all",
		Endpoints: []proto.ChannelEndpoint{
			{Protocol: proto.ProtocolAnthropicMessages},
			{Protocol: proto.ProtocolOpenAIResponses, BaseURL: "https://gw.example/v1"},
		},
	}, nil); err != nil {
		t.Fatal(err)
	}

	// Mark native:claude and native:codex as not_logged_in on worker.
	s.recordHealth(ctx, "worker", "claude", healthResult{agent: "claude", notLoggedIn: true, err: "not logged in", source: healthSourceCheck})
	s.recordHealth(ctx, "worker", "codex", healthResult{agent: "codex", notLoggedIn: true, err: "not logged in", source: healthSourceCheck})

	d := s.execDecl(ctx)
	mr := d.machines["worker"]
	// mr.Runtimes MUST NOT hide claude or codex!
	if !slices.Contains(mr.Runtimes, "claude") || !slices.Contains(mr.Runtimes, "codex") {
		t.Fatalf("mr.Runtimes hid installed runtimes: %+v", mr.Runtimes)
	}

	// Native channels are blocked with ReasonChannelNotLoggedIn.
	vNativeClaude := d.judge(proto.ExecutionSpec{Runtime: "claude", Channel: "native:claude"}, "worker")
	if !vNativeClaude.blocked() {
		t.Fatalf("native:claude should be blocked when not_logged_in: %+v", vNativeClaude)
	}
	if !slices.ContainsFunc(vNativeClaude.reasons, func(r execReason) bool { return r.code == proto.ReasonChannelNotLoggedIn }) {
		t.Fatalf("native:claude missing ReasonChannelNotLoggedIn: %+v", vNativeClaude.reasons)
	}
	// Verify i18n wording for ReasonChannelNotLoggedIn in all 3 locales.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		wire := vNativeClaude.wire(lang)
		if len(wire.Reasons) == 0 || strings.Contains(wire.Reasons[0].Text, "reason_channel_not_logged_in") {
			t.Fatalf("missing i18n text for %s: %+v", lang, wire.Reasons)
		}
	}

	// Managed channel on the SAME machine is 100% allowed for both claude and codex!
	for _, rt := range []string{"claude", "codex"} {
		vManaged := d.judge(proto.ExecutionSpec{Runtime: rt, Channel: "relay"}, "worker")
		if vManaged.blocked() {
			t.Fatalf("%s + relay on worker was wrongly blocked: %+v", rt, vManaged.reasons)
		}
	}

	// Resolve with empty channel automatically picks managed relay instead of blocked native:claude.
	vAuto := d.resolve(proto.ExecutionSpec{Runtime: "claude"}, "worker")
	if vAuto.blocked() || vAuto.spec.Channel != "relay" {
		t.Fatalf("resolve(claude, worker) = %+v, want allowed on relay", vAuto)
	}

	// Validate HTTP endpoint returns ReasonChannelNotLoggedIn cleanly.
	req := httptest.NewRequest("POST", "/api/v1/execution/validate", strings.NewReader(`{"machine":"worker","spec":{"runtime":"claude","channel":"native:claude"}}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), string(proto.ReasonChannelNotLoggedIn)) {
		t.Fatalf("POST /execution/validate: %d %s", w.Code, w.Body.String())
	}
}

func TestNotLoggedInLoweredProbeCadenceAndRecovery(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	f.mu.Lock()
	f.sessions["worker"] = nil
	f.devices = []Device{
		{ID: "worker", Name: "Worker", Home: "/home/me", Online: true, Reachable: true, ClaudeVersion: "2.1.50"},
	}
	f.zshrc = map[string][]proto.Launcher{
		"worker": {{Name: "claude", Source: "builtin", Agent: "claude"}},
	}
	f.checks = map[string]proto.LauncherCheck{
		"worker/claude": {Agent: "claude", NotLoggedIn: true, Error: "not logged in"},
	}
	f.mu.Unlock()

	s.healthRound(ctx, true)
	if r := healthState(s, "worker", "claude"); r.State != healthNotLoggedIn {
		t.Fatalf("initial check: %+v", r)
	}
	probesAfterFirst := checkedCount(f, "worker/claude")

	// After 45 minutes (> defaultHealthInterval 30m, < healthNotLoggedInRecheck 2h), periodic round skips re-probing.
	editHealth(s, "worker", "claude", func(r *LauncherHealth) {
		r.CheckedAt = time.Now().Add(-45 * time.Minute)
	})
	s.healthRound(ctx, true)
	if got := checkedCount(f, "worker/claude"); got != probesAfterFirst {
		t.Fatalf("not_logged_in probed too early at 45m: got %d probes, want %d", got, probesAfterFirst)
	}

	// After > 2h (healthNotLoggedInRecheck), periodic round re-probes and seamlessly recovers to ok once logged in!
	f.mu.Lock()
	f.checks["worker/claude"] = proto.LauncherCheck{OK: true, Agent: "claude", Model: "claude-opus-5-5"}
	f.mu.Unlock()
	editHealth(s, "worker", "claude", func(r *LauncherHealth) {
		r.CheckedAt = time.Now().Add(-healthNotLoggedInRecheck - time.Minute)
	})
	s.healthRound(ctx, true)
	if got := checkedCount(f, "worker/claude"); got != probesAfterFirst+1 {
		t.Fatalf("expected re-probe after 2h: got %d, want %d", got, probesAfterFirst+1)
	}
	if r := healthState(s, "worker", "claude"); r.State != healthOK || r.Kind != "" || r.Fails != 0 {
		t.Fatalf("did not seamlessly recover to ok after login: %+v", r)
	}
}

func TestMachinesListExcludesNotLoggedInFromFailingLaunchers(t *testing.T) {
	s, f := launcherHealthHub(t)
	ctx := context.Background()
	f.mu.Lock()
	f.devices = []Device{
		{ID: "worker", Name: "Worker", Home: "/home/me", Online: true, Reachable: true},
	}
	f.mu.Unlock()
	s.devs = newFleetDevs()

	s.recordHealth(ctx, "worker", "claude", healthResult{agent: "claude", notLoggedIn: true, err: "not logged in", source: healthSourceCheck})
	snaps, _, _, err := s.collectMachineSnapshots(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(snaps) != 1 {
		t.Fatalf("snaps = %d", len(snaps))
	}
	if len(snaps[0].summary.FailingLaunchers) != 0 {
		t.Fatalf("FailingLaunchers included not_logged_in: %+v", snaps[0].summary.FailingLaunchers)
	}
	failed, _ := snaps[0].facts.FailingLaunchers.Value.([]LauncherHealth)
	if len(failed) != 0 {
		t.Fatalf("facts.FailingLaunchers included not_logged_in: %+v", failed)
	}
}

func recordRelayCheck(ctx context.Context, service *Service, agent, authError string) LauncherHealth {
	result := healthResult{agent: agent, source: healthSourceCheck, ok: authError == "", err: authError}
	if authError != "" {
		result.kind = errKindAuth
	}
	return service.recordHealth(ctx, "box", "relay-"+agent, result)
}

func recordRelayLimit(ctx context.Context, service *Service, agent, message string, reset time.Time) {
	service.recordHealth(ctx, "box", "relay-"+agent, healthResult{agent: agent, kind: errKindUsageLimit, err: message, resetsAt: &reset, source: healthSourceSession})
}

func TestMultiProtocolHealthStateAndRepairIsolation(t *testing.T) {
	t.Run("subsequent failure preserves blocked and repairing states and isolates BlockedReason", func(t *testing.T) {
		ctx := t.Context()
		service := multiProtocolHealthService(t)
		futureReset := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)

		recordRelayCheck(ctx, service, "claude", "401 bad claude key")
		service.setHealthState(ctx, "box", "relay-claude", healthBlocked, "manual fix needed", nil)
		recordRelayCheck(ctx, service, "codex", "")

		// Another auth failure on blocked relay-claude must preserve healthBlocked and BlockedReason.
		recordRelayCheck(ctx, service, "claude", "401 still bad claude key")
		claudeView, ok := service.launcherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != healthBlocked || claudeView.BlockedReason != "manual fix needed" {
			t.Fatalf("relay-claude after repeat failure = (%+v, %v), want blocked with preserved BlockedReason", claudeView, ok)
		}

		// Repairing relay-codex must stay repairing on repeat failure and not inherit relay-claude's BlockedReason.
		recordRelayCheck(ctx, service, "codex", "401 bad codex key")
		service.setHealthState(ctx, "box", "relay-codex", healthRepairing, "", nil)
		recordRelayCheck(ctx, service, "codex", "401 still bad codex key")
		codexView, ok := service.launcherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != healthRepairing || codexView.BlockedReason != "" {
			t.Fatalf("relay-codex after repeat failure while repairing = (%+v, %v), want repairing with empty BlockedReason", codexView, ok)
		}

		// A usage limit on sibling relay-codex must not clear relay-claude's BlockedReason.
		recordRelayLimit(ctx, service, "codex", "usage limit reached", futureReset)
		claudeView, ok = service.launcherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != healthBlocked || claudeView.BlockedReason != "manual fix needed" {
			t.Fatalf("relay-claude after sibling usage limit = (%+v, %v), want blocked with preserved BlockedReason", claudeView, ok)
		}

		// Once blocked relay-claude recovers while relay-codex is still failing, aggregate BlockedReason must clear.
		agg := recordRelayCheck(ctx, service, "claude", "")
		if agg.State != healthFailing || agg.BlockedReason != "" {
			t.Fatalf("aggregate after blocked endpoint recovered = %+v, want failing with cleared BlockedReason", agg)
		}
	})

	t.Run("not_in_terminal on one endpoint does not drop sibling checks", func(t *testing.T) {
		ctx := t.Context()
		service := multiProtocolHealthService(t)

		service.recordHealth(ctx, "box", "relay-claude", healthResult{
			agent:  "claude",
			kind:   errKindNotInTerminal,
			err:    "command not found in terminal",
			source: healthSourceStart,
		})

		// Non-start check for sibling relay-codex must be recorded.
		recordRelayCheck(ctx, service, "codex", "")
		codexView, ok := service.launcherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != healthOK {
			t.Fatalf("relay-codex after sibling not_in_terminal = (%+v, %v), want ok", codexView, ok)
		}

		// Non-start check for relay-claude itself must still be ignored.
		recordRelayCheck(ctx, service, "claude", "")
		claudeView, ok := service.launcherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != healthBlocked || claudeView.Kind != errKindNotInTerminal {
			t.Fatalf("relay-claude after non-start check = (%+v, %v), want blocked(not_in_terminal)", claudeView, ok)
		}

		// A successful start for relay-claude clears it.
		service.recordHealth(ctx, "box", "relay-claude", healthResult{
			ok:     true,
			agent:  "claude",
			source: healthSourceStart,
		})
		claudeView, ok = service.launcherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != healthOK {
			t.Fatalf("relay-claude after successful start = (%+v, %v), want ok", claudeView, ok)
		}
	})

	t.Run("SetHealthState isolates endpoint guards and ignores absent endpoint", func(t *testing.T) {
		ctx := t.Context()
		service := multiProtocolHealthService(t)
		futureReset := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)

		// Only relay-claude exists on the channel: SetHealthState for absent relay-codex must be a no-op.
		recordRelayCheck(ctx, service, "claude", "401 bad claude key")
		service.setHealthState(ctx, "box", "relay-codex", healthBlocked, "absent", nil)
		claudeView, ok := service.launcherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != healthFailing || claudeView.BlockedReason != "" {
			t.Fatalf("relay-claude mutated by absent sibling SetHealthState = (%+v, %v), want failing with empty BlockedReason", claudeView, ok)
		}

		// Usage-limited relay-claude (aggregate Kind == usage_limit) must not prevent repairing/blocking failing relay-codex.
		recordRelayLimit(ctx, service, "claude", "usage limit reached", futureReset)
		recordRelayCheck(ctx, service, "codex", "401 bad codex key")
		service.setHealthState(ctx, "box", "relay-codex", healthRepairing, "", nil)
		codexView, ok := service.launcherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != healthRepairing {
			t.Fatalf("relay-codex after setHealthState(repairing) alongside usage-limited sibling = (%+v, %v), want repairing", codexView, ok)
		}
		service.setHealthState(ctx, "box", "relay-codex", healthBlocked, "bad codex key", nil)
		codexView, ok = service.launcherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != healthBlocked || codexView.BlockedReason != "bad codex key" {
			t.Fatalf("relay-codex after setHealthState(blocked) = (%+v, %v), want blocked(bad codex key)", codexView, ok)
		}

		// Once relay-claude recovers to OK while relay-codex stays blocked, a late SetHealthState for relay-claude must be a no-op.
		recordRelayCheck(ctx, service, "claude", "")
		service.setHealthState(ctx, "box", "relay-claude", healthBlocked, "stale block", nil)
		claudeView, ok = service.launcherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != healthOK {
			t.Fatalf("healthy relay-claude overwritten by late SetHealthState = (%+v, %v), want ok", claudeView, ok)
		}
		codexView, ok = service.launcherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != healthBlocked || codexView.BlockedReason != "bad codex key" {
			t.Fatalf("relay-codex BlockedReason clobbered by ignored sibling SetHealthState = (%+v, %v), want bad codex key", codexView, ok)
		}
	})

	t.Run("RepairMachine repairs failing sibling masked by usage-limited or blocked endpoint", func(t *testing.T) {
		ctx := t.Context()
		service := multiProtocolHealthService(t)
		hub := service.hub.(*fakeHub)
		dev := Device{ID: "box", Name: "box", Reachable: true}
		hub.devices = []Device{dev}
		futureReset := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)

		// relay-claude is usage-limited (aggregate Kind == usage_limit, so aggregate RepairNow() is false);
		// relay-codex is failing with errKindAuth and must be picked up by RepairMachine.
		recordRelayLimit(ctx, service, "claude", "usage limit reached", futureReset)
		recordRelayCheck(ctx, service, "codex", "401 bad codex key")

		service.repairMachine(ctx, dev, healthConfig{}, []string{"relay-claude", "relay-codex"})

		codexView, ok := service.launcherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != healthBlocked {
			t.Fatalf("relay-codex after RepairMachine = (%+v, %v), want blocked (selected for repair)", codexView, ok)
		}
		claudeView, ok := service.launcherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != healthFailing || claudeView.Kind != errKindUsageLimit {
			t.Fatalf("relay-claude after RepairMachine = (%+v, %v), want unchanged failing(usage_limit)", claudeView, ok)
		}
	})

	t.Run("FollowRepairs marks recovered endpoint OK and uses target endpoint error when blocking", func(t *testing.T) {
		ctx := t.Context()
		service := multiProtocolHealthService(t)
		hub := service.hub.(*fakeHub)
		dev := Device{ID: "box", Name: "box", Reachable: true}
		hub.devices = []Device{dev}

		recordRelayCheck(ctx, service, "claude", "401 bad claude key")
		recordRelayCheck(ctx, service, "codex", "401 bad codex key")
		service.setHealthState(ctx, "box", "relay-claude", healthRepairing, "", nil)
		service.setHealthState(ctx, "box", "relay-codex", healthRepairing, "", nil)

		startRepair := func(session string, launchers ...string) {
			service.health.mu.Lock()
			defer service.health.mu.Unlock()
			service.health.repairs["box"] = &machineRepair{
				Machine: "box", Launchers: launchers, AgentMachine: "box", SessionID: session,
				StartedAt: time.Now().UTC().Add(-10 * time.Minute),
			}
		}
		startRepair("repair-sess", "relay-claude", "relay-codex")

		hub.checks = map[string]proto.LauncherCheck{
			"box/relay-claude": {OK: true, Agent: "claude"},
			"box/relay-codex":  {Agent: "codex", Error: "401 codex still broken"},
		}
		service.followRepairs(ctx, healthConfig{})

		claudeView, ok := service.launcherHealth(ctx, "box", "relay-claude")
		if !ok || claudeView.State != healthOK {
			t.Fatalf("recovered relay-claude after FollowRepairs = (%+v, %v), want ok", claudeView, ok)
		}
		if claudeView.Repair == nil || !claudeView.Repair.OK {
			t.Fatalf("recovered relay-claude Repair = %+v, want OK=true", claudeView.Repair)
		}
		codexView, ok := service.launcherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != healthBlocked {
			t.Fatalf("unrepaired relay-codex after FollowRepairs = (%+v, %v), want blocked", codexView, ok)
		}
		if codexView.Error != "401 codex still broken" || codexView.BlockedReason != "still failing after the repair agent: 401 codex still broken" {
			t.Fatalf("relay-codex blocked view = %+v, want codex error in BlockedReason", codexView)
		}

		// When relay-claude is also failing (taking aggregate Error), blocking relay-codex must still record relay-codex's error.
		recordRelayCheck(ctx, service, "claude", "401 claude broken")
		recordRelayCheck(ctx, service, "codex", "")
		recordRelayCheck(ctx, service, "codex", "401 codex initial error")
		service.setHealthState(ctx, "box", "relay-codex", healthRepairing, "", nil)
		startRepair("repair-sess-2", "relay-codex")

		service.followRepairs(ctx, healthConfig{})
		codexView, ok = service.launcherHealth(ctx, "box", "relay-codex")
		if !ok || codexView.State != healthBlocked || codexView.BlockedReason != "still failing after the repair agent: 401 codex still broken" {
			t.Fatalf("relay-codex blocked alongside failing relay-claude = (%+v, %v), want codex error in BlockedReason", codexView, ok)
		}
	})
}

func TestCheckMachinePrunesRemovedMultiProtocolEndpoints(t *testing.T) {

	setup := func(t *testing.T, listed []proto.Launcher) (*Service, Device) {
		t.Helper()
		service := multiProtocolHealthService(t)
		hub := service.hub.(*fakeHub)
		dev := Device{ID: "box", Name: "box", Online: true, Reachable: true}
		hub.devices = []Device{dev}
		hub.launcherList = listed
		return service, dev
	}
	pruneClaude := func(t *testing.T, service *Service, dev Device) {
		t.Helper()
		ctx := t.Context()
		codex := proto.ManagedLauncher{Name: "relay-codex", Agent: "codex", Channel: "relay-mp", BaseURL: "https://gw.example/v1"}
		if err := service.store().PutSetting(ctx, launchersManagedKey, []storedLauncher{{ManagedLauncher: codex, Share: "all"}}); err != nil {
			t.Fatal(err)
		}
		service.checkMachine(ctx, dev, healthConfig{on: true, interval: time.Hour}, false, "")
	}
	t.Run("unreadable list keeps all endpoints", func(t *testing.T) {
		service, dev := setup(t, nil)
		for _, name := range []string{"relay-claude", "relay-codex"} {
			service.recordHealth(t.Context(), "box", name, healthResult{ok: true, source: healthSourceCheck})
		}
		service.checkMachine(t.Context(), dev, healthConfig{on: true, interval: time.Hour}, false, "")
		for _, name := range []string{"relay-claude", "relay-codex"} {
			if _, ok := service.launcherHealth(t.Context(), "box", name); !ok {
				t.Fatalf("lost %s after unreadable list", name)
			}
		}
	})
	t.Run("prunes removed blocked endpoint and re-aggregates surviving healthy sibling", func(t *testing.T) {
		ctx := t.Context()
		service, dev := setup(t, []proto.Launcher{
			{Name: "codex", Agent: "codex", Source: "path"},
			{Name: "relay-codex", Agent: "codex", Source: "persona"},
		})

		recordRelayCheck(ctx, service, "claude", "401 bad claude key")
		service.setHealthState(ctx, "box", "relay-claude", healthBlocked, "bad claude key", nil)
		recordRelayCheck(ctx, service, "codex", "")

		pruneClaude(t, service, dev)

		key := channelHealthKey("box", "relay-mp")
		service.health.mu.Lock()
		recPtr := service.health.recs[key]
		var got LauncherHealth
		if recPtr != nil {
			got = *recPtr
		}
		service.health.mu.Unlock()
		if recPtr == nil {
			t.Fatalf("channel record %q unexpectedly deleted", key)
		}
		if got.State != healthOK || got.BlockedReason != "" || got.Launcher != "relay-codex" || len(got.Endpoints) != 1 || got.Endpoints[0].Launcher != "relay-codex" {
			t.Fatalf("channel record after pruning removed blocked endpoint = %+v, want ok with only relay-codex endpoint", got)
		}
		if claudeView, ok := service.launcherHealth(ctx, "box", "relay-claude"); ok {
			t.Fatalf("removed relay-claude still projected: %+v", claudeView)
		}
	})

	t.Run("pruning removed usage-limited endpoint clears orphaned limit metadata and RecheckAt", func(t *testing.T) {
		ctx := t.Context()
		service, dev := setup(t, []proto.Launcher{
			{Name: "codex", Agent: "codex", Source: "path"},
			{Name: "relay-codex", Agent: "codex", Source: "persona"},
		})
		futureReset := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)

		recordRelayLimit(ctx, service, "claude", "You've hit your Opus limit", futureReset)
		recordRelayCheck(ctx, service, "codex", "401 bad codex key")
		key := channelHealthKey("box", "relay-mp")
		service.health.mu.Lock()
		beforeRev := service.health.recs[key].rev
		service.health.recheckAt[healthKey("box", "relay-claude")] = time.Now().UTC()
		service.health.recheckAt[healthKey("box", "relay-codex")] = time.Now().UTC()
		service.health.mu.Unlock()

		pruneClaude(t, service, dev)

		service.health.mu.Lock()
		recPtr := service.health.recs[key]
		var got LauncherHealth
		if recPtr != nil {
			got = *recPtr
		}
		_, hasRemovedRecheck := service.health.recheckAt[healthKey("box", "relay-claude")]
		_, hasKeptRecheck := service.health.recheckAt[healthKey("box", "relay-codex")]
		service.health.mu.Unlock()
		if recPtr == nil {
			t.Fatalf("channel record %q unexpectedly deleted", key)
		}
		if got.State != healthFailing || got.Kind != errKindAuth || got.Launcher != "relay-codex" || len(got.Endpoints) != 1 {
			t.Fatalf("record after pruning usage-limited endpoint = %+v, want failing(auth) with only relay-codex", got)
		}
		if got.ResetsAt != nil || len(got.LimitModels) != 0 || len(got.LimitResets) != 0 {
			t.Fatalf("orphaned usage-limit metadata survived prune: resets=%v models=%v resetsMap=%v", got.ResetsAt, got.LimitModels, got.LimitResets)
		}
		if got.rev <= beforeRev {
			t.Fatalf("Rev did not advance on endpoint prune: got %d, before %d", got.rev, beforeRev)
		}
		if hasRemovedRecheck || !hasKeptRecheck {
			t.Fatalf("RecheckAt mismatch after partial prune: removed=%v kept=%v", hasRemovedRecheck, hasKeptRecheck)
		}
	})

	t.Run("removing all endpoints deletes record and every endpoint RecheckAt", func(t *testing.T) {
		ctx := t.Context()
		service, dev := setup(t, []proto.Launcher{
			{Name: "codex", Agent: "codex", Source: "path"},
		})

		service.recordHealth(ctx, "box", "relay-claude", healthResult{ok: true, agent: "claude", source: healthSourceCheck})
		service.recordHealth(ctx, "box", "relay-codex", healthResult{ok: true, agent: "codex", source: healthSourceCheck})
		service.health.mu.Lock()
		service.health.recheckAt[healthKey("box", "relay-claude")] = time.Now().UTC()
		service.health.recheckAt[healthKey("box", "relay-codex")] = time.Now().UTC()
		service.health.mu.Unlock()

		if err := service.store().PutSetting(ctx, launchersManagedKey, []storedLauncher{}); err != nil {
			t.Fatal(err)
		}

		service.checkMachine(ctx, dev, healthConfig{on: true, interval: time.Hour}, false, "")

		service.health.mu.Lock()
		_, hasRec := service.health.recs[channelHealthKey("box", "relay-mp")]
		_, hasClaude := service.health.recheckAt[healthKey("box", "relay-claude")]
		_, hasCodex := service.health.recheckAt[healthKey("box", "relay-codex")]
		service.health.mu.Unlock()
		if hasRec {
			t.Fatal("channel record should have been deleted when all endpoints were removed")
		}
		if hasClaude || hasCodex {
			t.Fatalf("RecheckAt leaked after removing all endpoints: claude=%v codex=%v", hasClaude, hasCodex)
		}
	})
}
