package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue/supervisetest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func runJSON(t *testing.T, s *Service, self, name string, args map[string]any) (string, error) {
	t.Helper()
	raw, _ := json.Marshal(args)
	return s.runTool(context.Background(), "server", self, name, raw)
}

// agent_interrupt stops a working agent's turn and sends the new instruction right after it; an agent not working
// is not stopped (then still goes); assistant conversations are not its to stop.
func TestAgentInterrupt(t *testing.T) {
	s, f := newQuietService(t)
	f.setSessions("box", proto.Session{SessionID: "s1abcdef", MachineID: "box", Cwd: "/code/app", Agent: "claude",
		Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now()})

	res, err := runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": "s1abcdef", "then": "别等 CI 了，先把测试修好"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res, "Stopped") || !strings.Contains(res, "not undone") {
		t.Fatalf("result: %s", res)
	}
	if got := f.interrupted(); len(got) != 1 || got[0] != "box/s1abcdef" {
		t.Fatalf("interrupted %v", got)
	}
	if sent := sentToAgent(f); len(sent) != 1 || sent[0] != "别等 CI 了，先把测试修好" || sentSources(f)[0] != "conversation conv1" {
		t.Fatalf("sent %q", sent)
	}

	// Idle: nothing to stop; just stopping says so, then is sent as is.
	f.setSessions("box", proto.Session{SessionID: "s1abcdef", MachineID: "box", Cwd: "/code/app", Agent: "claude",
		Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now()})
	if res, err := runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": "s1abcdef"}); err != nil ||
		!strings.Contains(res, "nothing to stop") {
		t.Fatalf("idle: %s %v", res, err)
	}
	if res, err := runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": "s1abcdef", "then": "接着做"}); err != nil ||
		!strings.Contains(res, "was not working: sent") {
		t.Fatalf("idle then: %s %v", res, err)
	}
	if got := len(f.interrupted()); got != 1 {
		t.Fatalf("an idle agent was interrupted: %d", got)
	}

	// Not an assistant conversation; not a read-only source.
	f.setSessions("box", proto.Session{SessionID: "asst0001", MachineID: "box", Assistant: true, Status: proto.StatusWorking},
		proto.Session{SessionID: "ro000001", MachineID: "box", Status: proto.StatusWorking, SourceKind: "codex_history",
			Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "只读"})
	for _, id := range []string{"asst0001", "ro000001"} {
		if _, err := runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": id}); err == nil {
			t.Fatalf("%s was interrupted", id)
		}
	}
	if got := len(f.interrupted()); got != 1 {
		t.Fatalf("interrupted %d", got)
	}
}

func TestAgentInterruptOwnedFollowUpRechecksBoundary(t *testing.T) {
	for _, tc := range []struct {
		name       string
		transfer   bool
		duringStop bool
	}{
		{name: "supervision changes", transfer: true},
		{name: "target space changes"},
		{name: "target space changes while stopping", duringStop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newFakeHub().withMachine()
			f.setSessions("server", proto.Session{SessionID: "conv1", Cwd: assistantHome, Assistant: true})
			s := New(Options{Hub: f, Logf: testLogf(t)})
			s.noBackground = true
			setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "conv1", "server" })
			agent := proto.Session{SessionID: "worker-1", MachineID: "box", Cwd: "/code/app", Status: proto.StatusWorking}
			f.setSessions("box", agent)
			todo, err := s.createTodo(ctx, "Review the budget", "", "conv1", "")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.linkTodoAgent(ctx, todo.ID, agent.MachineID, agent.SessionID, "", agent.Cwd, "claude"); err != nil {
				t.Fatal(err)
			}
			moved := agent
			moved.Space = SpaceHealth
			if tc.duringStop {
				f.answerNode("session.interrupt", func(string, json.RawMessage) (any, error) {
					f.sessions[agent.MachineID] = []proto.Session{moved}
					return map[string]bool{"settled": true}, nil
				})
			} else {
				target := Device{ID: agent.MachineID}
				if !s.ownedAgentFollowUp(ctx, "server", "conv1", target, agent) {
					t.Fatal("initial assignment did not authorize the follow-up")
				}
				if tc.transfer {
					if err := s.superviseTodo(ctx, todo.ID, "another-supervisor", nil, 0); err != nil {
						t.Fatal(err)
					}
				} else {
					f.setSessions(agent.MachineID, moved)
				}
				// Recheck after an initially authorized read, independent of whether
				// logical resolution serves the next snapshot through get or list.
				_, err = s.ownedInterruptTarget(ctx, "server", "conv1", target, agent)
				if err == nil || !strings.Contains(err.Error(), "the Agent's supervision or privacy space changed; nothing was sent") ||
					len(f.interrupted()) != 0 || len(sentToAgent(f)) != 0 {
					t.Fatalf("changed boundary should withhold the follow-up: err=%v interrupts=%v sends=%q", err, f.interrupted(), sentToAgent(f))
				}
				return
			}
			_, err = s.runTool(ctx, "server", "conv1", "agent_interrupt", standingJSON(t, map[string]string{
				"machine": agent.MachineID, "session_id": agent.SessionID, "then": "Review the $500 budget.",
			}))
			wantStops := 0
			if tc.duringStop {
				wantStops = 1
			}
			if err == nil || !strings.Contains(err.Error(), "the Agent's supervision or privacy space changed; nothing was sent") ||
				len(f.interrupted()) != wantStops || len(sentToAgent(f)) != 0 {
				t.Fatalf("changed boundary should withhold the follow-up: err=%v interrupts=%v sends=%q", err, f.interrupted(), sentToAgent(f))
			}
		})
	}
}

