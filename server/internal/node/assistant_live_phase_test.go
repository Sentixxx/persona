package node

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const phaseID = "11111111-2222-3333-4444-555555555555"

// phaseNode is assistantNode whose log the test reads.
func phaseNode(t *testing.T) (*Node, *bytes.Buffer) {
	n := assistantNode(t)
	var buf bytes.Buffer
	n.logger = log.New(&buf, "", 0)
	return n, &buf
}

// phaseStream runs one process's stdout: the reader ends the wait when it closes, so a turn goes in one call.
func phaseStream(n *Node, p *assistantProc, lines ...string) {
	n.readAssistant(p, strings.NewReader(strings.Join(lines, "\n")+"\n"))
}

const (
	evStartCold  = `{"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":3,"cache_read_input_tokens":0,"cache_creation_input_tokens":94914}}},"parent_tool_use_id":null}`
	evStartWarm  = `{"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":3,"cache_read_input_tokens":94914,"cache_creation_input_tokens":120}}},"parent_tool_use_id":null}`
	evThink      = `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"which first"}},"parent_tool_use_id":null}`
	evText       = `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"你好"}},"parent_tool_use_id":null}`
	evResultOK   = `{"type":"result","subtype":"success","result":"你好"}`
	evResultFail = `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 529 overloaded"}`
)

// Acceptance 1: a cold turn goes starting -> loading -> waiting -> thinking -> replying, each once, in order, cold.
func TestLivePhaseColdTurnInOrder(t *testing.T) {
	n, logs := phaseNode(t)
	p := &assistantProc{id: phaseID, agent: "claude", busy: true}
	n.livePhaseBegin(phaseID, true)
	n.livePhaseAdvance(phaseID, proto.LivePhaseLoading)
	n.livePhaseFacts(phaseID, 2)
	l, _ := n.livePhases.live(phaseID, time.Now())
	if l.Phase != proto.LivePhaseLoading || !l.Cold || l.Facts == nil || l.Facts.WaitingOnOwner != 2 {
		t.Fatalf("loading line = %+v", l)
	}
	phaseStream(n, p, evStartCold, evThink, evThink, evText, evText, evResultOK)
	if !strings.Contains(logs.String(), "phase=waiting cold=true cache_read=0 cache_write=94914") {
		t.Fatalf("log: %s", logs)
	}
	want := []string{"starting", "loading", "waiting", "thinking", "replying"}
	if got := n.livePhases.history(phaseID); !slices.Equal(got, want) {
		t.Fatalf("phases = %v, want %v", got, want)
	}
	if _, ok := n.livePhases.live(phaseID, time.Now()); ok {
		t.Fatal("the wait must be over once the words came")
	}
}

// Acceptance 2: a warm turn starts at waiting (no starting, no loading) and stays warm on a cache read.
func TestLivePhaseWarmTurnSkipsStartingAndLoading(t *testing.T) {
	n, logs := phaseNode(t)
	p := &assistantProc{id: phaseID, agent: "claude", busy: true}
	n.livePhaseBegin(phaseID, false)
	phaseStream(n, p, evStartWarm, evText, evResultOK)
	if !strings.Contains(logs.String(), "phase=waiting cold=false") {
		t.Fatalf("a cache read is no cold turn: %s", logs)
	}
	if got := n.livePhases.history(phaseID); !slices.Equal(got, []string{"waiting", "replying"}) {
		t.Fatalf("phases = %v", got)
	}
}

// A running process whose request read nothing from the cache (it expired) is cold all the same.
func TestLivePhaseCacheMissMakesWarmProcessCold(t *testing.T) {
	n := assistantNode(t)
	n.livePhaseBegin(phaseID, false)
	n.livePhaseAnswerBegan(phaseID, 0, 94914) // as the reader does on message_start
	if l, _ := n.livePhases.live(phaseID, time.Now()); !l.Cold || l.Phase != proto.LivePhaseWaiting {
		t.Fatalf("line = %+v", l)
	}
}

