package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func prepareClearSegment(t *testing.T, n *Node, launcher, cwd, model string) string {
	t.Helper()
	raw, err := nodeCall(t, n, "assistant.segment.prepare", map[string]any{
		"operation_id": "clear-operation", "session_id": "older-physical-segment", "launcher": launcher,
		"cwd": cwd, "model": model, "permission_mode": "plan", "permission_mode_explicit": true,
		"supervision_instructions": "Follow this direction's policy.", "text": "This is old context.",
	})
	var res struct {
		SessionID string `json:"session_id"`
		Prepared  bool
	}
	if err != nil || json.Unmarshal(raw, &res) != nil || !res.Prepared || res.SessionID == "" || res.SessionID == "older-physical-segment" {
		t.Fatalf("prepare %s: %s, %v", launcher, raw, err)
	}
	return res.SessionID
}

func sendPreparedClear(t *testing.T, n *Node, id string, resumeOnly bool) (json.RawMessage, error) {
	t.Helper()
	return nodeCall(t, n, "assistant.send", map[string]any{
		"session_id": id, "resume_only": resumeOnly, "text": "First real input.",
		"supervision_instructions": "Follow this direction's policy.", "segment_epoch": 2,
	})
}

func TestPreparedClearClaudeFirstInputAfterNodeRestart(t *testing.T) {
	f := cliTestBash(t)
	id := prepareClearSegment(t, f.n, "claude", t.TempDir(), "sonnet")
	if args := f.file("cli-argv"); !strings.Contains(args, "--session-id "+id) || !strings.Contains(args, "--model sonnet") || !strings.Contains(args, "Follow this direction's policy.") {
		t.Fatalf("prepared Claude identity, model or role missing: %s", args)
	}
	if input := f.file("stdin.jsonl"); !strings.Contains(input, `"mode":"plan"`) || strings.Contains(input, `"type":"user"`) {
		t.Fatalf("Claude preparation input: %s", input)
	}
	f.n.stopAllAssistants()
	n := codexTestNode(t)
	withFakeHub(t, n)
	t.Cleanup(n.stopAllAssistants)
	state, _ := f.n.state.get(id)
	n.state.merge(map[string]sessionState{id: state})
	raw, err := sendPreparedClear(t, n, id, true)
	if err != nil || !strings.Contains(string(raw), id) {
		t.Fatalf("first Claude input after restart: %s, %v", raw, err)
	}
	cliWait(t, "only the real input reaches Claude", func() bool {
		return strings.Count(f.file("stdin.jsonl"), `"type":"user"`) == 1
	})
	if in := f.file("stdin.jsonl"); !strings.Contains(in, "First real input.") || strings.Contains(in, "This is old context.") {
		t.Fatalf("Claude first input: %s", in)
	}
}

