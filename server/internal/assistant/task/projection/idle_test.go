package projection_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/archguard/domainrules"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDomainRules(t *testing.T) { domainrules.Check(t) }

func TestIdleOf(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	at := now.Add(-time.Hour)
	later := now.Add(time.Hour)
	closed := proto.Session{MachineID: "box", SessionID: "worker", Status: proto.StatusOffline, UpdatedAt: at}
	bound := func(n *proto.SessionTreeNode, c proto.Session) projection.Bound {
		return projection.Observe(n, c, true, time.Time{})
	}
	state := func(s proto.SessionTreeState, hibernated bool) *proto.SessionTreeNode {
		return &proto.SessionTreeNode{MachineID: "assistant", SessionID: "durable", RuntimeMachine: "box", ResumeHandle: "worker", State: s, Hibernated: hibernated, UpdatedAt: at}
	}
	stopped := closed
	stopped.Status = proto.StatusInterrupted
	working := closed
	working.Status = proto.StatusWorking
	working.PaneID = "pane"
	failed := closed
	failed.TurnError = "Model request failed"
	pending := closed
	pending.Queued = []string{"continue"}
	empty := projection.Bindings(nil, at)
	cases := []struct {
		name   string
		input  projection.BoundNodes
		online bool
		reason string
		since  time.Time
		idle   bool
	}{
		{"not started", empty, true, "not_started", at, true},
		{"someday wins", empty.WithLaunch(&later, "failed", at), true, "someday", at, false},
		{"failed launch", empty.WithLaunch(nil, "failed", at), true, "start_failed", at, true},
		{"queue before offline", projection.Bindings([]projection.Bound{bound(nil, closed)}, at).WithLaunch(nil, "", at), false, "queued", at, true},
		{"unreachable machine", projection.Bindings([]projection.Bound{bound(nil, working)}, at), false, "computer_offline", now, true},
		{"explicit stop", projection.Bindings([]projection.Bound{bound(nil, stopped)}, at), true, "stopped", at, true},
		{"closed session", projection.Bindings([]projection.Bound{bound(nil, closed)}, at), true, "stopped_since", at, true},
		{"finished node overrides stale live runtime", projection.Bindings([]projection.Bound{bound(state(proto.SessionTreeStateCompleted, false), working)}, at), true, "finished", at, true},
		{"stopped before finished", projection.Bindings([]projection.Bound{bound(state(proto.SessionTreeStateCompleted, false), closed), bound(nil, stopped)}, at), true, "stopped", at, true},
		{"finished before unlisted", projection.Bindings([]projection.Bound{projection.Observe(nil, closed, false, time.Time{}), bound(state(proto.SessionTreeStateCompleted, false), closed)}, at), true, "finished", at, true},
		{"offline before archived", projection.Bindings([]projection.Bound{bound(state(proto.SessionTreeStateArchived, true), closed)}, at), false, "computer_offline", now, true},
		{"archived node", projection.Bindings([]projection.Bound{bound(state(proto.SessionTreeStateArchived, true), working)}, at), true, "stopped", at, true},
		{"hibernated offline", projection.Bindings([]projection.Bound{bound(state(proto.SessionTreeStateActive, true), closed)}, at), false, "", time.Time{}, false},
		{"pending retry", projection.Bindings([]projection.Bound{bound(state(proto.SessionTreeStateRetrying, false), closed)}, at), false, "", time.Time{}, false},
		{"one alive", projection.Bindings([]projection.Bound{bound(nil, failed), bound(nil, working)}, at), true, "", time.Time{}, false},
		{"one hibernated", projection.Bindings([]projection.Bound{bound(nil, failed), bound(state(proto.SessionTreeStateActive, true), closed)}, at), false, "", time.Time{}, false},
		{"live binding vetoes stale launch failure", projection.Bindings([]projection.Bound{bound(nil, working)}, at).WithLaunch(nil, "failed", at), true, "", time.Time{}, false},
		{"pending input", projection.Bindings([]projection.Bound{bound(nil, pending)}, at), true, "", time.Time{}, false},
		{"terminal error", projection.Bindings([]projection.Bound{bound(state(proto.SessionTreeStateFailed, false), closed)}, at), true, "start_failed", at, true},
		{"model error", projection.Bindings([]projection.Bound{bound(nil, failed)}, at), true, "start_failed", at, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reason, since, idle := projection.IdleOf(tc.input, map[string]bool{"box": tc.online}, now)
			if reason != tc.reason || !since.Equal(tc.since) || idle != tc.idle {
				t.Fatalf("got %q %s %v, want %q %s %v", reason, since, idle, tc.reason, tc.since, tc.idle)
			}
		})
	}
}

func TestIdleStretchUsesCurrentRuntimeAndNotExplanation(t *testing.T) {
	at := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	node := &proto.SessionTreeNode{MachineID: "assistant", SessionID: "durable", RuntimeMachine: "box", ResumeHandle: "resumed"}
	c := proto.Session{MachineID: "old", SessionID: "old-handle", Status: proto.StatusOffline, UpdatedAt: at}
	stretch := func(c proto.Session) string {
		return projection.IdleStretch(projection.Bindings([]projection.Bound{projection.Observe(node, c, true, time.Time{})}, at))
	}
	first := stretch(c)
	node.State, node.UpdatedAt = proto.SessionTreeStateArchived, at.Add(time.Hour)
	if stretch(c) != first {
		t.Fatal("a tree-state edit started another signal stretch")
	}
	c.TurnError = "Model error"
	if stretch(c) != first || !strings.Contains(first, "box/resumed") {
		t.Fatalf("reason or historical handle changed the stretch: %s", first)
	}
	c.UpdatedAt = at.Add(time.Minute)
	if stretch(c) == first {
		t.Fatal("new work did not start another stretch")
	}
}

func TestTodoOrphanWireGolden(t *testing.T) {
	at := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	for _, reason := range []string{"error", "offline", "closed", "queued"} {
		body := struct {
			Orphaned *assistant.TodoOrphan `json:"orphaned,omitempty"`
		}{&assistant.TodoOrphan{Reason: reason, Since: at}}
		got, err := json.Marshal(body)
		want := `{"orphaned":{"reason":"` + reason + `","since":"2026-01-02T12:00:00Z"}}`
		if err != nil || string(got) != want {
			t.Fatalf("wire changed: %s, %v; want %s", got, err, want)
		}
	}
}

func TestDurableLaunchFailureDetail(t *testing.T) {
	node := &proto.SessionTreeNode{LastError: "Launch failed"}
	if got := projection.Failure(projection.Observe(node, proto.Session{}, false, time.Time{})); got != "Launch failed" {
		t.Fatal(got)
	}
}
