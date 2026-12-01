package extmgr

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extension/sandbox"
)

func intPtr(v int) *int { return &v }

func TestResolveExtensionResourcesPrecedence(t *testing.T) {
	noEnv := func(string) (string, bool) { return "", false }
	envOf := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) {
			v, ok := m[k]
			return v, ok
		}
	}
	plainExt := &extension.Extension{
		Record:   extension.Record{ID: "sample-ext", Enabled: true},
		Manifest: &extension.Manifest{Runtime: &extension.Runtime{}},
	}
	manifestCapExt := &extension.Extension{
		Record: extension.Record{ID: "heavy-ext", Enabled: true},
		Manifest: &extension.Manifest{Runtime: &extension.Runtime{
			Resources: &extension.Resources{MemoryMB: 400},
		}},
	}

	// 1. Safe defaults out of the box: +500 oom_score_adj and 512 MiB soft GOMEMLIMIT.
	got := resolveExtensionResources(extensionResourcesConfig{}, noEnv, plainExt, 3, nil)
	if got.OOMScoreAdj != DefaultExtensionOOMScoreAdj || got.GoMemLimitMB != DefaultExtensionMemoryMB {
		t.Fatalf("defaults = %+v, want oom=%d mem=%d", got, DefaultExtensionOOMScoreAdj, DefaultExtensionMemoryMB)
	}

	// 2. Manifest runtime.resources.memory_mb derives 85% soft GOMEMLIMIT to trigger Go GC before cgroup OOM.
	got = resolveExtensionResources(extensionResourcesConfig{}, noEnv, manifestCapExt, 3, nil)
	if got.GoMemLimitMB != 340 {
		t.Fatalf("manifest 400MB -> GOMEMLIMIT = %d, want 340", got.GoMemLimitMB)
	}

	// 3. Host max_memory_mb clamps manifest-declared memory_mb before applying the 85% soft ratio.
	got = resolveExtensionResources(extensionResourcesConfig{MaxMemoryMB: 300}, noEnv, manifestCapExt, 3, nil)
	if got.GoMemLimitMB != 255 {
		t.Fatalf("manifest 400MB clamped to 300MB -> GOMEMLIMIT = %d, want 255", got.GoMemLimitMB)
	}

	// 4. TotalBudgetMB shares budget across enabled extensions with a safe 128 MiB floor.
	got = resolveExtensionResources(extensionResourcesConfig{TotalBudgetMB: 1000}, noEnv, plainExt, 4, nil)
	if got.GoMemLimitMB != 250 {
		t.Fatalf("total budget 1000/4 -> GOMEMLIMIT = %d, want 250", got.GoMemLimitMB)
	}
	got = resolveExtensionResources(extensionResourcesConfig{TotalBudgetMB: 600}, noEnv, plainExt, 10, nil)
	if got.GoMemLimitMB != MinExtensionBudgetShareMB {
		t.Fatalf("total budget 600/10 -> GOMEMLIMIT = %d, want floor %d", got.GoMemLimitMB, MinExtensionBudgetShareMB)
	}

	// 5. manager.json per-extension override beats default and manifest, and 0 disables GOMEMLIMIT or OOMScoreAdj.
	cfg := extensionResourcesConfig{
		DefaultMemoryMB: intPtr(384),
		OOMScoreAdj:     intPtr(600),
		Extensions: map[string]extensionResourceOverride{
			"heavy-ext":  {MemoryMB: intPtr(768), OOMScoreAdj: intPtr(750)},
			"sample-ext": {MemoryMB: intPtr(0), OOMScoreAdj: intPtr(0)},
		},
	}
	gotHeavy := resolveExtensionResources(cfg, noEnv, manifestCapExt, 2, nil)
	if gotHeavy.GoMemLimitMB != 768 || gotHeavy.OOMScoreAdj != 750 {
		t.Fatalf("heavy-ext config override = %+v, want mem=768 oom=750", gotHeavy)
	}
	gotDisabled := resolveExtensionResources(cfg, noEnv, plainExt, 2, nil)
	if gotDisabled.GoMemLimitMB != 0 || gotDisabled.OOMScoreAdj != 0 {
		t.Fatalf("sample-ext disabled override = %+v, want mem=0 oom=0", gotDisabled)
	}

	// 6. Env overrides take precedence over manager.json; invalid env values log and fall back safely.
	var warnings []string
	logf := func(f string, a ...any) { warnings = append(warnings, fmt.Sprintf(f, a...)) }
	gotEnv := resolveExtensionResources(cfg, envOf(map[string]string{
		envExtensionOOMScoreAdj:     "650",
		envExtensionMemoryMB:        "320",
		envExtensionMemoryOverrides: "heavy-ext=448, sample-ext=0",
	}), manifestCapExt, 2, logf)
	if gotEnv.GoMemLimitMB != 448 {
		t.Fatalf("env per-extension override = %+v, want mem=448", gotEnv)
	}
	// Invalid env vars do not crash or zero out protection.
	gotBadEnv := resolveExtensionResources(extensionResourcesConfig{}, envOf(map[string]string{
		envExtensionOOMScoreAdj:     "-50",
		envExtensionMemoryMB:        "notanumber",
		envExtensionMemoryOverrides: "badentry,x=-5",
	}), plainExt, 2, logf)
	if gotBadEnv.OOMScoreAdj != DefaultExtensionOOMScoreAdj || gotBadEnv.GoMemLimitMB != DefaultExtensionMemoryMB {
		t.Fatalf("invalid env fallback = %+v, want defaults", gotBadEnv)
	}
	if len(warnings) < 3 {
		t.Fatalf("expected warnings for invalid env vars, got %q", warnings)
	}
}

