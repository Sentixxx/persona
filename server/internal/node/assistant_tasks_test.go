package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestOfflineCodexAssistantRestartDiscoveryAndRecovery(t *testing.T) {
	const id = "019a0000-2000-7000-8000-333333333302"
	for _, first := range []string{"list", "recover"} {
		t.Run(first, func(t *testing.T) {
			n := remoteAssistantTestNode(t)
			cwd := filepath.Join(n.dir, "tracks", "research")
			path := writeOfflineAssistantHeader(t, n.home, id, cwd, nil)
			st := sessionState{Launcher: "codex", Tasks: []string{"watch CI"}, AppMode: "plan",
				SegmentOperation: "segment-receipt", SegmentInputs: []string{"client-input"}, OriginKnown: true}
			saved, err := json.Marshal(map[string]sessionState{id: st})
			if err != nil {
				t.Fatal(err)
			}
			var loaded map[string]sessionState
			if err := json.Unmarshal(saved, &loaded); err != nil {
				t.Fatal(err)
			}
			n.state.merge(loaded)
			if first == "list" {
				count := 0
				for _, row := range n.sessionList(context.Background(), false) {
					if row.SessionID == id {
						count++
						if row.Cwd != cwd || row.Status != proto.StatusOffline {
							t.Fatalf("offline row = %+v", row)
						}
					}
				}
				if count != 1 {
					t.Fatalf("assistant rows = %d, want 1", count)
				}
			} else {
				old := time.Now().Add(-2 * offlineWindow)
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatal(err)
				}
			}
			told := 0
			n.recoverAssistantTasks(func(gotID, text string) error {
				told++
				if row, _ := n.state.get(gotID); gotID != id || row.Cwd != cwd || !strings.Contains(text, "watch CI") {
					t.Fatalf("lost task routed to %s with state %+v and text %q", gotID, row, text)
				}
				return errors.New("keep the task receipt for retry")
			})
			got, _ := n.state.get(id)
			if told != 1 || got.Cwd != cwd || !slices.Equal(got.Tasks, st.Tasks) || got.AppMode != st.AppMode ||
				got.SegmentOperation != st.SegmentOperation || !slices.Equal(got.SegmentInputs, st.SegmentInputs) {
				t.Fatalf("lost-task attempts = %d, state = %+v", told, got)
			}
		})
	}
}

func TestRecoverAssistantTasksAfterConfigReady(t *testing.T) {
	const id = "019a0000-2000-7000-8000-333333333313"
	n := remoteTestNode(t)
	n.sessionConfigReady, n.assistantConfigReady = make(chan struct{}), make(chan struct{})
	n.sessionListingPending.Store(true)
	cwd := identity.HealthDir(n.home)
	writeOfflineAssistantHeader(t, n.home, id, cwd, nil)
	n.state.put(id, sessionState{Launcher: "codex", Tasks: []string{"watch CI"}})
	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box", "manager_id": "assistant"}); err != nil {
		t.Fatal(err)
	}
	told := 0
	ctx, cancel := context.WithTimeout(t.Context(), configWait/2)
	defer cancel()
	n.recoverAssistantTasksAfterConfig(ctx, func(gotID, text string) error {
		told++
		if gotID != id || !strings.Contains(text, "watch CI") {
			t.Errorf("sent to %s with %q", gotID, text)
		}
		return nil
	})
	if st, _ := n.state.get(id); told != 1 || st.Cwd != cwd || len(st.Tasks) != 0 {
		t.Fatalf("told %d times, state = %+v", told, st)
	}
}