// Acceptance 3: slow turns on exactly at livePhaseSlow, not a moment before, and not while it already thinks.
func TestLivePhaseSlowThreshold(t *testing.T) {
	began := time.Date(2026, 12, 1, 20, 4, 4, 0, time.UTC)
	turn := &livePhaseTurn{phase: proto.LivePhaseLoading, began: began, cold: true}
	if livePhaseLine(turn, began.Add(livePhaseSlow-time.Millisecond)).Slow {
		t.Fatal("slow before the threshold")
	}
	if !livePhaseLine(turn, began.Add(livePhaseSlow)).Slow {
		t.Fatal("not slow at the threshold")
	}
	if got := livePhaseLine(turn, began.Add(52*time.Second+400*time.Millisecond)).ElapsedS; got != 52 {
		t.Fatalf("elapsed_s = %d, want 52 (it must tick so the apps never take the line for stale)", got)
	}
	turn.phase = proto.LivePhaseThinking
	if livePhaseLine(turn, began.Add(time.Minute)).Slow {
		t.Fatal("a turn that thinks is no longer waiting")
	}
}

// Acceptance 4: a phase that did not happen is not reported, and a turn never goes back.
func TestLivePhaseNeverRegressesOrRepeats(t *testing.T) {
	var l livePhases
	now := time.Now()
	l.begin(phaseID, proto.LivePhaseWaiting, false, now)
	if l.begin(phaseID, proto.LivePhaseStarting, true, now) {
		t.Fatal("a second message while one waits must not start the wait again")
	}
	if l.advance(phaseID, proto.LivePhaseLoading) || l.advance(phaseID, proto.LivePhaseWaiting) {
		t.Fatal("went back or repeated")
	}
	l.advance(phaseID, proto.LivePhaseReplying)
	if l.advance(phaseID, proto.LivePhaseThinking) {
		t.Fatal("a phase after the words came")
	}
	if got := l.history(phaseID); !slices.Equal(got, []string{"waiting", "replying"}) {
		t.Fatalf("phases = %v", got)
	}
}

