package node

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// relayWindowLauncher is the shape of a relay whose model catalog names bare IDs and carries the 1M window as a
// numeric field (models[].context_window plus max_context/compact_window). disableMarker is the per-launcher
// capability the fix adds: such a relay does not route the "[1m]" name marker, so Persona must keep every model ID
// bare while still sending the window numerically.
func relayWindowLauncher(disableMarker bool) proto.ManagedLauncher {
	return proto.ManagedLauncher{
		Name: "relay", Kind: "launcher", API: "messages",
		BaseURL: "https://relay.example.com", Auth: "bearer", APIKey: "sk-test-relay",
		Model:         "vendor/glm-model",
		OpusModel:     "vendor/glm-model",
		SonnetModel:   "vendor/glm-model",
		FableModel:    "vendor/glm-model",
		HaikuModel:    "vendor/flash-model",
		SmallModel:    "vendor/flash-model",
		SubagentModel: "vendor/flash-model",
		MaxContext:    1000000,
		CompactWindow: 1000000,
		Models: []proto.ProviderModel{
			{ID: "vendor/glm-model", Name: "GLM Model", ContextWindow: 1000000},
			{ID: "vendor/flash-model", Name: "Flash Model", ContextWindow: 1000000},
		},
		DisableOneMillionSuffix: disableMarker,
	}
}

// relayBareModelVars are the seven process model variables the relay catalog knows as bare IDs.
var relayBareModelVars = map[string]string{
	"ANTHROPIC_MODEL":                "vendor/glm-model",
	"ANTHROPIC_DEFAULT_OPUS_MODEL":   "vendor/glm-model",
	"ANTHROPIC_DEFAULT_SONNET_MODEL": "vendor/glm-model",
	"ANTHROPIC_DEFAULT_FABLE_MODEL":  "vendor/glm-model",
	"ANTHROPIC_DEFAULT_HAIKU_MODEL":  "vendor/flash-model",
	"ANTHROPIC_SMALL_FAST_MODEL":     "vendor/flash-model",
	"CLAUDE_CODE_SUBAGENT_MODEL":     "vendor/flash-model",
}

// A relay that disables the name marker gets bare IDs in the launch environment, the pinned settings env and the
// env list alike, for an agent start and the main conversation; the 1M window survives as numeric context variables.
func TestProviderEnvRelayWithoutMarkerKeepsBareIDsAndNumericWindow(t *testing.T) {
	l := relayWindowLauncher(true)
	for _, main := range []bool{false, true} {
		env := providerEnv(l, "", "", main)
		for key, want := range relayBareModelVars {
			if got := env[key]; got != want {
				t.Errorf("main=%v: %s=%q, want bare %q", main, key, got, want)
			}
		}
		if got := env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"]; got != "1000000" {
			t.Errorf("main=%v: CLAUDE_CODE_MAX_CONTEXT_TOKENS=%q, want 1000000", main, got)
		}
		if got := env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"]; got != "1000000" {
			t.Errorf("main=%v: CLAUDE_CODE_AUTO_COMPACT_WINDOW=%q, want 1000000", main, got)
		}
		for key, value := range env {
			if strings.Contains(value, oneMillionSuffix) {
				t.Errorf("main=%v: %s=%q still carries the [1m] marker", main, key, value)
			}
		}
	}
	settings := managedSettingsEnv(l)
	for key, want := range relayBareModelVars {
		if got := settings[key]; got != want {
			t.Errorf("settings env: %s=%q, want bare %q", key, got, want)
		}
	}
	for _, kv := range managedEnv(l) {
		key, value, _ := strings.Cut(kv, "=")
		if want, ok := relayBareModelVars[key]; ok && value != want {
			t.Errorf("launch env list: %s=%q, want bare %q", key, value, want)
		}
	}
	// The inferred launcher projection used to attribute running sessions matches the bare model the process runs.
	infer := buildManagedInferLaunchers(map[string]proto.ManagedLauncher{l.Name: l})
	if len(infer) != 1 || infer[0].Model != "vendor/glm-model" {
		t.Fatalf("buildManagedInferLaunchers = %+v, want one relay projected with the bare model", infer)
	}
}

// The default (zero-value) capability keeps the existing marker behavior for launchers whose gateway relies on the
// "[1m]" name suffix, including the tier, small and subagent variables.
func TestProviderEnvDefaultLauncherStillAddsOneMillionMarker(t *testing.T) {
	l := relayWindowLauncher(false)
	env := providerEnv(l, "", "", false)
	want := map[string]string{
		"ANTHROPIC_MODEL":                "vendor/glm-model[1m]",
		"ANTHROPIC_DEFAULT_OPUS_MODEL":   "vendor/glm-model[1m]",
		"ANTHROPIC_DEFAULT_SONNET_MODEL": "vendor/glm-model[1m]",
		"ANTHROPIC_DEFAULT_FABLE_MODEL":  "vendor/glm-model[1m]",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL":  "vendor/flash-model[1m]",
		"ANTHROPIC_SMALL_FAST_MODEL":     "vendor/flash-model[1m]",
		"CLAUDE_CODE_SUBAGENT_MODEL":     "vendor/flash-model[1m]",
	}
	for key, wantValue := range want {
		if got := env[key]; got != wantValue {
			t.Errorf("%s=%q, want %q", key, got, wantValue)
		}
	}
	if got := env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"]; got != "1000000" {
		t.Errorf("CLAUDE_CODE_MAX_CONTEXT_TOKENS=%q, want 1000000", got)
	}
}

// Turning automatic marking off suppresses Persona's own appending but never strips a marker the configuration or an
// explicit model choice already spells.
func TestProviderEnvMarkerDisabledKeepsExplicitMarkedID(t *testing.T) {
	l := relayWindowLauncher(true)
	l.Model = "vendor/glm-model[1m]"
	env := providerEnv(l, "", "", false)
	if got := env["ANTHROPIC_MODEL"]; got != "vendor/glm-model[1m]" {
		t.Errorf("ANTHROPIC_MODEL=%q, want the explicitly marked id kept as written", got)
	}
}

// sdkModel is the single chokepoint for the automatic marker: the capability gates only the append.
func TestSdkModelOneMillionSuffixCapability(t *testing.T) {
	pm := proto.ProviderModel{ID: "m", ContextWindow: markedWindow}
	cases := []struct {
		name string
		l    proto.ManagedLauncher
		m    string
		want string
	}{
		{"default marks a 1M model", proto.ManagedLauncher{}, "m", "m[1m]"},
		{"opt-out keeps the bare id", proto.ManagedLauncher{DisableOneMillionSuffix: true}, "m", "m"},
		{"opt-out keeps an already marked id", proto.ManagedLauncher{DisableOneMillionSuffix: true}, "m[1m]", "m[1m]"},
		{"default does not double-mark", proto.ManagedLauncher{}, "m[1m]", "m[1m]"},
		{"a window at or under 200K is never marked", proto.ManagedLauncher{}, "small", "small"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pm := pm
			if tc.m == "small" {
				pm.ContextWindow = standardWindow
			}
			if got := sdkModel(tc.l, tc.m, pm); got != tc.want {
				t.Errorf("sdkModel(%q) = %q, want %q", tc.m, got, tc.want)
			}
		})
	}
}