// agent_supervise makes an agent the main conversation did not hand out one of its supervised tasks (a todo with
// the agent, a card in the feed), whose report gets to the main conversation in a Supervision message; on its own task it
// sets the criteria; another conversation's task stays theirs, and only the main conversation supervises.
func TestAgentSuperviseAndReport(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	f.setSessions("box", proto.Session{SessionID: "s1abcdef", MachineID: "box", Cwd: "/code/app", Agent: "claude", Title: "修登录页",
		Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now()})

	// Not supervised yet: a report reaches nobody, and says so without failing.
	if res := s.agentTool(ctx, "box", "s1abcdef", "report_to_supervisor", json.RawMessage(`{"kind":"question","text":"用哪个分支？"}`)); res.IsError ||
		!strings.Contains(res.Content[0].Text, "Nobody receives this") {
		t.Fatalf("unsupervised report: %+v", res)
	}

	if _, err := runJSON(t, s, "conv2", "agent_supervise", map[string]any{"machine": "box", "session_id": "s1abcdef"}); err == nil {
		t.Fatal("supervised from another conversation")
	}
	res, err := runJSON(t, s, "conv1", "agent_supervise", map[string]any{"machine": "box", "session_id": "s1abcdef",
		"done_when": []string{"PR 合并到 master"}, "expect_minutes": 30})
	if err != nil {
		t.Fatal(err)
	}
	todo := onlyTodo(s)
	if !strings.Contains(res, todo.ID) || todo.Title != "修登录页" || todo.Origin != "conv1" || len(todo.Agents) != 1 ||
		todo.Agents[0].SessionID != "s1abcdef" {
		t.Fatalf("task: %s\n%+v", res, todo)
	}
	if v := todo.Supervision; v == nil || v.Supervisor != "conv1" || len(v.DoneWhen) != 1 || v.ExpectMinutes != 30 {
		t.Fatalf("supervision: %+v", todo.Supervision)
	}
	if !strings.Contains(feedKinds(s, "conv1"), "task") {
		t.Fatalf("feed: %s", feedKinds(s, "conv1"))
	}

	// Again on its own task: the criteria change, no second todo.
	if res, err := runJSON(t, s, "conv1", "agent_supervise", map[string]any{"machine": "box", "session_id": "s1abcdef",
		"done_when": []string{"PR 合并到 master", "截图贴进 PR"}}); err != nil || !strings.Contains(res, "already works for your task") {
		t.Fatalf("again: %s %v", res, err)
	}
	if v := todoNow(s, todo.ID).Supervision; len(v.DoneWhen) != 2 || v.ExpectMinutes != 30 {
		t.Fatalf("updated: %+v", v)
	}
	if n := len(s.todosOf(ctx, "*")); n != 1 {
		t.Fatalf("%d todos", n)
	}

	// Its report goes to the main conversation as a Supervision message.
	args := `{"kind":"question","text":"两种走法：A 先灰度，B 直接全量。选哪个？","evidence":["https://github.com/o/r/pull/901"],"step":2,"steps":5}`
	if res := s.agentTool(ctx, "box", "s1abcdef", "report_to_supervisor", json.RawMessage(args)); res.IsError ||
		!strings.Contains(res.Content[0].Text, "Sent to your supervisor") {
		t.Fatalf("report: %+v", res)
	}
	waitFor(t, "the message", func() bool { return len(f.notices()) == 1 })
	n := f.notices()[0]
	for _, want := range []string{"📋 督办", "任务「修登录页」", "Agent 主动向你汇报：要你拍板（第 2/5 步）", "A 先灰度，B 直接全量",
		"- https://github.com/o/r/pull/901", "验收标准用 todo_get 取原文", "signal=report"} {
		if !strings.Contains(n, want) {
			t.Errorf("message lacks %q:\n%s", want, n)
		}
	}

	// A bad kind or an empty text is refused; too many reports in the window are too.
	for _, bad := range []string{`{"kind":"chat","text":"x"}`, `{"kind":"progress","text":"  "}`} {
		if res := s.agentTool(ctx, "box", "s1abcdef", "report_to_supervisor", json.RawMessage(bad)); !res.IsError {
			t.Fatalf("%s accepted", bad)
		}
	}
	for i := 1; i < reportLimit; i++ {
		if res := s.agentTool(ctx, "box", "s1abcdef", "report_to_supervisor", json.RawMessage(`{"kind":"progress","text":"在跑测试"}`)); res.IsError {
			t.Fatalf("report %d: %+v", i, res)
		}
	}
	if res := s.agentTool(ctx, "box", "s1abcdef", "report_to_supervisor", json.RawMessage(`{"kind":"progress","text":"在跑测试"}`)); !res.IsError {
		t.Fatal("the limit let one more through")
	} else if res.ErrorKind != proto.ToolErrorRateLimited || res.RetryAfter <= 0 || res.RetryAfter > int(reportWindow.Seconds()) {
		t.Fatalf("missing retry metadata: %+v", res)
	}

	// Another conversation's task stays that conversation's.
	other, err := s.createTodo(ctx, "别人的", "x", "conv2", "")
	if err != nil {
		t.Fatal(err)
	}
	f.setSessions("box", proto.Session{SessionID: "s2abcdef", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusIdle})
	if err := s.linkTodoAgent(ctx, other.ID, "box", "s2abcdef", "别人的", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	if _, err := runJSON(t, s, "conv1", "agent_supervise", map[string]any{"machine": "box", "session_id": "s2abcdef"}); err == nil ||
		!strings.Contains(err.Error(), "another conversation") {
		t.Fatalf("took another conversation's task: %v", err)
	}
}

func TestReportRateRoundsUpUntilTheFirstReportExpires(t *testing.T) {
	var rate reportRate
	start := time.Unix(100, 0)
	for index := range reportLimit {
		if !rate.allow("computer", "session", start.Add(time.Duration(index)*time.Second)) {
			t.Fatalf("report %d was refused", index)
		}
	}
	expires := start.Add(reportWindow)
	var limited reportRateLimitError
	err := rate.record("computer", "session", expires.Add(-time.Millisecond))
	if !errors.As(err, &limited) || limited.retryAfter != 1 {
		t.Fatalf("expected a one-second retry, got %v", err)
	}
	if !rate.allow("computer", "session", expires) {
		t.Fatal("a rejected attempt extended the window")
	}
}

// A newer report replaces only a waiting one of its own kind: a progress report does not push a question out.
func TestReportSignalIDs(t *testing.T) {
	q := superviseSignal{Todo: "todo_1", Kind: sigReport, Report: upReportQuestion}
	p := superviseSignal{Todo: "todo_1", Kind: sigReport, Report: upReportProgress}
	if q.id() == p.id() {
		t.Fatal("a progress report replaces a question")
	}
	if !q.urgent() || p.urgent() {
		t.Fatal("urgency")
	}
	if (superviseSignal{Todo: "todo_1", Kind: sigIdle}).id() != "todo_1|idle" {
		t.Fatal("other signals' ids changed")
	}
}

// Two questions before the Supervision message goes are both in it, with both reports' evidence; a progress report beside
// them is its own entry.
func TestReportsOfAKindAreJoined(t *testing.T) {
	a := superviseSignal{Todo: "todo_1", Kind: sigReport, Report: upReportQuestion, Key: "1", Detail: "用哪个分支？", Evidence: []string{"pr/1"},
		Step: 2, Steps: 5}
	b := superviseSignal{Todo: "todo_1", Kind: sigReport, Report: upReportQuestion, Key: "2", Detail: "要不要先停写？", Evidence: []string{"pr/1", "log"}}
	g := joinReports(a, b)
	if !strings.Contains(g.Detail, "用哪个分支？") || !strings.Contains(g.Detail, "要不要先停写？") || len(g.Evidence) != 2 || g.Step != 2 || g.Key != "2" {
		t.Fatalf("joined: %+v", g)
	}
	merged := mergeSignals([]superviseSignal{a}, []superviseSignal{b, {Todo: "todo_1", Kind: sigReport, Report: upReportProgress, Key: "3", Detail: "跑测试"}})
	if len(merged) != 2 || !strings.Contains(merged[0].Detail, "用哪个分支？") || !strings.Contains(merged[0].Detail, "要不要先停写？") {
		t.Fatalf("merged: %+v", merged)
	}
}

// A report is the task's progress (step, kind, a line of its text) on the ledger the apps get, without touching what
// the ledger's review is keyed on; a ledger write afterwards keeps it.
func TestReportIsTheTasksProgress(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "迁移数据库", "x", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, todo.ID, "conv1", []string{"迁移完成"}, 0)
	if err := s.linkTodoAgent(ctx, todo.ID, "box", "s1abcdef", "迁移数据库", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	before := todoNow(s, todo.ID).Supervision.UpdatedAt
	res := s.agentTool(ctx, "box", "s1abcdef", "report_to_supervisor", json.RawMessage(`{"kind":"progress","text":"在跑迁移脚本\n第二行","step":3,"steps":5}`))
	if res.IsError {
		t.Fatalf("report: %+v", res)
	}
	v := todoNow(s, todo.ID).Supervision
	if p := v.Progress; p == nil || p.Kind != "progress" || p.Step != 3 || p.Steps != 5 || p.Text != "在跑迁移脚本 第二行" || p.At.IsZero() {
		t.Fatalf("progress: %+v", v.Progress)
	}
	if !v.UpdatedAt.Equal(before) {
		t.Fatal("the report moved the ledger's updated_at (the review key)")
	}
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.ExpectMinutes = 40; return true }); err != nil {
		t.Fatal(err)
	}
	if v := todoNow(s, todo.ID).Supervision; v.Progress == nil || v.Progress.Step != 3 || v.ExpectMinutes != 40 {
		t.Fatalf("after a ledger write: %+v", v)
	}
	raw, _ := json.Marshal(formatTodo(todoNow(s, todo.ID)))
	if !strings.Contains(string(raw), `"progress":{"kind":"progress","step":3,"steps":5`) {
		t.Fatalf("the apps do not get it: %s", raw)
	}
	// Progress stays off the conversation's stream; a question goes in it.
	if strings.Contains(feedKinds(s, "conv1"), "report") {
		t.Fatalf("a progress report is in the feed: %s", feedKinds(s, "conv1"))
	}
	if res := s.agentTool(ctx, "box", "s1abcdef", "report_to_supervisor", json.RawMessage(`{"kind":"question","text":"要不要先停写？"}`)); res.IsError {
		t.Fatalf("question: %+v", res)
	}
	if !strings.Contains(feedKinds(s, "conv1"), "report") {
		t.Fatalf("the question is not in the feed: %s", feedKinds(s, "conv1"))
	}
	if p := todoNow(s, todo.ID).Supervision.Progress; p.Kind != "question" || p.Step != 0 {
		t.Fatalf("progress after the question: %+v", p)
	}
}

