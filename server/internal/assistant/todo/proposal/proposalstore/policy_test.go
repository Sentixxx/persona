package proposalstore_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/todo/proposal/proposalstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func input() db.TodoProposalInput {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	criteria := db.AlignTodoCriteria([]string{"ship"}, nil)
	criteria[0].State = "met"
	criteria[0].Evidence = "Merged change"
	criteria[0].At = &at
	criteria[0].Artifacts = []db.CriterionArtifact{{Kind: "pr", URL: "https://github.com/example/repo/pull/1", HeadOID: "a"}}
	return db.TodoProposalInput{Todo: db.TodoRow{ID: "task", Title: "Ship", Origin: "main", UpdatedAt: at}, Run: db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}, Criteria: criteria, Observations: []db.CriterionObservation{{TodoID: "task", CriterionID: criteria[0].ID, ArtifactKey: criteria[0].Artifacts[0].URL, State: "merged", HeadOID: "a", ObservedAt: at.Add(time.Second), StateChangedAt: at.Add(time.Second)}}}
}
func TestTerminalGradeAndSemanticClock(t *testing.T) {
	in := input()
	p := proposalstore.Policy{}
	first, err := p.Project(in)
	if err != nil || !first.Ready {
		t.Fatalf("terminal proof: %+v %v", first, err)
	}
	in.Observations[0].ObservedAt = in.Observations[0].ObservedAt.Add(time.Hour)
	same, _ := p.Project(in)
	if same.Fingerprint != first.Fingerprint || same.ContentVersion != first.ContentVersion || !same.EvidenceAt.Equal(first.EvidenceAt) {
		t.Fatal("a repeated collection changed the proposal")
	}
	reopened := first.EvidenceAt.Add(time.Minute)
	in.Todo.ReopenedAt = &reopened
	if got, _ := p.Project(in); got.Ready {
		t.Fatal("new poll of an old merge proposed a reopened task")
	}
	in.Todo.ReopenedAt = nil
	in.Observations[0].State = "open"
	if got, _ := p.Project(in); got.Ready {
		t.Fatal("nonterminal PR evidence proposed")
	}
	in = input()
	in.Criteria[0].State = "pending"
	if got, _ := p.Project(in); got.Ready {
		t.Fatal("unmet criterion proposed")
	}
	in = input()
	in.Criteria[0].Artifacts = []db.CriterionArtifact{{Kind: "file", URL: "result.txt"}}
	if got, _ := p.Project(in); got.Ready {
		t.Fatal("written/file proof alone counted as terminal provider proof")
	}
}
func TestContentVersionAndCardContract(t *testing.T) {
	in := input()
	p := proposalstore.Policy{}
	before, _ := p.Project(in)
	in.Todo.Notes = "new owner requirement"
	after, _ := p.Project(in)
	if before.Fingerprint != after.Fingerprint || before.ContentVersion == after.ContentVersion {
		t.Fatal("task edit was not independently fenced")
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		proposal := db.TodoProposalRow{ID: "proposal_example", TodoID: "task", Title: "Ship", Status: "pending", Version: 1, Recipient: "manager-runtime", MachineID: "computer", Language: lang, CreatedAt: in.Todo.UpdatedAt, UpdatedAt: in.Todo.UpdatedAt}
		view, feed, err := p.Card(proposal)
		if err != nil {
			t.Fatal(err)
		}
		var envelope struct {
			View wire.AssistantView `json:"view"`
		}
		if err := json.Unmarshal(feed.Body, &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.View.ID != proposal.ID || view.Conversation != proposal.Recipient || !strings.Contains(envelope.View.View.State, proposal.ID) {
			t.Fatalf("card identity lost: %s", feed.Body)
		}
		declared := map[string]wire.Action{}
		for _, a := range wire.Actions(&envelope.View.View) {
			declared[a.ID] = *a
		}
		if declared["accept"].Confirm == "" || declared["accept"].Reply == "" || declared["dismiss"].Reply == "" {
			t.Fatal("proposal card has no guarded accept/dismiss actions")
		}
		proposal.Status, proposal.Version = "accepted", 2
		accepted, _, err := p.Card(proposal)
		if err != nil {
			t.Fatal(err)
		}
		acceptedView, err := wire.ParseAssistantView(accepted.View)
		if err != nil {
			t.Fatal(err)
		}
		hasUndo := false
		for _, a := range wire.Actions(acceptedView) {
			hasUndo = hasUndo || a.ID == "undo" && a.Confirm != "" && a.Reply != ""
			if a.ID == "accept" || a.ID == "dismiss" {
				t.Fatal("settled card offers pending actions")
			}
		}
		if !hasUndo {
			t.Fatal("accepted card has no guarded undo")
		}
		if _, err := wire.ParseAssistantView(view.View); err != nil {
			t.Fatalf("invalid existing card contract: %v", err)
		}
		if strings.Contains(envelope.View.View.Fallback, "assistant-close_proposal.") {
			t.Fatalf("missing %s translation", lang)
		}
	}
}

func TestManagerRecipientUsesDirectionAndDefersUnavailableProjects(t *testing.T) {
	catalog := []assistantwire.ProjectRecord{{ProjectSpec: assistantwire.ProjectSpec{ID: "work", MasterDirectionID: "leader0001", Status: "active"}, ManagerSessionID: "durable-node"}}
	if to, ok := proposalstore.ManagerForProject("work", catalog); !ok || to != "leader0001" {
		t.Fatalf("project manager route=%q %v", to, ok)
	}
	if to, ok := proposalstore.ManagerForProject("legacy-conversation", catalog); !ok || to != "" {
		t.Fatal("legacy attachment did not fall back to effective supervisor")
	}
	catalog[0].Status = "archived"
	if _, ok := proposalstore.ManagerForProject("work", catalog); ok {
		t.Fatal("retired project was redirected to another audience")
	}
}
