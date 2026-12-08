package fleetcountadapt

import (
	"github.com/nwverse/persona/server/internal/proto"
	"testing"
)

func TestOfflineAssistantRewindViews(t *testing.T) {
	for _, tc := range []struct{ id, origin string }{
		{"main-chat", ""}, {"leader-chat", "direction"}, {"ordinary-chat", ""},
	} {
		t.Run(tc.id, func(t *testing.T) {
			rows := []proto.Session{{MachineID: "server", SessionID: tc.id, Origin: tc.origin, Assistant: true,
				Status: proto.StatusOffline, State: proto.StateOffline,
				Capabilities: &proto.SessionCapabilities{Read: true, Send: true, Rewind: proto.Bool(true), RewindCode: proto.Bool(false), EditInPlace: true}}}
			AttachViews(rows, func(*proto.Session) bool { return false }, nil)
			v := rows[0].View()
			if v == nil || v.Phase != "idle" || v.Reason == nil || v.Reason.Kind != "not_running" {
				t.Fatalf("offline assistant view = %+v", v)
			}
		})
	}
}
