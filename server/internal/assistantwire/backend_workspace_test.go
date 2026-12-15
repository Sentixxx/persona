package assistantwire_test

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestWorkspaceRetentionRequiresOptIn(t *testing.T) {
	for _, hours := range []*int{nil, new(0), new(-1), new(assistantwire.MaxWorkspaceRetentionHours + 1)} {
		retention := assistantwire.WorkspaceRetentionFromLegacy(hours)
		if _, enabled := retention.Grace(); enabled || retention != assistantwire.WorkspaceRetentionOff {
			t.Fatalf("unexpected automatic cleanup policy %q", retention)
		}
	}
	for _, hours := range []int{1, 24, 37, assistantwire.MaxWorkspaceRetentionHours} {
		retention := assistantwire.WorkspaceRetentionFromLegacy(&hours)
		if grace, enabled := retention.Grace(); !enabled || grace != time.Duration(hours)*time.Hour {
			t.Fatalf("legacy hours %d became %q", hours, retention)
		}
	}
}

// The central Routes literal spells the prepare route out (it takes no new name, archguard central_lists_test.go);
// the hub relays it only while that string is still RouteBackendWorkspacePrepare, which the manager and the hub's
// timeout use (#17925).
func TestBackendWorkspacePrepareRouteIsRelayed(t *testing.T) {
	if !slices.Contains(assistantwire.Routes, assistantwire.RouteBackendWorkspacePrepare) {
		t.Fatalf("Routes does not have %q: the hub would not relay the manager's prepare route", assistantwire.RouteBackendWorkspacePrepare)
	}
}