// Redirecting the agent of this conversation's task shows in its feed as a line to the task, marked as cutting in.
func TestInterruptOfATaskIsInTheFeed(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "修登录页", "x", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	f.setSessions("box", proto.Session{SessionID: "s1abcdef", MachineID: "box", Cwd: "/code/app", Agent: "claude",
		Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now()})
	if err := s.linkTodoAgent(ctx, todo.ID, "box", "s1abcdef", "修登录页", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	if _, err := runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": "s1abcdef", "then": "先修测试"}); err != nil {
		t.Fatal(err)
	}
	items, _, err := s.feed(ctx, "conv1", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var routed string
	for _, it := range items {
		if it.Kind == feedRouted {
			routed = string(it.Body)
		}
	}
	if routed != `{"from":"assistant","interrupted":true,"machine_id":"box","session_id":"s1abcdef","text":"先修测试"}` {
		t.Fatalf("routed: %q (%s)", routed, feedKinds(s, "conv1"))
	}
	// Stopping without a new instruction adds nothing.
	n := len(items)
	if _, err := runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": "s1abcdef"}); err != nil {
		t.Fatal(err)
	}
	if items, _, _ := s.feed(ctx, "conv1", time.Time{}); len(items) != n {
		t.Fatalf("a bare stop added to the feed: %s", feedKinds(s, "conv1"))
	}
}

