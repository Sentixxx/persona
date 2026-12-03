package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/host"
)

func TestAssistantStartIDKeepsLeaderInWorkspace(t *testing.T) {
	const (
		requestID = "11111111-1111-4111-8111-111111111111"
		sessionID = "22222222-2222-4222-8222-222222222222"
	)
	n := &Node{state: &stateFile{Sessions: map[string]sessionState{
		sessionID: {Cwd: "/work/project", AssistantStartID: requestID},
	}}}
	n.state.put(sessionID, sessionState{Cwd: "/work/project"})
	if !n.isAssistantSession(sessionID) || n.assistantNativeStart(requestID) != sessionID {
		t.Fatal("an Assistant conversation in a workspace lost its identity at rest")
	}
	if res, err := n.hibernateAssistant(t.Context(), sessionID); err != nil || res["stopped"] {
		t.Fatalf("checking an already stopped leader: %v, %v", res, err)
	}
	n.agents = map[string]host.Agent{sessionID: {PaneID: "pane"}}
	if n.isAssistantSession(sessionID) {
		t.Fatal("a terminal session must stay a terminal even when it shares a transcript")
	}
}