func TestRecoverAssistantTasksAfterConfigTimeoutThenLate(t *testing.T) {
	const deferred = "019a0000-2000-7000-8000-333333333314"
	const early = "019a0000-2000-7000-8000-333333333315"
	n := remoteTestNode(t)
	n.sessionConfigReady, n.assistantConfigReady = make(chan struct{}), make(chan struct{})
	n.sessionListingPending.Store(true)
	cwd := identity.HealthDir(n.home)
	writeOfflineAssistantHeader(t, n.home, deferred, cwd, nil)
	n.state.put(deferred, sessionState{Launcher: "codex", Tasks: []string{"watch CI"}})
	n.state.put(early, sessionState{Launcher: "claude", Cwd: identity.AssistantDir(n.home), Tasks: []string{"early task"}})
	attempted := make(chan string, 4)
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		defer close(done)
		n.recoverAssistantTasksAfterConfig(ctx, func(id, _ string) error {
			attempted <- id
			if id == early {
				return errors.New("delivery unconfirmed")
			}
			return nil
		})
	}()
	select {
	case id := <-attempted:
		if id != early {
			t.Fatalf("before full configuration attempted %s, want %s", id, early)
		}
	case <-time.After(configWait + 5*time.Second):
		t.Fatal("the timeout did not trigger a recovery scan")
	}
	n.sessionConfigReceived()
	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box", "manager_id": "assistant"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("late configuration did not finish recovery")
	}
	close(attempted)
	var ids []string
	for id := range attempted {
		ids = append(ids, id)
	}
	if !slices.Equal(ids, []string{deferred}) {
		t.Fatalf("late attempts = %v, want only %s", ids, deferred)
	}
	if st, _ := n.state.get(deferred); st.Cwd != cwd || len(st.Tasks) != 0 {
		t.Fatalf("deferred state = %+v", st)
	}
	if st, _ := n.state.get(early); len(st.Tasks) != 1 {
		t.Fatalf("attempt with unconfirmed delivery was lost: %+v", st)
	}
}

func TestRecoverAssistantTasksAfterConfigCanceled(t *testing.T) {
	n := assistantNode(t)
	n.assistantConfigReady = make(chan struct{})
	n.state.put(testThread, sessionState{Cwd: "/home/u/.persona/assistant", Tasks: []string{"would be sent"}})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.recoverAssistantTasksAfterConfig(ctx, func(id, _ string) error {
			t.Errorf("canceled recovery attempted %s", id)
			return nil
		})
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(configWait / 2):
		t.Fatal("recovery kept waiting for configuration after cancellation")
	}
}

func assistantNode(t *testing.T) *Node {
	t.Helper()
	return &Node{home: t.TempDir(), paths: map[string]string{}, files: map[string]*transcript.File{}, procs: map[string]*assistantProc{},
		agents: map[string]host.Agent{}, state: &stateFile{Sessions: map[string]sessionState{}}, logger: log.New(io.Discard, "", 0),
		metas: map[string]quickMeta{}, bgScans: map[string]*bgScan{}} // a model recovery reads the transcript's meta (#10277)
}

// claude -p reports its running background tasks and monitors (background_tasks_changed); the process waiting on
// them must outlive the idle timeout, and the list goes into the session state for after a restart.
func TestAssistantWithBackgroundTasksIsNotReaped(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	n.state.put(id, sessionState{Launcher: "claude", Cwd: "/home/u/.persona/assistant"})
	p := &assistantProc{id: id}
	stream := func(lines ...string) { n.readAssistant(p, strings.NewReader(strings.Join(lines, "\n")+"\n")) }

	stream(`{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"b1","task_type":"local_bash","description":"Sleep 23 minutes"}]}`,
		`{"type":"result","subtype":"success"}`)
	if st, _ := n.state.get(id); len(st.Tasks) != 1 || st.Tasks[0] != "Sleep 23 minutes" {
		t.Fatalf("remembered tasks %v", st.Tasks)
	}
	later := time.Now().Add(assistantIdleTimeout + time.Minute)
	p.mu.Lock()
	reap := p.reapable(later)
	forgotten := p.reapable(time.Now().Add(assistantTaskMaxIdle + time.Minute))
	p.mu.Unlock()
	if reap {
		t.Fatal("an idle process with a background task running was reaped")
	}
	if !forgotten {
		t.Fatal("a process idle past assistantTaskMaxIdle should go even with tasks")
	}

	stream(`{"type":"system","subtype":"background_tasks_changed","tasks":[]}`)
	p.mu.Lock()
	reap = p.reapable(time.Now().Add(assistantIdleTimeout + time.Minute))
	p.mu.Unlock()
	if !reap {
		t.Fatal("with its tasks done the process is reaped after the idle timeout again")
	}
	if st, _ := n.state.get(id); len(st.Tasks) != 0 {
		t.Fatalf("finished tasks still remembered: %v", st.Tasks)
	}
}