// agent_interrupt says "Stopped" only once the turn has ended (#8097): a node that only asked the agent to stop
// (no settled) is looked at again; an agent that stops reading as working counts, one still working is reported as
// not stopped yet, with the new instruction queued behind its turn. A send the runtime only queued says so.
func TestAgentInterruptReportsOnlyAnEndedTurnAsStopped(t *testing.T) {
	wait, every := interruptSettleWait, interruptSettleEvery
	interruptSettleWait, interruptSettleEvery = 200*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { interruptSettleWait, interruptSettleEvery = wait, every })
	s, f := newQuietService(t)
	working := proto.Session{SessionID: "s1abcdef", MachineID: "box", Cwd: "/code/app", Agent: "pi",
		Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now()}
	f.setSessions("box", working)
	queued := false
	f.answerNode("session.interrupt", func(string, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil })
	f.answerNode(DeviceSessionSend, func(string, json.RawMessage) (any, error) { return map[string]any{"ok": true, "queued": queued}, nil })

	// Still working after the wait: not reported as stopped.
	res, err := runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": "s1abcdef"})
	if err != nil || strings.Contains(res, "Stopped") || !strings.Contains(res, "has not ended yet") {
		t.Fatalf("still working: %s %v", res, err)
	}
	queued = true
	res, err = runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": "s1abcdef", "then": "先修测试"})
	if err != nil || strings.Contains(res, "Stopped") || !strings.Contains(res, "queued") {
		t.Fatalf("still working, then: %s %v", res, err)
	}

	// The agent stops reading as working once asked: stopped; the instruction delivered.
	queued = false
	f.answerNode("session.interrupt", func(string, json.RawMessage) (any, error) {
		idle := working
		idle.Status, idle.State = proto.StatusIdle, proto.StateIdle
		go f.setSessions("box", idle) // after the call, as the node's list catches up
		return map[string]any{"ok": true}, nil
	})
	res, err = runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": "s1abcdef", "then": "先修测试"})
	if err != nil || !strings.HasPrefix(res, "Stopped") || !strings.Contains(res, "sent the new instruction") {
		t.Fatalf("stopped: %s %v", res, err)
	}

	// The runtime saw the turn end (settled), but the instruction still only queued: said so.
	f.setSessions("box", working)
	queued = true
	f.answerNode("session.interrupt", func(string, json.RawMessage) (any, error) { return map[string]any{"ok": true, "settled": true}, nil })
	res, err = runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": "s1abcdef", "then": "先修测试"})
	if err != nil || !strings.HasPrefix(res, "Stopped") || !strings.Contains(res, "queued") {
		t.Fatalf("settled, queued: %s %v", res, err)
	}

	// The turn ended while the phone was asked, and only background work keeps the Agent Working: the node says so
	// (#10828). Nothing was interrupted, so it is not said to have been stopped (#10860); the instruction still goes out.
	turnOver := func(string, json.RawMessage) (any, error) {
		return nil, &rpc.Error{Code: proto.CodeTurnOverBackground, Message: "the turn had already ended"}
	}
	queued = false
	f.answerNode("session.interrupt", turnOver)
	res, err = runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": "s1abcdef"})
	if err != nil || strings.Contains(res, "Stopped") || !strings.Contains(res, "nothing was interrupted") ||
		!strings.Contains(res, "background work is still running") || !strings.Contains(res, "Do not tell the user it stopped") {
		t.Fatalf("turn over with background work: %s %v", res, err)
	}
	res, err = runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": "s1abcdef", "then": "先修测试"})
	if err != nil || strings.Contains(res, "Stopped") || !strings.Contains(res, "nothing was interrupted") || !strings.Contains(res, "The new instruction was sent") {
		t.Fatalf("turn over with background work, then: %s %v", res, err)
	}
	queued = true
	res, err = runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": "s1abcdef", "then": "先修测试"})
	if err != nil || strings.Contains(res, "Stopped") || !strings.Contains(res, "The new instruction is queued") {
		t.Fatalf("turn over with background work, then queued: %s %v", res, err)
	}

	// A stop the runtime could not make happen is an error, not "Stopped".
	f.answerNode("session.interrupt", func(string, json.RawMessage) (any, error) {
		return nil, errors.New("pi 的这一轮在 10 秒内没有停下来")
	})
	if res, err := runJSON(t, s, "conv1", "agent_interrupt", map[string]any{"machine": "box", "session_id": "s1abcdef"}); err == nil {
		t.Fatalf("a failed stop reported: %s", res)
	}
}

