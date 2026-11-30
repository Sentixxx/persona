package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func runtimeWaitFixture(t *testing.T) (*Service, *fakeHub, Todo, proto.Session, time.Time) {
	t.Helper()
	s, f, task, worker, now := automaticFixture(t, "")
	s.todos.mu.Lock()
	s.todos.activeBySession = map[[2]string]string{{worker.MachineID, worker.SessionID}: task.ID}
	s.todos.todos[task.ID].Agents[0].LinkedAt = now.Add(-2 * time.Hour)
	s.todos.mu.Unlock()
	return s, f, task, worker, now
}

func TestRuntimeSupervisorHandoffWakesImmediately(t *testing.T) {
	for _, tc := range []struct{ name, ref, reason string }{
		{"handoff file", "/tmp/handoff.md", "等主管启动下一轮执行"}, // i18n-ignore: reproduces a localized Agent input.
		{"supervisor reference", "conv1", "The next worker needs to be started"},
		{"supervisor link", "https://example.org/persona/conv1", "The next worker needs to be started"},
		{"plain English", "/tmp/handoff.md", "The supervisor needs to start the next worker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, task, c, now := runtimeWaitFixture(t)
			c.Status, c.State = proto.StatusWorking, proto.StateWorking
			f.setSessions(c.MachineID, c)
			s.noReportHold = false
			s.signal(superviseSignal{Todo: task.ID, Kind: sigReport, Report: upReportBlocked,
				Key: "prior-blocker", At: now, NotBefore: now.Add(time.Minute)})
			raw, err := json.Marshal(map[string]any{
				"kind": "progress", "text": "The handoff is ready.", "phase": "waiting",
				"wait_state": assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal,
					Target: assistantwire.TaskWaitTarget{Ref: tc.ref}, Reason: tc.reason},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.reportToSupervisor(t.Context(), c.MachineID, c.SessionID, raw, now); err != nil {
				t.Fatal(err)
			}
			got := todoNow(s, task.ID)
			if got.WaitState != nil || got.Supervision.parking() != nil {
				t.Fatal("supervisor handoff was left in an external wait")
			}
			s.supervise.mu.Lock()
			g := s.supervise.pending[task.ID+"|"+sigReport+":"+upReportBlocked]
			s.supervise.mu.Unlock()
			if g.Report != upReportBlocked || !g.immediate() || !g.NotBefore.IsZero() || !strings.Contains(g.Detail, tc.reason) {
				t.Fatalf("no immediate actionable supervisor report: %+v", g)
			}
			to := s.routeTo(t.Context(), s.settings(t.Context()), g, func(string) bool { return true })
			if to != task.Supervision.Supervisor {
				t.Fatalf("report route = %q, want %q", to, task.Supervision.Supervisor)
			}
		})
	}
}

func TestRuntimeExternalWaitDeliversParkedDue(t *testing.T) {
	for _, tc := range []struct {
		name     string
		explicit time.Duration
		legacy   bool
	}{
		{name: "default"},
		{name: "explicit", explicit: 20 * time.Minute},
		{name: "already expired before restart", legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, task, c, now := runtimeWaitFixture(t)
			at := now
			if tc.legacy {
				at = now.Add(-3 * time.Hour)
			}
			wait := assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal,
				Target: assistantwire.TaskWaitTarget{Ref: "deploy-123"},
				Reason: "The supervisor said to wait for the deployment to finish"}
			deadline := at.Add(2 * time.Hour)
			if tc.explicit != 0 {
				deadline = at.Add(tc.explicit)
				wait.Until = deadline
			}
			if tc.legacy {
				s.todos.mu.Lock()
				row := s.todos.todos[task.ID]
				row.Phase, row.WaitState, row.runtimeAt = assistantwire.TaskPhaseWaiting, &wait, at
				s.todos.mu.Unlock()
			} else {
				c.UpdatedAt = now.Add(time.Minute)
				f.setSessions(c.MachineID, c)
				raw, err := json.Marshal(map[string]any{"kind": "progress", "text": "A deployment is running.", "wait_state": wait})
				if err != nil {
					t.Fatal(err)
				}
				for _, reportAt := range []time.Time{at, at.Add(time.Minute)} {
					if _, err := s.reportToSupervisor(t.Context(), c.MachineID, c.SessionID, raw, reportAt); err != nil {
						t.Fatal(err)
					}
					got := todoNow(s, task.ID)
					if got.WaitState == nil || !got.WaitState.Until.Equal(deadline) {
						t.Fatalf("runtime deadline should be %v after report at %v, got %+v", deadline, reportAt, got.WaitState)
					}
				}
			}
			current, _ := s.backfillCloseout(t.Context(), todoNow(s, task.ID), machineSessions{"box": {list: []proto.Session{c}}}, now.Add(2*time.Minute))
			p := current.Supervision.parking()
			if p == nil || !p.Until.Equal(deadline) {
				t.Fatalf("unobserved wait did not enter deadline supervision: %+v", p)
			}
			if g := watchSignals(current, nil, deadline.Add(-time.Nanosecond)); len(g) != 0 {
				t.Fatalf("early wake: %+v", g)
			}
			due := watchSignals(current, nil, deadline)
			if len(due) != 1 || due[0].Kind != sigParkedDue {
				t.Fatalf("missing parked_due at deadline: %+v", due)
			}
			entry, ok := s.digestEntry(t.Context(), due[0], "")
			if !ok || entry.Parked == nil || entry.Parked.Reason != wait.Reason {
				t.Fatalf("parked_due lost the reported wait: %+v, ok=%v", entry, ok)
			}
			s.parkedDueTold(t.Context(), due)
			if g := watchSignals(todoNow(s, task.ID), nil, deadline); len(g) != 0 {
				t.Fatalf("already delivered reminder was raised again immediately: %+v", g)
			}
		})
	}
}

