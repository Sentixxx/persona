package devicewire_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestNodeControlMethodsKeepLegacyWire(t *testing.T) {
	t.Run("engine use", func(t *testing.T) {
		checkNodeUpdateWire(t, devicewire.EngineUseMethod, "engine.use",
			devicewire.EngineUseParams{Engine: "herdr", Hosts: []string{"herdr", "orca"}, Default: "herdr"},
			`{"engine":"herdr","hosts":["herdr","orca"],"default":"herdr"}`, `{"ok":true}`, buswire.None{})
	})
	t.Run("engine use with empty hosts", func(t *testing.T) {
		checkNodeUpdateWire(t, devicewire.EngineUseMethod, "engine.use",
			devicewire.EngineUseParams{Engine: "herdr", Hosts: []string{}},
			`{"engine":"herdr","hosts":[],"default":""}`, `{"ok":true}`, buswire.None{})
	})
	t.Run("ping", func(t *testing.T) {
		checkNodeUpdateWire(t, devicewire.PingMethod, "ping", buswire.None{}, `{}`, `{}`, buswire.None{})
	})
	t.Run("sessions list", func(t *testing.T) {
		checkNodeUpdateWire(t, devicewire.SessionsListMethod, "sessions.list", buswire.None{}, `{}`,
			`{"sessions":[{"machine_id":"m1","session_id":"s1"}],"future_field":true}`,
			devicewire.SessionsListReply{Sessions: []proto.Session{{MachineID: "m1", SessionID: "s1"}}})
	})
	t.Run("session watch", func(t *testing.T) {
		checkNodeUpdateWire(t, devicewire.SessionWatchMethod, "session.watch",
			devicewire.SessionWatchParams{SessionID: wireids.SessionID("s1"), SinceSeq: 7},
			`{"session_id":"s1","since_seq":7}`, `{}`, buswire.None{})
	})
	t.Run("session watch from the start", func(t *testing.T) {
		checkNodeUpdateWire(t, devicewire.SessionWatchMethod, "session.watch",
			devicewire.SessionWatchParams{SessionID: wireids.SessionID("s1")},
			`{"session_id":"s1","since_seq":0}`, `{}`, buswire.None{})
	})
	t.Run("node info without a query", func(t *testing.T) {
		checkNodeUpdateWire(t, devicewire.NodeInfoMethod, "node.info", nodeproto.NodeInfoQuery{}, `{}`,
			`{"claude_version":"2.1.0"}`, proto.NodeInfo{ClaudeVersion: "2.1.0"})
	})
	t.Run("terminal unwatch", func(t *testing.T) {
		checkNodeUpdateWire(t, devicewire.TerminalUnwatchMethod, "terminal.unwatch",
			devicewire.TerminalUnwatchParams{SessionID: wireids.SessionID("s1")},
			`{"session_id":"s1"}`, `{"ok":true}`, buswire.None{})
	})
}