// agent_send to an agent whose runtime only queued the message behind its turn says it is queued, not sent (#8097).
func TestAgentSendSaysQueued(t *testing.T) {
	s, f := newQuietService(t)
	f.setSessions("box", proto.Session{SessionID: "s1abcdef", MachineID: "box", Cwd: "/code/app", Agent: "pi",
		Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now()})
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Title: "Lead"}) // the caller relay_from names (#25790)
	var sent map[string]any
	f.answerNode(DeviceSessionSend, func(_ string, p json.RawMessage) (any, error) {
		return map[string]any{"ok": true, "queued": true}, json.Unmarshal(p, &sent)
	})
	res, err := runJSON(t, s, "conv1", "agent_send", map[string]any{"machine": "box", "session_id": "s1abcdef", "text": "看一下 CI"})
	if err != nil || !strings.HasPrefix(res, "Queued for") || sent["relay_from"] != "Lead" {
		t.Fatalf("queued: %s %v %v", res, err, sent)
	}
}

func TestAgentSendMessageAlias(t *testing.T) {
	for _, tc := range []struct {
		name string
		text any
		msg  any
		want string
	}{
		{name: "message only", msg: "  from alias  ", want: "  from alias  "},
		{name: "blank text", text: "  ", msg: "from alias", want: "from alias"},
		{name: "text wins", text: "from text", msg: "from alias", want: "from text"},
		{name: "text with unused non-string alias", text: "from text", msg: 42, want: "from text"},
		{name: "both blank", text: "", msg: " "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newQuietService(t)
			f.setSessions("box", proto.Session{SessionID: "s1abcdef", MachineID: "box", Cwd: "/code/app",
				Agent: "pi", Status: proto.StatusIdle, UpdatedAt: time.Now()})
			args := map[string]any{"machine": "box", "session_id": "s1abcdef", "message": tc.msg}
			if tc.text != nil {
				args["text"] = tc.text
			}
			_, err := runJSON(t, s, "conv1", "agent_send", args)
			if tc.want == "" {
				if err == nil || err.Error() != "text is empty" || len(f.agentSent) != 0 {
					t.Fatalf("empty message: error = %v, sends = %v", err, f.agentSent)
				}
				return
			}
			if err != nil || len(f.agentSent) != 1 || agentWords(f.agentSent[0]) != tc.want {
				t.Fatalf("send error = %v, sends = %v; want text %q", err, f.agentSent, tc.want)
			}
		})
	}
}

