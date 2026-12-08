package assistant

import (
	"fmt"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Native signed-out starts are classified by code, regardless of the node's language.
func TestCodexSignInStartCountsAsAuth(t *testing.T) {
	for _, tc := range []struct{ code, kind string }{{proto.CodeCodexNotLoggedIn, errKindAuth}, {proto.CodeClaudeNotLoggedIn, errKindAuth}, {proto.CodeAgyStartTimeout, errKindTimeout}} {
		s, f := launcherHealthHubOn(t, newStorelessService)
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			f.onCheck = func(*fakeHub) { <-release } // the start's record, before the check it calls for replaces it
			err := fmt.Errorf("session.start: %w", &rpc.Error{Code: tc.code,
				Message: "启动失败。"}) // i18n-ignore: a node's words in its default language
			if startStalled(err) || startRefused(err) || !launcherSpecificFailure(err) {
				t.Fatalf("stalled %v, refused %v, launcher's %v", startStalled(err), startRefused(err), launcherSpecificFailure(err))
			}
			if got, _ := codedStartRefusal(err); got != tc.code {
				t.Fatalf("task code %q, want %q", got, tc.code)
			}
			s.recordStartFailure(t.Context(), "l4", "work", err)
			synctest.Wait()
			if r := healthState(s, "l4", "work"); r.Kind != tc.kind || r.Source != healthSourceStart || r.State == healthOK {
				t.Fatalf("recorded %+v", r)
			}
			close(release)
			synctest.Wait()
		})
	}
}