func TestApplyResourcePolicyPreservesExplicitGOMEMLIMITAndSkipsDeno(t *testing.T) {
	ps := &extensions{}
	p := &extension.Extension{
		Record:   extension.Record{ID: "custom", Enabled: true},
		Manifest: &extension.Manifest{Runtime: &extension.Runtime{}},
	}

	// When extension did not set GOMEMLIMIT, host injects default GOMEMLIMIT + OOMScoreAdj.
	s := host.Spec{ID: "custom", Command: "/bin/true", Env: []string{"FOO=bar"}}
	ps.applyResourcePolicy(p, &s)
	if s.OOMScoreAdj != DefaultExtensionOOMScoreAdj {
		t.Fatalf("OOMScoreAdj = %d, want %d", s.OOMScoreAdj, DefaultExtensionOOMScoreAdj)
	}
	if !slices.Contains(s.Env, "GOMEMLIMIT=512MiB") {
		t.Fatalf("expected default GOMEMLIMIT=512MiB in %v", s.Env)
	}

	// When extension explicitly sets GOMEMLIMIT, host MUST preserve it without duplicating/overwriting.
	sExplicit := host.Spec{ID: "custom", Command: "/bin/true", Env: []string{"GOMEMLIMIT=1500MiB"}}
	ps.applyResourcePolicy(p, &sExplicit)
	count := 0
	for _, kv := range sExplicit.Env {
		if strings.HasPrefix(kv, "GOMEMLIMIT=") {
			count++
			if kv != "GOMEMLIMIT=1500MiB" {
				t.Fatalf("explicit GOMEMLIMIT overwritten: %q", kv)
			}
		}
	}
	if count != 1 {
		t.Fatalf("GOMEMLIMIT count = %d in %v, want 1", count, sExplicit.Env)
	}

	// Deno source runtimes keep OOMScoreAdj but do not receive GOMEMLIMIT.
	denoExt := &extension.Extension{
		Record:   extension.Record{ID: "src-ext", Enabled: true},
		Manifest: &extension.Manifest{Runtime: &extension.Runtime{Mode: "deno"}},
	}
	sDeno := host.Spec{ID: "src-ext", Command: "/usr/bin/deno"}
	ps.applyResourcePolicy(denoExt, &sDeno)
	if sDeno.OOMScoreAdj != DefaultExtensionOOMScoreAdj {
		t.Fatalf("deno OOMScoreAdj = %d, want %d", sDeno.OOMScoreAdj, DefaultExtensionOOMScoreAdj)
	}
	if hasEnvKey(sDeno.Env, "GOMEMLIMIT") {
		t.Fatalf("deno runtime should not get GOMEMLIMIT: %v", sDeno.Env)
	}
}