func TestReportToSupervisorRejectedCallsDoNotBurnQuotaAndRateLimitIsStructured(t *testing.T) {
	ctx := t.Context()

	service, _, todo := newSupervisedService(t)
	holdDigest(service)
	worker := todo.Agents[0]
	report := func(raw string) proto.ToolResult {
		return service.agentTool(ctx, worker.MachineID, worker.SessionID, "report_to_supervisor", json.RawMessage(raw))
	}
	supervisetest.ReportQuota(t, report)
}

type interruptTestHub struct {
	mu           sync.Mutex
	devices      []Device
	sessions     map[string][]proto.Session
	cards        chan proto.Interaction
	seenCard     map[string]bool
	interrupts   int
	sends        int
	interruptRes map[string]any
}

func newInterruptTestHub() *interruptTestHub {
	return &interruptTestHub{
		devices: []Device{
			{ID: "server", Name: "Server", Online: true, Reachable: true},
			{ID: "box", Name: "Box", Online: true, Reachable: true},
		},
		sessions: map[string][]proto.Session{
			"server": {{
				MachineID: "server", SessionID: "health-conv", Assistant: true,
				Space: SpaceHealth, Status: proto.StatusIdle,
			}},
		},
		cards:        make(chan proto.Interaction, 16),
		seenCard:     map[string]bool{},
		interruptRes: map[string]any{"ok": true, "settled": true},
	}
}

func (*interruptTestHub) Hello(context.Context) (Hello, error) {
	return Hello{Owner: "owner", Locale: "en", Assistant: Placement{MachineID: "server"}}, nil
}

