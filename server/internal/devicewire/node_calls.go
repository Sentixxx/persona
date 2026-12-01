package devicewire

import (
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Engine selection and terminal cleanup RPCs sent to a node.
const (
	MethodEngineUse       = "engine.use"
	MethodTerminalUnwatch = "terminal.unwatch"
	MethodPing            = "ping"
	MethodSessionsList    = "sessions.list"
	MethodSessionWatch    = "session.watch"
)

var (
	EngineUseMethod       = buswire.Method[EngineUseParams, buswire.None]{Name: MethodEngineUse}
	TerminalUnwatchMethod = buswire.Method[TerminalUnwatchParams, buswire.None]{Name: MethodTerminalUnwatch}
	// PingMethod checks that the node answers; an old node without it answers with an unknown-method error.
	PingMethod = buswire.Method[buswire.None, buswire.None]{Name: MethodPing}
	// SessionsListMethod asks the node for all its sessions with an empty request.
	SessionsListMethod = buswire.Method[buswire.None, SessionsListReply]{Name: MethodSessionsList}
	// SessionWatchMethod asks the node to stream a session's items after a sequence number.
	SessionWatchMethod = buswire.Method[SessionWatchParams, buswire.None]{Name: MethodSessionWatch}
)

// SessionsListReply is a node's answer to sessions.list. Fields a newer node adds are ignored.
type SessionsListReply struct {
	Sessions []proto.Session `json:"sessions"`
}

// SessionWatchParams names the session to watch and the highest item sequence already seen (0 for all).
type SessionWatchParams struct {
	SessionID wireids.SessionID `json:"session_id"`
	SinceSeq  int               `json:"since_seq"`
}

// EngineUseParams carries the single engine for older nodes and the host set with its default.
// Send an empty set with a non-nil Hosts slice so it encodes as [].
type EngineUseParams struct {
	Engine  string   `json:"engine"`
	Hosts   []string `json:"hosts"`
	Default string   `json:"default"`
}

// TerminalUnwatchParams identifies the terminal stream to stop.
type TerminalUnwatchParams struct {
	SessionID wireids.SessionID `json:"session_id"`
}