func TestConfigLoadsExtensionResourcesFromManagerJSON(t *testing.T) {
	dir := t.TempDir()
	hub := `{"token":"hub-token","extension_resources":{"default_memory_mb":999,"oom_score_adj":999}}`
	if err := os.WriteFile(filepath.Join(dir, "hub.json"), []byte(hub), 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "managers", "assistant", "manager.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	mine := `{"extension_resources":{"default_memory_mb":384,"max_memory_mb":768,"total_budget_mb":1200,"oom_score_adj":600,"extensions":{"mem-ext":{"memory_mb":448,"oom_score_adj":700}}}}`
	if err := os.WriteFile(file, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(dir, file)
	if err != nil {
		t.Fatal(err)
	}
	er := cfg.ExtensionResources
	if er.DefaultMemoryMB == nil || *er.DefaultMemoryMB != 384 || er.MaxMemoryMB != 768 || er.TotalBudgetMB != 1200 {
		t.Fatalf("extension_resources = %+v", er)
	}
	if er.OOMScoreAdj == nil || *er.OOMScoreAdj != 600 {
		t.Fatalf("oom_score_adj = %+v", er.OOMScoreAdj)
	}
	ov := er.Extensions["mem-ext"]
	if ov.MemoryMB == nil || *ov.MemoryMB != 448 || ov.OOMScoreAdj == nil || *ov.OOMScoreAdj != 700 {
		t.Fatalf("per-extension override = %+v", ov)
	}
}

func TestExtensionRestartRouteRecoversAndRejectsDisabled(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux process test")
	}
	h, _ := extensionTestHub(t)
	mux := h.routes()
	master := h.cfg.Token

	// Install a simple local package (unsandboxed in extensionTestHub where noDefault=true).
	code, pv := call(t, mux, "POST", "/api/v1/extensions/-/preview", master, `{"source": "dir:`+boxedPackage(t)+`"}`)
	if code != 200 {
		t.Fatalf("preview: %d %v", code, pv)
	}
	code, d := call(t, mux, "POST", "/api/v1/extensions/-/install", master,
		fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q}`, pv["preview_id"], pv["permissions_digest"]))
	if code != 200 {
		t.Fatalf("install: %d %v", code, d)
	}
	waitLong(t, "boxed extension ready", func() bool {
		hp := h.extensions.get("boxed")
		return hp != nil && hp.proc != nil && hp.proc.Ready()
	})
	firstProc := h.extensions.get("boxed").proc

	// Verify spec got both OOMScoreAdj and GOMEMLIMIT (manifest had memory_mb: 256 -> 85% = 217MiB).
	if gotAdj := firstProc.Spec().OOMScoreAdj; gotAdj != DefaultExtensionOOMScoreAdj {
		t.Fatalf("installed extension OOMScoreAdj = %d, want %d", gotAdj, DefaultExtensionOOMScoreAdj)
	}
	if !slices.Contains(firstProc.Spec().Env, "GOMEMLIMIT=217MiB") {
		t.Fatalf("expected GOMEMLIMIT=217MiB from manifest memory_mb=256, got env %v", firstProc.Spec().Env)
	}

	// Manual restart via POST /api/v1/extensions/{id}/-/restart replaces the Proc cleanly.
	code, restarted := call(t, mux, "POST", "/api/v1/extensions/boxed/-/restart", master, `{}`)
	if code != 200 {
		t.Fatalf("restart: %d %v", code, restarted)
	}
	waitLong(t, "boxed extension ready after restart", func() bool {
		hp := h.extensions.get("boxed")
		return hp != nil && hp.proc != nil && hp.proc != firstProc && hp.proc.Ready()
	})

	// Admin restart route works too (signed-in admin session).
	secondProc := h.extensions.get("boxed").proc
	admin := b1SignedIn(t, h)
	if acode, abody, _ := admin.do("POST", "/api/v1/admin/extensions/boxed/restart", `{}`); acode != http.StatusOK {
		t.Fatalf("admin restart: %d %v", acode, abody)
	}
	waitLong(t, "boxed extension ready after admin restart", func() bool {
		hp := h.extensions.get("boxed")
		return hp != nil && hp.proc != nil && hp.proc != secondProc && hp.proc.Ready()
	})

	// Disabled extension refuses manual restart with 409 disabled.
	code, _ = call(t, mux, "PUT", "/api/v1/extensions/boxed/-/enabled", master, `{"enabled": false}`)
	if code != 200 {
		t.Fatalf("disable: %d", code)
	}
	code, body := call(t, mux, "POST", "/api/v1/extensions/boxed/-/restart", master, `{}`)
	if code != http.StatusConflict || body["code"] != "disabled" {
		t.Fatalf("restart while disabled: %d %v, want 409 disabled", code, body)
	}
}

func TestExtensionSandboxReceivesOOMScoreAdjAndGOMEMLIMIT(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	if sup := sandbox.Probe(); !sup.Available() {
		t.Skip("no sandbox here: " + sup.Why)
	}
	h, _ := extensionTestHub(t)
	h.extensions.sandboxes.noDefault = false
	mux := h.routes()
	master := h.cfg.Token

	code, pv := call(t, mux, "POST", "/api/v1/extensions/-/preview", master, `{"source": "dir:`+boxedPackage(t)+`"}`)
	if code != 200 {
		t.Fatalf("preview: %d %v", code, pv)
	}
	code, d := call(t, mux, "POST", "/api/v1/extensions/-/install", master,
		fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q}`, pv["preview_id"], pv["permissions_digest"]))
	if code != 200 {
		t.Fatalf("install: %d %v", code, d)
	}
	var got map[string]any
	waitLong(t, "boxed extension answering inside bwrap", func() bool {
		hp := h.extensions.get("boxed")
		if hp == nil || hp.proc == nil || !hp.proc.Ready() {
			return false
		}
		var status int
		status, got = call(t, mux, "GET", "/api/v1/extensions/boxed/probe", master, "")
		return status == 200 && got["gomemlimit"] != nil
	})
	if got["gomemlimit"] != "217MiB" {
		t.Fatalf("sandboxed extension GOMEMLIMIT = %v, want 217MiB", got["gomemlimit"])
	}
	rawAdj, _ := got["oom_score_adj"].(string)
	adj, err := strconv.Atoi(rawAdj)
	if err != nil || adj < DefaultExtensionOOMScoreAdj {
		t.Fatalf("sandboxed extension oom_score_adj = %q (%v), want >= %d", rawAdj, err, DefaultExtensionOOMScoreAdj)
	}
}