func TestPreparedClearCodexKeepsIDOrRefusesMissingThread(t *testing.T) {
	for _, missing := range []bool{false, true} {
		name := "after restart"
		if missing {
			name = "rollout removed"
		}
		t.Run(name, func(t *testing.T) {
			fakeCodexHome(t, testThread)
			trace := t.TempDir()
			t.Setenv("PERSONA_FAKE_CODEX_TRACE", trace)
			t.Setenv("PERSONA_FAKE_CODEX_COMPLETE", "1")
			rollout := filepath.Join(trace, "rollout-2026-01-01T00-00-00-"+testThread+".jsonl")
			if err := os.WriteFile(rollout, []byte(`{"type":"session_meta","payload":{"id":"`+testThread+`"}}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PERSONA_FAKE_CODEX_PATH", rollout)
			n := codexTestNode(t)
			withFakeHub(t, n)
			t.Cleanup(n.stopAllAssistants)
			id := prepareClearSegment(t, n, "codex", t.TempDir(), "gpt-5")
			startPath := filepath.Join(trace, "thread-start")
			start, err := os.ReadFile(startPath)
			if err != nil || !strings.Contains(string(start), `"model":"gpt-5"`) || !strings.Contains(string(start), `"sandbox":"read-only"`) || !strings.Contains(string(start), "Follow this direction's policy.") {
				t.Fatalf("prepared Codex options: %s, %v", start, err)
			}
			turnPath := filepath.Join(trace, "turn-start")
			if _, err := os.Stat(turnPath); !os.IsNotExist(err) {
				t.Fatalf("preparation sent a model input: %v", err)
			}
			n.stopAllAssistants()
			if err := os.Remove(startPath); err != nil {
				t.Fatal(err)
			}
			cold := codexTestNode(t)
			withFakeHub(t, cold)
			t.Cleanup(cold.stopAllAssistants)
			state, _ := n.state.get(id)
			cold.state.merge(map[string]sessionState{id: state})
			if missing {
				if err := os.Remove(rollout); err != nil {
					t.Fatal(err)
				}
			} else {
				cold.setPath(id, rollout) // what the new node learns while listing persisted rollouts
			}
			raw, err := sendPreparedClear(t, cold, id, false)
			if missing {
				if rpcCode(err) != "missing_generation" {
					t.Fatalf("missing prepared thread: %s, %v", raw, err)
				}
				if _, err := os.Stat(turnPath); !os.IsNotExist(err) {
					t.Fatalf("missing thread ran an input: %v", err)
				}
			} else {
				if err != nil || !strings.Contains(string(raw), id) {
					t.Fatalf("first Codex input after restart: %s, %v", raw, err)
				}
				turn, err := os.ReadFile(turnPath)
				if err != nil || !strings.Contains(string(turn), "First real input.") || strings.Contains(string(turn), "This is old context.") {
					t.Fatalf("Codex first input: %s, %v", turn, err)
				}
			}
			if _, err := os.Stat(startPath); !os.IsNotExist(err) {
				t.Fatalf("cold first input allocated a replacement thread: %v", err)
			}
		})
	}
}

func TestPreparedClearAgyKeepsPolicyOnFirstInputAfterNodeRestart(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["launcher"], hello["agent"] = "agy", "agy", "agy"
	hello["caps"].(map[string]any)["supervision_policy"] = true
	host := dialRuntime(t, n, hello)
	cwd := t.TempDir()
	row := proto.Session{SessionID: "agy-01a19300-7e92-7073-9bb8-d2ad3126f328", Cwd: cwd, Status: proto.StatusIdle, PermissionMode: "plan"}
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": row}, nil
		}
		return map[string]bool{"ok": true}, nil
	}
	id := prepareClearSegment(t, n, "agy", cwd, "gemini-test")
	starts := host.got("session.start")
	if id != row.SessionID || len(starts) != 1 || len(host.got("session.send")) != 0 {
		t.Fatalf("agy did not allocate one empty segment: %s", id)
	}
	start := string(starts[0])
	if !strings.Contains(start, `"model":"gemini-test"`) || !strings.Contains(start, `"permission_mode":"plan"`) || !strings.Contains(start, "Follow this direction's policy.") || strings.Contains(start, "This is old context.") {
		t.Fatalf("agy start options: %s", start)
	}
	cold, coldHub := runtimeNode(t)
	assistantHub(coldHub)
	state, _ := n.state.get(id)
	cold.state.merge(map[string]sessionState{id: state})
	reconnected := dialRuntime(t, cold, hello)
	if err := reconnected.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{row}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the runtime reports the same segment after restart", func() bool {
		return listed(t, cold)[id].SessionID == id
	})
	raw, err := sendPreparedClear(t, cold, id, true)
	sends := reconnected.got("session.send")
	if err != nil || !strings.Contains(string(raw), id) || len(sends) != 1 || len(reconnected.got("session.start")) != 0 {
		t.Fatalf("first agy input after restart: %s, %v, %d sends", raw, err, len(sends))
	}
	send := string(sends[0])
	if !strings.Contains(send, "First real input.") || !strings.Contains(send, "Follow this direction's policy.") || strings.Contains(send, "This is old context.") {
		t.Fatalf("agy first input: %s", send)
	}
}

func TestPreparedClearRefusesRuntimeWithoutRolePolicy(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	host := dialRuntime(t, n, assistantRuntimeHello())
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": proto.Session{SessionID: "session-unsupported", Status: proto.StatusIdle}}, nil
		}
		return map[string]bool{"ok": true}, nil
	}
	_, err := nodeCall(t, n, "assistant.segment.prepare", map[string]any{
		"operation_id": "clear-operation", "launcher": "dsh", "cwd": t.TempDir(), "supervision_instructions": "Direction policy.",
	})
	if rpcCode(err) != assistantwire.CodeSupervisionRuntime || len(host.got("session.start")) != 0 {
		t.Fatalf("prepared without a role policy channel: %v", err)
	}
}

func clearSegmentCodex(t *testing.T) (*Node, *codexConn, *fakeAppServer) {
	t.Helper()
	n := codexTestNode(t)
	withFakeHub(t, n)
	p, c, f := newFakeCodex(t, n, t.TempDir())
	p.id, c.threadID = testThread, testThread
	n.procs[testThread] = p
	n.state.put(testThread, sessionState{Launcher: "codex", Cwd: p.cwd})
	f.mu.Lock()
	f.results["thread/backgroundTerminals/list"] = map[string]any{"data": []any{}}
	f.results["thread/read"] = map[string]any{"thread": map[string]any{"id": testThread, "status": map[string]string{"type": "active"}}}
	f.mu.Unlock()
	codexEvent(t, c, "turn/started", map[string]any{"threadId": testThread, "turn": map[string]any{"id": "turn-1"}})
	return n, c, f
}

func TestClearSegmentRetireRefusesQueuedInputAndPendingCard(t *testing.T) {
	for _, kind := range []string{"queued input", "pending card"} {
		t.Run(kind, func(t *testing.T) {
			n, c, _ := clearSegmentCodex(t)
			codexEvent(t, c, "turn/completed", map[string]any{"threadId": testThread, "turn": map[string]string{"id": "turn-1", "status": "completed"}})
			switch kind {
			case "queued input":
				c.p.mu.Lock()
				c.p.written = append(c.p.written, assistantInput{queued: true})
				c.p.mu.Unlock()
			case "pending card":
				n.setPendingInteractionSessions([]string{testThread})
			}
			call := func() error {
				_, err := nodeCall(t, n, "assistant.segment.retire", map[string]any{"session_id": testThread, "segment_epoch": 1})
				return err
			}
			if err := call(); rpcCode(err) != assistantwire.CodeConversationBusy {
				t.Fatalf("retired with %s: %v", kind, err)
			}
			if st, _ := n.state.get(testThread); st.SegmentRetired {
				t.Fatal("refusal retired the segment")
			}
			n.setPendingInteractionSessions(nil)
			c.p.mu.Lock()
			c.p.written = nil
			c.p.mu.Unlock()
			if err := call(); err != nil {
				t.Fatalf("retirement retry: %v", err)
			}
		})
	}
}

func TestClearSegmentRetireRechecksCardAfterRefreshingTasks(t *testing.T) {
	n, c, _ := clearSegmentCodex(t)
	codexEvent(t, c, "turn/completed", map[string]any{"threadId": testThread, "turn": map[string]string{"id": "turn-1", "status": "completed"}})
	// Wait for the completion notification's inventory sync before making the cached list stale.
	waitFor(t, "completion inventory", func() bool {
		c.p.mu.Lock()
		defer c.p.mu.Unlock()
		return c.p.tasksObserved
	})
	c.p.mu.Lock()
	c.p.tasks = []string{"finished background task"}
	c.p.mu.Unlock()
	c.writeMessage = func(raw []byte) error {
		var call codexMessage
		if json.Unmarshal(raw, &call) == nil && call.Method == "thread/backgroundTerminals/list" {
			n.setPendingInteractionSessions([]string{testThread})
		}
		return c.p.write(raw)
	}
	req := map[string]any{"session_id": testThread, "segment_epoch": 1}
	if _, err := nodeCall(t, n, "assistant.segment.retire", req); rpcCode(err) != assistantwire.CodeConversationBusy {
		t.Fatalf("retirement after card arrived: %v", err)
	}
	if st, _ := n.state.get(testThread); st.SegmentRetired {
		t.Fatal("retirement sealed while a card was pending")
	}
	n.setPendingInteractionSessions(nil)
	if _, err := nodeCall(t, n, "assistant.segment.retire", req); err != nil {
		t.Fatalf("retirement retry: %v", err)
	}
}