func TestStoppedReportedBlockReachesDirectionSupervisor(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wait      *assistantwire.TaskWaitState
		delay     time.Duration
		immediate bool
	}{
		{"no target", nil, time.Hour, true},
		{"unsupported check and lock", &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal,
			Target: assistantwire.TaskWaitTarget{Ref: "https://checks.example.org/runs/421?state=pending"},
			Reason: "Wait for the check and shared deployment lock to clear"}, time.Hour, true},
		{"file lock", &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal,
			Target: assistantwire.TaskWaitTarget{Ref: "file:///tmp/release.lock"},
			Reason: "Wait for the shared deployment lock"}, time.Hour, true},
		{"opaque work item", &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal,
			Target: assistantwire.TaskWaitTarget{Ref: "release-42"}, Reason: "Wait for the release"},
			time.Hour, true},
		{"explicit deadline", &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDate,
			Reason: "Recheck after the release window"}, 90 * time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, task, c, at := runtimeWaitFixture(t)
			ctx := t.Context()
			s.noReportHold = false
			f.setSessions("server", proto.Session{MachineID: "server", SessionID: "direction1",
				Assistant: true, State: proto.StateIdle, Status: proto.StatusIdle})
			s.todos.mu.Lock()
			s.todos.todos[task.ID].Supervision.Supervisor = "direction1"
			s.todos.mu.Unlock()

			deadline := at.Add(tc.delay)
			wait := tc.wait
			if wait != nil && !tc.immediate {
				copy := *wait
				copy.Until = deadline
				wait = &copy
			}
			c.State, c.Status = proto.StateWorking, proto.StatusWorking
			f.setSessions(c.MachineID, c)
			raw, err := json.Marshal(map[string]any{"kind": "blocked", "phase": "waiting",
				"text": "Waiting for external work", "wait_state": wait})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.reportToSupervisor(ctx, c.MachineID, c.SessionID, raw, at); err != nil {
				t.Fatal(err)
			}
			s.supervise.mu.Lock()
			report := s.supervise.pending[task.ID+"|"+sigReport+":"+upReportBlocked]
			s.supervise.mu.Unlock()
			if report.Report != upReportBlocked || report.NotBefore.IsZero() != tc.immediate {
				t.Fatalf("blocked report was not queued with the expected hold: %+v", report)
			}
			if to := s.routeTo(ctx, s.settings(ctx), report, func(string) bool { return true }); to != "direction1" {
				t.Fatalf("report routed to %q", to)
			}

			c.State, c.Status, c.UpdatedAt = proto.StateIdle, proto.StatusDone, at.Add(time.Minute)
			f.setSessions(c.MachineID, c)
			cur := todoNow(s, task.ID)
			if tc.immediate && s.parkCloseout(ctx, cur, c, c.UpdatedAt) {
				t.Fatal("an unobserved blocker entered automatic parking")
			}
			if tc.immediate && wait == nil && cur.Phase == assistantwire.TaskPhaseWaiting {
				t.Fatal("a missing target left the task waiting")
			}
			reason := "Waiting for external work"
			if wait != nil {
				reason = wait.Reason
			}
			if health, _ := taskHealth(cur, []proto.Session{c}, at.In(time.FixedZone("local", 8*3600))); !strings.Contains(health, reason) ||
				!strings.Contains(health, at.Add(8*time.Hour).Format("15:04")) {
				t.Fatalf("snapshot lost the blocker or start time: %q", health)
			}
			if early := watchSignals(cur, []proto.Session{c}, deadline.Add(-time.Nanosecond)); len(early) != 0 {
				t.Fatalf("premature recheck: %+v", early)
			}
			got := watchSignals(cur, []proto.Session{c}, deadline)
			if len(got) != 1 || got[0].Kind != sigStalled || got[0].Detail != reason || !got[0].immediate() ||
				!supervisionSignalAllowed(supervisionModeOutcomes, got[0]) {
				t.Fatalf("missing actionable stalled signal: %+v", got)
			}
			if to := s.routeTo(ctx, s.settings(ctx), got[0], func(string) bool { return true }); to != "direction1" {
				t.Fatalf("stalled routed to %q", to)
			}
			if _, ok := s.digestEntry(ctx, got[0], ""); !ok {
				t.Fatal("current blocked deadline was discarded by the digest")
			}
			// A second sweep produces the same signal identity. A resumed turn invalidates it even if it was queued.
			repeat := watchSignals(cur, []proto.Session{c}, deadline.Add(time.Minute))
			if len(repeat) != 1 || repeat[0].Key != got[0].Key {
				t.Fatalf("unstable deadline signal: %+v", repeat)
			}
			s.taskRuntimeWorking(ctx, cur, deadline.Add(time.Minute))
			if _, ok := s.digestEntry(ctx, got[0], ""); ok {
				t.Fatal("the old block was still deliverable after work resumed")
			}
		})
	}
}
