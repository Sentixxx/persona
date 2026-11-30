package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestInboxAssociationRegisteredLinkPrecedesWaitingLink(t *testing.T) {
	const source = "https://forge.example.org/team/app/merge_requests/17"
	idx := newInboxForwardTodoIndex()
	idx.add(Todo{ID: "registered"}, []repository.TaskRepository{
		{Links: []repository.TaskLink{{CanonicalURL: source, Kind: "merge_request"}}},
	})
	now := time.Now()
	idx.add(Todo{ID: "waiting", Phase: assistantwire.TaskPhaseWaiting, runtimeAt: now.Add(-time.Minute),
		WaitState: &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal,
			Target: assistantwire.TaskWaitTarget{Ref: source}}}, nil)
	it := InboxItem{Connector: &InboxConnector{URL: source + "#note-1"}, UpdatedAt: now}
	if m, ok := idx.match(&it); !ok || m.todo.ID != "registered" {
		t.Fatalf("registered object should win over the same waiting object: %+v, %v", m, ok)
	}
	it.Connector, it.Preview = nil, source
	if m, ok := idx.match(&it); ok {
		t.Fatalf("quoted non-forge link gained routing authority: %+v", m)
	}
}

func TestInboxAssociationWaitLinkWakesAgent(t *testing.T) {
	for _, tc := range []struct {
		name, source, event, mode string
	}{
		{"terminal", "https://github.com/example/app/pull/42", "#issuecomment-17", "terminal"},
		{"terminal or review", "https://github.com/example/app/pull/42", "#issuecomment-18", "terminal_or_review"},
		{"external runtime wait", "https://forge.example.org/team/app/merge_requests/42", "#note-17", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newQuietService(t)
			ctx := t.Context()
			in := newFakeInbox()
			f.inbox, in.svc = in, s
			if err := s.inboxReady(ctx); err != nil {
				t.Fatal(err)
			}
			turnInboxTodoForwardOn(t, s)
			todo := agentTask(t, s, f)
			now := time.Now().UTC()
			s.todos.mu.Lock()
			row := s.todos.todos[todo.ID]
			if tc.mode == "" {
				row.Phase, row.runtimeAt = assistantwire.TaskPhaseWaiting, now.Add(-time.Minute)
				row.WaitState = &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal,
					Target: assistantwire.TaskWaitTarget{Ref: tc.source}, Reason: "Waiting for a change"}
			} else {
				row.Supervision = &Supervision{Supervisor: "conv1", State: reviewParked,
					Reviews: []TaskReview{{At: now.Add(-time.Minute), Verdict: reviewParked, Until: now.Add(time.Hour),
						WaitingOn: parkExternalEvent, Evidence: &ParkEvidence{Kind: parkExternalEvent, URL: tc.source, PREvent: tc.mode}}}}
			}
			s.todos.mu.Unlock()

			it := &InboxItem{ID: "test:comment", Kind: KindBot, Sender: "maintainer-bot", Last: "event-17",
				UpdatedAt: now, Connector: &InboxConnector{URL: tc.source + tc.event}}
			s.inbox.mu.Lock()
			s.inbox.items[it.ID] = it
			s.inbox.mu.Unlock()
			before := len(sentToAgent(f))
			s.forwardInboxToTodos(ctx)
			s.forwardInboxToTodos(ctx)
			if got := len(sentToAgent(f)) - before; got != 1 {
				t.Fatalf("worker got %d messages, want one", got)
			}
			if it.TodoForward == nil || it.TodoForward.TodoID != todo.ID || it.TodoForward.Status != TodoForwardSent {
				t.Fatalf("missing worker delivery receipt: %+v", it.TodoForward)
			}
		})
	}
}