// A retry keeps the phase and carries the attempt; a turn that fails before its first words clears the line.
func TestLivePhaseRetryThenFailureBeforeFirstToken(t *testing.T) {
	n := assistantNode(t)
	p := &assistantProc{id: phaseID, agent: "claude", busy: true}
	n.watches = map[string]*watch{phaseID: {id: phaseID, cancel: func() {}}}
	all, pw := hubPushes(n)
	defer pw.Close()
	n.livePhaseBegin(phaseID, false)
	phaseStream(n, p, `{"type":"system","subtype":"api_retry","attempt":2,"max_retries":10,"retry_delay_ms":1200,"error_status":529}`, evResultFail)
	var lines []string
	for len(lines) < 3 {
		select {
		case m := <-all:
			if m.Event == "session.live" {
				lines = append(lines, string(m.Params))
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("pushes = %v", lines)
		}
	}
	if !strings.Contains(lines[1], `"phase":"waiting"`) || !strings.Contains(lines[1], `"retry_attempt":2`) || !strings.Contains(lines[1], `"retry_max":10`) ||
		!strings.Contains(lines[2], `"live":null`) {
		t.Fatalf("pushes = %v", lines)
	}
	if _, ok := n.livePhases.live(phaseID, time.Now()); ok {
		t.Fatal("a failed turn must clear the wait")
	}
	if got := n.livePhases.history(phaseID); slices.Contains(got, "replying") || slices.Contains(got, "thinking") {
		t.Fatalf("phases that never happened: %v", got)
	}
}

// A process that goes away mid-wait ends it too.
func TestLivePhaseProcessExitEndsWait(t *testing.T) {
	n := assistantNode(t)
	p := &assistantProc{id: phaseID, agent: "claude", busy: true}
	n.livePhaseBegin(phaseID, true)
	phaseStream(n, p) // the reader returns: stdout closed
	if n.livePhases.waiting(phaseID) {
		t.Fatal("wait outlived its process")
	}
}

// Acceptance 5: a stream nobody began a wait for (an Agents session, a turn Claude started on its own) reports no
// phase, and a status line without one encodes exactly as before.
func TestLivePhaseAgentsUnchanged(t *testing.T) {
	n := assistantNode(t)
	p := &assistantProc{id: phaseID, agent: "claude", busy: true}
	phaseStream(n, p, evStartCold, evThink, evText, evResultOK)
	if got := n.livePhases.history(phaseID); len(got) != 0 {
		t.Fatalf("phases without a wait: %v", got)
	}
	raw, _ := json.Marshal(&proto.SessionLive{Verb: "Frosting", ElapsedS: 3, Thinking: true, At: "2026-01-02T03:04:05Z"})
	if want := `{"verb":"Frosting","elapsed_s":3,"thinking":true,"at":"2026-01-02T03:04:05Z"}`; string(raw) != want {
		t.Fatalf("encoding changed: %s", raw)
	}
	a := &proto.SessionLive{Phase: "loading", Facts: &proto.LiveFacts{WaitingOnOwner: 2}}
	b := &proto.SessionLive{Phase: "loading", Facts: &proto.LiveFacts{WaitingOnOwner: 2}}
	c := &proto.SessionLive{Phase: "loading", Facts: &proto.LiveFacts{WaitingOnOwner: 3}}
	if !sameLive(a, b) || sameLive(a, c) || sameLive(a, &proto.SessionLive{Phase: "loading"}) {
		t.Fatal("sameLive compares facts by value")
	}
}

// The line reaches a client that watches the conversation, as session.live, and ends with null.
func TestLivePhasePushedToWatcher(t *testing.T) {
	n := assistantNode(t)
	n.watches = map[string]*watch{phaseID: {id: phaseID, cancel: func() {}}}
	all, pw := hubPushes(n)
	defer pw.Close()
	n.livePhaseBegin(phaseID, true)
	n.livePhaseFacts(phaseID, 3)
	n.livePhaseEnd(phaseID)
	var got []string
	deadline := time.After(5 * time.Second)
	for len(got) < 3 {
		select {
		case m := <-all:
			if m.Event == "session.live" {
				got = append(got, string(m.Params))
			}
		case <-deadline:
			t.Fatalf("pushes = %v", got)
		}
	}
	if !strings.Contains(got[0], `"phase":"starting"`) || !strings.Contains(got[0], `"cold":true`) ||
		!strings.Contains(got[1], `"facts":{"waiting_on_owner":3}`) || !strings.Contains(got[2], `"live":null`) {
		t.Fatalf("pushes = %v", got)
	}
}

// Through the real send path with the fake CLI: the first message spawns the process (cold, with the snapshot's
// count); the second goes to the running one (warm: no starting, no loading).
func TestLivePhaseSendPathColdThenWarm(t *testing.T) {
	f := cliTestBash(t)
	f.fh.mu.Lock()
	f.fh.context = map[string]any{"text": "snapshot", "waiting_on_owner": 2}
	f.fh.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	id, err := f.n.assistantSend(ctx, "", t.TempDir(), "claude", "你好", nil, "acceptEdits", "high", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	cold := f.n.livePhases.history(id)
	if !slices.Equal(cold, []string{"starting", "loading", "waiting", "replying"}) {
		t.Fatalf("cold phases = %v", cold)
	}
	if !strings.Contains(f.log.String(), "live_phase session="+short(id)+" phase=starting cold=true") {
		t.Fatalf("no phase log: %s", f.log.String())
	}
	if _, err := f.n.assistantSend(ctx, id, "", "claude", "再说一遍", nil, "acceptEdits", "high", cliExec()); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	warm := f.n.livePhases.history(id)[len(cold):]
	if !slices.Equal(warm, []string{"waiting", "replying"}) {
		t.Fatalf("warm phases = %v", warm)
	}
	if f.n.livePhases.waiting(id) {
		t.Fatal("wait left after the turn")
	}
}
