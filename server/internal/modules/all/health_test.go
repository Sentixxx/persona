package all

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// The Health module is provided to the assistant host exactly when the build tags keep it. Run with -tags
// persona_without_health or persona_core_only as well (scripts/ci/server.sh).
func TestHealthFollowsTheBuildTags(t *testing.T) {
	if got, want := healthhost.InBuild(moduleswitch.Set{}), slices.Contains(wantModules, "health"); got != want {
		t.Fatalf("health provided: %v, want %v for this build's tags", got, want)
	}
}
