package node

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/host"
)

// A leader conversation an agent runtime runs (a project manager on Antigravity) starts in its project folder or the
// home directory, not the assistant directory. The node's own record that it started the conversation as the
// assistant's (runtime_assistant, kept by the manager across node restarts) makes its MCP server the assistant's
// wherever it runs; an ordinary chat of the same runtime in the same folder stays an agent's.
func TestMCPRuntimeLeaderOutsideTheAssistantDir(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no peer process here")
	}
	lineageWas := nodeLineage
	t.Cleanup(func() { nodeLineage = lineageWas })
	nodeLineage = func() []int { return nil }
	n, hub := runtimeNode(t)
	ask := mcpRelay(t, n, hub)
	dialRuntime(t, n, assistantRuntimeHello())
	n.runtimes.mu.Lock()
	rt := n.runtimes.byRuntime("dsh")
	n.runtimes.mu.Unlock()

	for _, cwd := range []string{n.home, filepath.Join(n.home, "work", "project")} {
		n.runtimes.claim(rt, "session-lead")
		n.runtimes.claim(rt, "session-plain")
		n.state.put("session-lead", sessionState{Launcher: "dsh", Cwd: cwd, RuntimeAssistant: true})
		n.state.put("session-plain", sessionState{Launcher: "dsh", Cwd: cwd})
		for session, want := range map[string]bool{"session-lead": true, "session-plain": false} {
			if got := ask(mcpTools(true, session)); got["assistant"] != want || got["session_id"] != session {
				t.Errorf("cwd %s, %s: relayed %v, want assistant %v", cwd, session, got, want)
			}
			if got := n.isAssistantSession(session); got != want {
				t.Errorf("cwd %s, %s: isAssistantSession %v, want %v", cwd, session, got, want)
			}
		}
	}

	// A user's terminal pane is never the assistant, whatever its record says.
	n.mu.Lock()
	n.agents = map[string]host.Agent{"session-lead": {PaneID: "pane"}}
	n.mu.Unlock()
	if n.isAssistantSession("session-lead") {
		t.Fatal("a pane-hosted session was taken for the assistant's")
	}
}

// The record is a runtime conversation's: a Claude Code / Codex id carrying it is not made the assistant's by it.
func TestRuntimeAssistantRecordOnlyForRuntimeConversations(t *testing.T) {
	for _, tc := range []struct {
		name, id, pane string
		want           bool
	}{
		{name: "native UUID", id: "33333333-3333-4333-8333-333333333333"},
		{name: "scoped Codex ID", id: "c0de-33333333333343338333333333333333"},
		{name: "runtime leader", id: "session-lead", want: true},
		{name: "Antigravity leader", id: "agy-33333333-3333-4333-8333-333333333333", want: true},
		{name: "pane-hosted runtime", id: "session-lead", pane: "pane"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := &Node{state: &stateFile{Sessions: map[string]sessionState{
				tc.id: {Cwd: "/work/project", RuntimeAssistant: true, Pane: tc.pane},
			}}}
			if got := n.isAssistantSession(tc.id); got != tc.want {
				t.Fatalf("runtime record for %q: assistant=%t, want %t", tc.id, got, tc.want)
			}
		})
	}
}

// A Claude Code / Codex leader conversation runs in its project folder as a process the node runs for the assistant:
// its MCP server is the assistant's by the process, not the folder. After a node restart its identity comes back from
// the manager's copy of its state (assistant_start_id), while an ordinary session in the same folder has none.
func TestNativeLeaderOutsideTheAssistantDir(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no peer process here")
	}
	const (
		startID  = "11111111-1111-4111-8111-111111111111"
		leadID   = "22222222-2222-4222-8222-222222222222"
		plainID  = "44444444-4444-4444-8444-444444444444"
		project  = "/work/project"
		launcher = "claude"
	)
	n, hub := runtimeNode(t)
	ask := mcpRelay(t, n, hub)
	n.mu.Lock()
	n.procs[leadID] = &assistantProc{id: leadID, cmd: &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}}
	n.mu.Unlock()
	if got := ask(mcpTools(true, leadID)); got["assistant"] != true || got["session_id"] != leadID {
		t.Fatalf("leader process: relayed %v", got)
	}
	n.mu.Lock()
	delete(n.procs, leadID)
	n.mu.Unlock()
	if got := ask(mcpTools(true, plainID)); got["assistant"] != false {
		t.Fatalf("ordinary process in the leader's folder: relayed %v", got)
	}

	// What the node wrote (state.put) is what the manager gives back at the next start (state.load).
	written, err := json.Marshal(sessionState{Launcher: launcher, Cwd: project, AssistantStartID: startID})
	if err != nil {
		t.Fatal(err)
	}
	var kept db.NodeSession
	if err := json.Unmarshal(written, &kept); err != nil {
		t.Fatal(err)
	}
	loaded, err := json.Marshal(map[string]db.NodeSession{leadID: kept, plainID: {Launcher: launcher, Cwd: project}})
	if err != nil {
		t.Fatal(err)
	}
	var sessions map[string]sessionState
	if err := json.Unmarshal(loaded, &sessions); err != nil {
		t.Fatal(err)
	}
	restarted := &Node{state: newState()}
	restarted.state.merge(sessions)
	if !restarted.isAssistantSession(leadID) || restarted.assistantNativeStart(startID) != leadID {
		t.Fatal("a leader conversation in its project folder lost its identity across a node restart")
	}
	if restarted.isAssistantSession(plainID) {
		t.Fatal("an ordinary session in the leader's folder was taken for the assistant's")
	}
}
