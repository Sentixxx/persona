package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/db"
)

func TestPRLifecycleRemovedPRIsNotPolledWhileDeliveryContinues(t *testing.T) {
	st := newPRLifecycleStore()
	s, _ := newQuietServiceOn(t, st)
	forge := &statusForge{status: TodoPRStatus{State: "open", HeadOID: "head-1", Conflicts: true}}
	s.deploy.forge = forge
	const (
		delivery = "https://github.com/o/r/pull/631"
		removed  = "https://github.com/o/r/pull/632"
	)
	todo, err := s.createPlainTodo(t.Context(), "removed stage PR", "", db.TodoEdit{})
	if err != nil {
		t.Fatal(err)
	}
	s.setTaskStage(t.Context(), todo.ID, "review", delivery)
	s.setTaskStage(t.Context(), todo.ID, "review", removed)
	st.setRepo(todo.ID, repository.TaskSet{Repositories: []repository.TaskRepository{{
		RepoID: "repo_1", Links: []repository.TaskLink{{Kind: "pull_request", CanonicalURL: delivery}},
	}}})
	st.setSeen(todo.ID, delivery, removed)
	s.sweepPRStatuses(t.Context(), time.Now().UTC())
	if forge.statusCalls != 1 {
		t.Fatalf("PR status calls = %d, want only the valid delivery PR", forge.statusCalls)
	}
}
