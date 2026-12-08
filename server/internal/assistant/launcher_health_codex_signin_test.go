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
	for _, code := range []string{proto.CodeCodexNotLoggedIn, proto.CodeClaudeNotLoggedIn} {
		s, f := launcherHealthHubOn(t, newStorelessService)
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			f.onCheck = func(*fakeHub) { <-release } // the start's record, before the check it calls for replaces it
			err := fmt.Errorf("session.start: %w", &rpc.Error{Code: code,
				Message: "电脑上的 Codex 还没登录：它打开后停在登录界面，Agent 没有启动。\n› 1. Sign in with ChatGPT"}) // i18n-ignore: a node's words in its default language
			if startStalled(err) || startRefused(err) || !launcherSpecificFailure(err) {
				t.Fatalf("stalled %v, refused %v, launcher's %v", startStalled(err), startRefused(err), launcherSpecificFailure(err))
			}
			if got, _ := codedStartRefusal(err); got != code {
				t.Fatalf("task code %q, want %q", got, code)
			}
			s.recordStartFailure(t.Context(), "l4", "work", err)
			synctest.Wait()
			if r := healthState(s, "l4", "work"); r.Kind != errKindAuth || r.Source != healthSourceStart || r.State == healthOK {
				t.Fatalf("recorded %+v", r)
			}
			close(release)
			synctest.Wait()
		})
	}
}