func (h *interruptTestHub) DeviceCall(_ context.Context, call DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch call.Method {
	case DeviceDevicesList:
		return json.Marshal(map[string]any{"devices": h.devices, "complete": true})
	case DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": h.sessions[call.Device]})
	case DeviceSessionGet:
		var args struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &args)
		for _, s := range h.sessions[call.Device] {
			if s.SessionID == args.SessionID {
				return json.Marshal(map[string]any{"session": s, "ok": true})
			}
		}
		return json.RawMessage(`{"ok":false}`), nil
	case "session.interrupt":
		h.interrupts++
		return json.Marshal(h.interruptRes)
	case DeviceSessionSend:
		h.sends++
		return json.Marshal(map[string]any{"ok": true})
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (*interruptTestHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*interruptTestHub) AppCall(context.Context, AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*interruptTestHub) NotifyRequest(context.Context, NotifyRequest) (NotifyResult, error) {
	return NotifyResult{}, nil
}
func (*interruptTestHub) Broadcast(context.Context, Broadcast)                     {}
func (*interruptTestHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}

func (h *interruptTestHub) recordCard(ix proto.Interaction) {
	if ix.ID == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seenCard[ix.ID] {
		return
	}
	h.seenCard[ix.ID] = true
	h.cards <- ix
}

func (h *interruptTestHub) Tell(event string, payload any) error {
	if event == assistantwire.EventFleetInteraction {
		if fi, ok := payload.(assistantwire.FleetInteraction); ok {
			h.recordCard(fi.Interaction)
		}
	}
	return nil
}

func (h *interruptTestHub) Snapshot(_ context.Context, snap Snapshot) (SnapshotResult, error) {
	for _, ix := range snap.Interactions {
		h.recordCard(ix)
	}
	return SnapshotResult{}, nil
}

func (h *interruptTestHub) setTarget(sessions ...proto.Session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sessions["box"] = sessions
}

func (h *interruptTestHub) counts() (interrupts, sends int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.interrupts, h.sends
}

func toolResultText(res proto.ToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}

// runInterruptWithPhoneWait starts agent_interrupt from a health-space conversation (so a phone confirmation card
// opens), invokes whileWaiting once the card is live, approves the card, and returns the tool result and text.
func runInterruptWithPhoneWait(t *testing.T, svc *Service, h *interruptTestHub, args map[string]any, whileWaiting func()) (proto.ToolResult, string) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- svc.Tool(t.Context(), ToolCall{
			MachineID: "server", SessionID: "health-conv", Name: "agent_interrupt", Arguments: raw,
		})
	}()
	var card proto.Interaction
	select {
	case card = <-h.cards:
	case res := <-done:
		t.Fatalf("agent_interrupt returned before phone confirmation card: isError=%v text=%q", res.IsError, toolResultText(res))
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for phone confirmation card")
	}
	if whileWaiting != nil {
		whileWaiting()
	}
	if _, err := svc.Action(t.Context(), Action{
		Op: "answer", InteractionID: card.ID, Answer: json.RawMessage(`{"allow":true}`),
	}); err != nil {
		t.Fatalf("answer card: %v", err)
	}
	select {
	case res := <-done:
		return res, toolResultText(res)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for agent_interrupt result")
		return proto.ToolResult{}, ""
	}
}

