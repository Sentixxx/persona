package proto

import (
	"testing"
	"time"
)

func TestAssistantSendWaitAllowsAgyColdStart(t *testing.T) {
	for _, tc := range []struct {
		name string
		row  Session
		id   string
		want time.Duration
	}{
		{"listed agy", Session{Agent: "agy"}, "agy-session", 2 * time.Minute},
		{"unlisted agy", Session{}, "agy-unlisted-session", 2 * time.Minute},
		{"ordinary Claude", Session{Agent: "claude"}, "claude-session", 30 * time.Second},
		{"terminal refresh", Session{Agent: "claude", PaneID: "pane"}, "claude-session", LauncherRefreshSendWait},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.row.AssistantSendWait(tc.id); got != tc.want {
				t.Fatalf("send wait = %s, want %s", got, tc.want)
			}
		})
	}
}
