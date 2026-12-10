package evidencestore_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/evidence/evidencestore"
	"github.com/nwverse/persona/server/internal/db"
)

func TestCriterionStableIdentityAcrossEditAndReorder(t *testing.T) {
	original := db.AlignTodoCriteria([]string{"build", "test"}, nil)
	edited := db.AlignTodoCriteria([]string{"build everything", "test"}, original)
	if edited[0].ID != original[0].ID || edited[0].Criterion != "build everything" {
		t.Fatalf("edit reminted identity: %+v -> %+v", original, edited)
	}
	reordered := db.AlignTodoCriteria([]string{"test", "build everything"}, edited)
	if reordered[0].ID != original[1].ID || reordered[1].ID != original[0].ID {
		t.Fatal("reorder reminted identity")
	}
	edited[0].Artifacts = []db.CriterionArtifact{{Kind: "file", URL: "result.txt"}}
	clone := db.AlignTodoCriteria([]string{"build everything", "test"}, edited)
	clone[0].Artifacts[0].URL = "other"
	if edited[0].Artifacts[0].URL != "result.txt" {
		t.Fatal("clone aliases claims")
	}
}
func TestCriterionWireLegacyFieldsUnchanged(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	c := db.TodoCriterion{Criterion: "ship", State: "met", Evidence: "reviewed", At: &at, By: "agent:computer/session"}
	before, _ := json.Marshal(c)
	c.ID = "crit_example"
	c.Artifacts = []db.CriterionArtifact{{Kind: "pr", URL: "https://github.com/example/repo/pull/1", HeadOID: "old"}}
	projected := evidencestore.ProjectTask("task", []db.TodoCriterion{c}, []db.CriterionObservation{{TodoID: "task", CriterionID: c.ID, ArtifactKey: c.Artifacts[0].URL, State: "open", HeadOID: "new", ObservedAt: at, VersionChangedAt: at.Add(time.Second)}})[0]
	if projected.ProofStatus != "stale" || projected.EffectiveState != "pending" {
		t.Fatalf("stale view %+v", projected)
	}
	projected.ID = ""
	projected.Artifacts = nil
	projected.ProofStatus = ""
	projected.EffectiveState = ""
	after, _ := json.Marshal(projected)
	const golden = `{"criterion":"ship","state":"met","evidence":"reviewed","at":"2026-12-10T12:00:00Z","by":"agent:computer/session"}`
	if string(before) != golden || string(after) != golden {
		t.Fatalf("wire changed: %s -> %s", before, after)
	}
}
func TestCriterionSelectors(t *testing.T) {
	c := db.AlignTodoCriteria([]string{"build server", "build client", "ship"}, nil)
	for _, tc := range []struct {
		selector string
		index    int
		failure  bool
	}{
		{c[1].ID, 1, false}, {c[2].ID[:14], 2, false}, {"#2", 1, false}, {"ship", 2, false}, {"build c", 1, false}, {"build", 0, true}, {"#4", 0, true},
	} {
		i, err := evidencestore.Select(c, tc.selector)
		if (err != nil) != tc.failure || err == nil && i != tc.index {
			t.Fatalf("selector %q: %d %v", tc.selector, i, err)
		}
	}
}
func TestAcceptanceRequiresCurrentTypedProof(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	c := db.AlignTodoCriteria([]string{"ship"}, nil)[0]
	c.State = "met"
	c.Evidence = "checked"
	c.At = &at
	c.Artifacts = []db.CriterionArtifact{{Kind: "pr", URL: "https://github.com/example/repo/pull/1", HeadOID: "a"}}
	for _, tc := range []struct {
		name, head, state string
		absent, wantError bool
	}{
		{"missing", "", "", true, true}, {"moved", "b", "open", false, true}, {"current", "a", "open", false, false}, {"merged", "b", "merged", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var facts []db.CriterionObservation
			if !tc.absent {
				facts = []db.CriterionObservation{{CriterionID: c.ID, ArtifactKey: c.Artifacts[0].URL, State: tc.state, HeadOID: tc.head}}
			}
			err := (evidencestore.Policy{}).Check([]db.TodoCriterion{c}, facts)
			if (err != nil) != tc.wantError {
				t.Fatalf("check %v", err)
			}
			if err != nil && !strings.Contains(err.Error(), "ship") {
				t.Fatal("error does not name criterion")
			}
		})
	}
}
func TestFactsCannotCrossTasksAndOmittedClaimsStayOmitted(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	c := db.AlignTodoCriteria([]string{"ship"}, nil)[0]
	c.State = "met"
	c.At = &at
	c.Evidence = "checked"
	c.Artifacts = []db.CriterionArtifact{{Kind: "pr", URL: "https://github.com/example/repo/pull/1", HeadOID: "a"}}
	view := evidencestore.ProjectTask("one", []db.TodoCriterion{c}, []db.CriterionObservation{{TodoID: "two", CriterionID: c.ID, ArtifactKey: c.Artifacts[0].URL, State: "merged", HeadOID: "a"}})
	if view[0].ProofStatus != "missing" {
		t.Fatal("another task supplied proof")
	}
	claims, err := evidencestore.CleanArtifacts(nil)
	if err != nil || claims != nil {
		t.Fatal("omitted artifacts became an explicit clear")
	}
}
func TestTypedArtifactsAndCallerObservationIsolation(t *testing.T) {
	for _, kind := range []string{"pr", "commit", "run", "file", "url"} {
		raw := `{"kind":"` + kind + `","url":"https://github.com/example/repo/pull/1","head_oid":"a","observed_state":"merged"}`
		var claim db.CriterionArtifact
		if err := json.Unmarshal([]byte(raw), &claim); err != nil {
			t.Fatal(err)
		}
		if _, err := evidencestore.CleanArtifacts([]db.CriterionArtifact{claim}); err != nil {
			t.Fatal(err)
		}
		wire, _ := json.Marshal(claim)
		if strings.Contains(string(wire), "observed") {
			t.Fatal("caller observation persisted")
		}
	}
}

func TestOrdinaryAndLeaderReviewSelectorsKeepEditedIdentity(t *testing.T) {
	original := db.AlignTodoCriteria([]string{"build server", "build client"}, nil)
	edited := db.AlignTodoCriteria([]string{"build all server code", "build client"}, original)
	for _, selector := range []string{original[0].ID, original[0].ID[:14], "#1", "build all"} {
		normalized, err := evidencestore.NormalizeChecks(edited, []db.CriterionCheck{{Criterion: selector, Met: true, Evidence: "PASS"}})
		if err != nil {
			t.Fatal(err)
		}
		at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		applied := evidencestore.ApplyChecks([]string{"build all server code", "build client"}, edited, normalized, at, "supervisor")
		if applied[0].ID != original[0].ID || applied[0].State != "met" || applied[1].State != "pending" {
			t.Fatalf("selector %q: %+v", selector, applied)
		}
	}
	if _, err := evidencestore.NormalizeChecks(edited, []db.CriterionCheck{{Criterion: "build", Met: true, Evidence: "PASS"}}); err == nil {
		t.Fatal("ambiguous prefix accepted")
	}
}

func TestCriterionPrefixCannotHideCaseAmbiguity(t *testing.T) {
	c := db.AlignTodoCriteria([]string{"Test server", "test client"}, nil)
	if _, err := evidencestore.Select(c, "test"); err == nil {
		t.Fatal("case-insensitive prefix picked an arbitrary criterion")
	}
	if i, err := evidencestore.Select(c, "test client"); err != nil || i != 1 {
		t.Fatalf("exact text changed: %d %v", i, err)
	}
}
