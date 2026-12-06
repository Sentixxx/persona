package all

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// The voice module and its personad voice program are provided exactly when the build tags keep it. Run with -tags
// persona_without_voice or persona_core_only as well (scripts/ci/server.sh).
func TestVoiceFollowsTheBuildTags(t *testing.T) {
	want := slices.Contains(wantModules, "voice")
	if _, got := builtinext.VoiceExtension(moduleswitch.Set{}); got != want {
		t.Fatalf("voice extension provided: %v, want %v for this build's tags", got, want)
	}
	if _, got := builtinext.LookupProgram("voice"); got != want {
		t.Fatalf("voice program provided: %v, want %v for this build's tags", got, want)
	}
}
