package all

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordinghost"
)

// The recording module is provided to the assistant host exactly when the build tags keep it. Run with -tags
// persona_without_recording or persona_core_only as well (scripts/ci/server.sh).
func TestRecordingFollowsTheBuildTags(t *testing.T) {
	if got, want := recordinghost.InBuild(moduleswitch.Set{}), slices.Contains(wantModules, "recording"); got != want {
		t.Fatalf("recording provided: %v, want %v for this build's tags", got, want)
	}
}