func TestAssistantTaskStateKeepsCodexVisibleAfterRestart(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	n := assistantNode(t)
	next := remoteTestNode(t)
	cwd := identity.AssistantDir(next.home)
	start := time.Now().UTC().Truncate(time.Second)
	legacy := sessionState{Cwd: cwd, Launcher: "codex", StartedAt: start}
	hub := map[string]sessionState{id: legacy}
	tasksHub(t, n, hub)

	n.state.put(id, sessionState{Pane: "pane-1"})
	n.state.merge(map[string]sessionState{id: legacy})
	n.state.put(id, sessionState{})
	tasks := []string{"watch a build"}
	n.rememberTasks(id, tasks)
	saved, err := json.Marshal(hub)
	if err != nil {
		t.Fatal(err)
	}
	var loaded map[string]sessionState
	if err := json.Unmarshal(saved, &loaded); err != nil {
		t.Fatal(err)
	}
	next.state.merge(loaded)
	row := loaded[id]
	if row.Cwd != cwd || row.Launcher != "codex" || !row.StartedAt.Equal(start) ||
		row.Pane != "" || !slices.Equal(row.Tasks, tasks) {
		t.Fatalf("reloaded assistant state: %+v", row)
	}

	dir := filepath.Join(next.codexHome(), "sessions", "2026", "11", "09")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(dir, "rollout-2026-11-09T01-00-00-"+id+".jsonl")
	if err := os.WriteFile(rollout, []byte(`{"type":"session_meta","payload":{"originator":"codex_sdk_ts"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows := next.codexAssistantsAtRest(nil)
	if len(rows) != 1 || rows[0].SessionID != id || rows[0].Cwd != cwd || rows[0].Status != proto.StatusOffline ||
		!next.isAssistantSession(id) {
		t.Fatalf("restarted node did not recognize the resting assistant: %+v", rows)
	}
}

func TestRememberTasksFillsMissingLaunchMetadataFromProcess(t *testing.T) {
	n := assistantNode(t)
	const id = "conv-1"
	cwd := identity.AssistantDir(n.home)
	n.procs[id] = &assistantProc{cwd: cwd, launcher: "codex"}
	tasks := []string{"watch a build"}
	n.state.put(id, sessionState{Tasks: tasks})
	hub := map[string]sessionState{}
	tasksHub(t, n, hub)

	n.rememberTasks(id, tasks)
	if row := hub[id]; row.Cwd != cwd || row.Launcher != "codex" || !slices.Equal(row.Tasks, tasks) {
		t.Fatalf("task sync did not restore missing launch metadata: %+v", row)
	}
}

// After a restart, a conversation whose tasks died gets told once; herdr sessions and running ones are left alone.
func TestRecoverAssistantTasksAfterRestart(t *testing.T) {
	n := assistantNode(t)
	const lost, alive, herdrOne = "11111111-2222-3333-4444-000000000001", "11111111-2222-3333-4444-000000000002", "11111111-2222-3333-4444-000000000003"
	cwd := identity.AssistantDir(n.home)
	n.state.put(lost, sessionState{Cwd: cwd, Tasks: []string{"tail the deploy log", "Sleep 23 minutes"}})
	n.state.put(alive, sessionState{Cwd: cwd, Tasks: []string{"still mine"}})
	n.state.put(herdrOne, sessionState{Cwd: filepath.Join(n.home, "src"), Tasks: []string{"not an assistant"}})
	n.procs[alive] = &assistantProc{id: alive}
	sent := map[string]string{}
	n.recoverAssistantTasks(func(id, text string) error { sent[id] = text; return nil })
	if len(sent) != 1 || !strings.Contains(sent[lost], "tail the deploy log") || !strings.Contains(sent[lost], "Sleep 23 minutes") {
		t.Fatalf("sent %v", sent)
	}
	if st, _ := n.state.get(lost); len(st.Tasks) != 0 {
		t.Fatal("the lost tasks should be forgotten once told")
	}
	n.recoverAssistantTasks(func(id, text string) error { t.Fatalf("told %s twice", id); return nil })
}

// tasksHub stands in for the hub's copy of the session state: what a node writes (state.put) is what the next
// connection's node loads (state.load).
func tasksHub(t *testing.T, n *Node, hub map[string]sessionState) {
	t.Helper()
	n.state.persist = func(id string, v sessionState) { hub[id] = v }
}

// A tell that fails (its launcher not up yet after the restart, the deadline) keeps the record of the lost tasks on
// the hub, so the next connection tells the conversation; dropping it first left the conversation waiting forever
// for a notification that cannot come (#6306).
func TestRecoverAssistantTasksKeptWhenTheTellFails(t *testing.T) {
	const lost = "11111111-2222-3333-4444-000000000001"
	n := assistantNode(t)
	hub := map[string]sessionState{lost: {Cwd: identity.AssistantDir(n.home), Tasks: []string{"watch CI until it finishes"}}}
	tasksHub(t, n, hub)
	n.state.merge(hub)
	tries := 0
	n.recoverAssistantTasks(func(id, text string) error {
		tries++
		return errors.New("launcher not ready: context deadline exceeded")
	})
	if tries != 1 {
		t.Fatalf("tried to tell it %d times, want 1", tries)
	}
	if st, _ := n.state.get(lost); !slices.Equal(st.Tasks, []string{"watch CI until it finishes"}) {
		t.Fatalf("after a failed tell the node remembers %v", st.Tasks)
	}
	if got := hub[lost].Tasks; !slices.Equal(got, []string{"watch CI until it finishes"}) {
		t.Fatalf("after a failed tell the hub keeps %v", got)
	}

	next := assistantNode(t) // the next connection loads what the hub kept
	next.home = n.home
	tasksHub(t, next, hub)
	next.state.merge(hub)
	told := map[string]int{}
	next.recoverAssistantTasks(func(id, text string) error {
		told[id]++
		if !strings.Contains(text, "watch CI until it finishes") {
			t.Errorf("told %q", text)
		}
		return nil
	})
	if told[lost] != 1 || len(told) != 1 {
		t.Fatalf("the next connection told %v, want the conversation once", told)
	}
	if len(hub[lost].Tasks) != 0 {
		t.Fatalf("told, the hub still keeps %v", hub[lost].Tasks)
	}
}

// A tell that goes clears the record once, on the hub too, and only the tasks it named: what the woken conversation
// re-armed while being told is its new list and stays.
func TestRecoverAssistantTasksClearedOnceTold(t *testing.T) {
	const lost, rearmed = "11111111-2222-3333-4444-000000000001", "11111111-2222-3333-4444-000000000002"
	n := assistantNode(t)
	cwd := identity.AssistantDir(n.home)
	hub := map[string]sessionState{
		lost:    {Cwd: cwd, Tasks: []string{"tail the deploy log"}},
		rearmed: {Cwd: cwd, Tasks: []string{"watch CI until it finishes"}},
	}
	tasksHub(t, n, hub)
	n.state.merge(hub)
	told := map[string]int{}
	n.recoverAssistantTasks(func(id, text string) error {
		told[id]++
		if id == rearmed { // the send started its process, which re-armed the watch before the send returned
			n.mu.Lock()
			n.procs[id] = &assistantProc{id: id}
			n.mu.Unlock()
			n.rememberTasks(id, []string{"watch CI again"}) // its background_tasks_changed
		}
		return nil
	})
	if told[lost] != 1 || told[rearmed] != 1 || len(told) != 2 {
		t.Fatalf("told %v, want each conversation once", told)
	}
	if st, _ := n.state.get(lost); len(st.Tasks) != 0 || len(hub[lost].Tasks) != 0 {
		t.Fatalf("told, still remembered: node %v, hub %v", st.Tasks, hub[lost].Tasks)
	}
	if st, _ := n.state.get(rearmed); !slices.Equal(st.Tasks, []string{"watch CI again"}) || !slices.Equal(hub[rearmed].Tasks, st.Tasks) {
		t.Fatalf("the re-armed list was lost: node %v, hub %v", st.Tasks, hub[rearmed].Tasks)
	}
	n.recoverAssistantTasks(func(id, text string) error { t.Fatalf("told %s twice", id); return nil })
}
