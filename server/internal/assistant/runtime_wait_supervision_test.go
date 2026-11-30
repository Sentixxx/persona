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
				raw, err := json.Marshal(map[string]any{"kind": "blocked", "text": "A deployment is running.", "wait_state": wait})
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