func TestAgentInterruptRechecksStatusAfterPhoneConfirmation(t *testing.T) {
	working := proto.Session{
		MachineID: "box", SessionID: "s1abcdef", Cwd: "/code/app", Agent: "claude",
		Space: SpaceHealth, Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now(),
	}

	t.Run("turn finishes while confirming skips session.interrupt", func(t *testing.T) {
		h := newInterruptTestHub()
		h.setTarget(working)
		svc := New(Options{Hub: h, Logf: t.Logf})

		res, text := runInterruptWithPhoneWait(t, svc, h, map[string]any{"machine": "box", "session_id": "s1abcdef"}, func() {
			idle := working
			idle.Status, idle.State = proto.StatusIdle, proto.StateIdle
			h.setTarget(idle)
		})
		if res.IsError {
			t.Fatalf("unexpected error: %s", text)
		}
		if !strings.Contains(text, "was not working: nothing to stop") {
			t.Fatalf("result = %q, want was not working", text)
		}
		if ints, _ := h.counts(); ints != 0 {
			t.Fatalf("session.interrupt called %d times on idle agent, want 0", ints)
		}
	})

	t.Run("turn finishes with background work while confirming reports turn over without interrupt", func(t *testing.T) {
		h := newInterruptTestHub()
		h.setTarget(working)
		svc := New(Options{Hub: h, Logf: t.Logf})

		res, text := runInterruptWithPhoneWait(t, svc, h, map[string]any{"machine": "box", "session_id": "s1abcdef"}, func() {
			bg := working
			bg.Status, bg.State = proto.StatusIdle, proto.StateWorking
			bg.Background = []proto.BackgroundTask{{ID: "b1"}}
			h.setTarget(bg)
		})
		if res.IsError {
			t.Fatalf("unexpected error: %s", text)
		}
		if !strings.Contains(text, "had already ended its turn") || !strings.Contains(text, "background work is still running") {
			t.Fatalf("result = %q, want background work notice", text)
		}
		if ints, _ := h.counts(); ints != 0 {
			t.Fatalf("session.interrupt called %d times, want 0", ints)
		}
	})

	t.Run("agent stops while confirming errors without interrupt or send", func(t *testing.T) {
		h := newInterruptTestHub()
		h.setTarget(working)
		svc := New(Options{Hub: h, Logf: t.Logf})

		res, text := runInterruptWithPhoneWait(t, svc, h, map[string]any{"machine": "box", "session_id": "s1abcdef", "then": "keep going"}, func() {
			stopped := working
			stopped.Status, stopped.State = proto.StatusOffline, proto.StateIdle
			h.setTarget(stopped)
		})
		if !res.IsError || !strings.Contains(text, "stopped while the user was asked") {
			t.Fatalf("result = %+v (%q), want stopped-while-asked error", res, text)
		}
		if ints, sends := h.counts(); ints != 0 || sends != 0 {
			t.Fatalf("interrupts=%d sends=%d, want 0/0", ints, sends)
		}
	})

	t.Run("agent disappears while confirming errors without interrupt or send", func(t *testing.T) {
		h := newInterruptTestHub()
		h.setTarget(working)
		svc := New(Options{Hub: h, Logf: t.Logf})

		res, text := runInterruptWithPhoneWait(t, svc, h, map[string]any{"machine": "box", "session_id": "s1abcdef", "then": "keep going"}, func() {
			h.setTarget()
		})
		if !res.IsError || !strings.Contains(text, "no longer listed") {
			t.Fatalf("result = %+v (%q), want no-longer-listed error", res, text)
		}
		if ints, sends := h.counts(); ints != 0 || sends != 0 {
			t.Fatalf("interrupts=%d sends=%d, want 0/0", ints, sends)
		}
	})

	t.Run("unknown status after confirmation still calls session.interrupt", func(t *testing.T) {
		h := newInterruptTestHub()
		h.setTarget(working)
		svc := New(Options{Hub: h, Logf: t.Logf})

		res, text := runInterruptWithPhoneWait(t, svc, h, map[string]any{"machine": "box", "session_id": "s1abcdef"}, func() {
			unk := working
			unk.Status = proto.StatusUnknown
			h.setTarget(unk)
		})
		if res.IsError || !strings.Contains(text, "Stopped") {
			t.Fatalf("result = %+v (%q), want Stopped", res, text)
		}
		if ints, _ := h.counts(); ints != 1 {
			t.Fatalf("session.interrupt called %d times, want 1", ints)
		}
	})

	t.Run("node not_running response reports was not working instead of Stopped", func(t *testing.T) {
		for _, tc := range []struct {
			name, then, want string
			wantSends        int
		}{
			{"plain stop", "", "was not working: nothing to stop", 0},
			{"with then", "continue", "was not working: sent the new instruction", 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newInterruptTestHub()
				h.setTarget(working)
				h.interruptRes = map[string]any{"ok": true, "settled": true, "not_running": true}
				svc := New(Options{Hub: h, Logf: t.Logf})

				args := map[string]any{"machine": "box", "session_id": "s1abcdef"}
				if tc.then != "" {
					args["then"] = tc.then
				}
				res, text := runInterruptWithPhoneWait(t, svc, h, args, nil)
				if res.IsError || strings.Contains(text, "Stopped") || !strings.Contains(text, tc.want) {
					t.Fatalf("result = %+v (%q), want %q", res, text, tc.want)
				}
				if ints, sends := h.counts(); ints != 1 || sends != tc.wantSends {
					t.Fatalf("interrupts=%d sends=%d, want 1/%d", ints, sends, tc.wantSends)
				}
			})
		}
	})
}
