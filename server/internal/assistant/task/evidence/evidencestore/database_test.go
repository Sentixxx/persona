package evidencestore_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/evidence/evidencestore"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }
func TestCriterionInboxReplayAndAcceptance(t *testing.T) {
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.UseTodoState(statestore.Machine{})
	evidencestore.Install()
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	const id = "criterion-proof-gate"
	const pr = "https://github.com/example/repo/pull/1"
	if err := d.CreateTodo(ctx, db.TodoRow{ID: id, Title: "Ship", CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	criteria := db.AlignTodoCriteria([]string{"ship"}, nil)
	criteria[0].State = "met"
	criteria[0].Evidence = "reviewed head a"
	criteria[0].At = &at
	criteria[0].Artifacts = []db.CriterionArtifact{{Kind: "pr", URL: pr, HeadOID: "a"}}
	ledger := db.TodoSupervisionRow{TodoID: id, Supervisor: "main", DoneWhen: []string{"ship"}, Criteria: criteria, UpdatedAt: at}
	// Acceptance of a brand-new ledger must use the same proof gate.
	fresh := ledger
	fresh.TodoID = "criterion-new-ledger"
	fresh.State = "accepted"
	if err := d.CreateTodo(ctx, db.TodoRow{ID: fresh.TodoID, Title: "New ledger", CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutTodoSupervision(ctx, fresh); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("new ledger bypassed proof: %v", err)
	}
	if err := d.PutTodoSupervision(ctx, ledger); err != nil {
		t.Fatal(err)
	}
	refuse := func(want string) {
		t.Helper()
		_, closed, err := d.ReviewDoneTodo(ctx, id, "Reviewed", true, at.Add(time.Minute))
		if err == nil || closed || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "ship") {
			t.Fatalf("acceptance should refuse %s proof: closed=%v err=%v", want, closed, err)
		}
	}
	refuse("missing")
	observe := func(state, head string, offset time.Duration) {
		t.Helper()
		observed := at.Add(offset)
		round := assistantwire.InboxRound{Sources: []assistantwire.InboxSource{{ID: "github", Things: []connectorwire.InboxThing{{URL: pr, ThreadState: state, PRHeadOID: connectorwire.GitCommitID(head), PRObservedAt: &observed}}}}}
		if err := evidencestore.Observe(ctx, d, round); err != nil {
			t.Fatal(err)
		}
	}
	observe("open", "a", time.Second)
	observe("open", "b", 2*time.Second)
	refuse("stale")
	// An old collection/restart replay cannot restore the original proof.
	observe("open", "a", time.Second)
	refuse("stale")
	// A->B->A is still stale, because the provider version changed after proof.
	observe("open", "a", 3*time.Second)
	refuse("stale")
	observe("merged", "b", 4*time.Second)
	// Restart the store and replay a newer nonmerged event: merged remains terminal.
	d.Close()
	d, err = db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.UseTodoState(statestore.Machine{})
	observe("open", "c", 5*time.Second)
	facts, err := d.CriterionObservations(ctx, []string{id})
	if err != nil || len(facts) != 1 || facts[0].State != "merged" {
		t.Fatalf("merge regressed after restart: %+v %v", facts, err)
	}
	_, closed, err := d.ReviewDoneTodo(ctx, id, "Reviewed", true, at.Add(time.Minute))
	if err != nil || !closed {
		t.Fatalf("terminal proof refused: %v %v", closed, err)
	}
}
