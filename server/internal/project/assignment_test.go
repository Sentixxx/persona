package project_test

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/project"
)

func TestDecideTransitions(t *testing.T) {
	at := instant.At(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	id := outcome.Must("test ID", project.ParseSubjectID("item"))
	subject := outcome.Must("test subject", project.NewSubject(project.SubjectKindTodo(), id))
	target := outcome.Must("test project", project.ParseProjectID("work"))
	confidence := outcome.Must("test confidence", project.ParseConfidence(1))
	var reason project.Reason
	states := []struct {
		name       string
		value      project.State
		hasProject bool
	}{
		{"assigned", project.StateAssigned(), true},
		{"suggested", project.StateSuggested(), true},
		{"unassigned", project.StateUnassigned(), false},
		{"held_out", project.StateHeldOut(), false},
	}
	sources := []struct {
		name  string
		value project.Source
	}{
		{"user", project.SourceUser()}, {"todo_link", project.SourceTodoLink()},
		{"parent_inherit", project.SourceParentInherit()}, {"explicit_binding", project.SourceExplicitBinding()},
		{"rule", project.SourceRule()}, {"model", project.SourceModel()}, {"import", project.SourceImport()},
	}
	for _, old := range states {
		for _, next := range states {
			for _, source := range sources {
				for _, oldLocked := range []bool{false, true} {
					if !oldLocked && old.name == "held_out" {
						continue
					}
					t.Run(fmt.Sprintf("%s/%t/%s/%s", old.name, oldLocked, next.name, source.name), func(t *testing.T) {
						var oldProject, newProject opt.Option[project.ProjectID]
						if old.hasProject {
							oldProject = opt.Some(target)
						}
						if next.hasProject {
							newProject = opt.Some(target)
						}
						oldSource, oldLock := project.SourceRule(), project.LockOpen()
						if oldLocked {
							oldSource, oldLock = project.SourceUser(), project.LockOwner()
						}
						oldFiling := outcome.Must("old filing", project.NewFiling(old.value, oldProject))
						oldOrigin := outcome.Must("old origin", project.NewProvenance(oldSource, oldLock, confidence, reason))
						current := outcome.Must("old assignment", project.NewAssignment(subject, oldFiling, oldOrigin, at))

						newLock := project.LockOpen()
						if source.name == "import" {
							newLock = project.LockOwner()
						}
						filing := outcome.Must("next filing", project.NewFiling(next.value, newProject))
						origin := outcome.Must("next origin", project.NewProvenance(source.value, newLock, confidence, reason))
						proposal := project.NewAssignment(subject, filing, origin, at)
						if next.name == "held_out" && source.name != "user" && source.name != "import" {
							if proposal.IsOk() {
								t.Fatal("a non-owner proposal could hold the subject out")
							}
							return
						}
						a := outcome.Must("next assignment", proposal)
						var created, result decisionView
						outcome.Must("new assignment", project.Decide(opt.None[project.Assignment](), a)).Accept(&created)
						if !created.changed || created.lock != (source.name == "user" || source.name == "import") {
							t.Fatalf("unexpected decision for a new subject: %+v", created)
						}
						outcome.Must("updated assignment", project.Decide(opt.Some(current), a)).Accept(&result)
						change := !(oldLocked && source.name != "user") && !(old.name == next.name && oldSource == source.value)
						if result.changed != change {
							t.Fatalf("changed = %t, want %t", result.changed, change)
						}
						wantLock := oldLocked
						if change {
							wantLock = created.lock
						}
						if result.lock != wantLock {
							t.Errorf("locked = %t, want %t", result.lock, wantLock)
						}
					})
				}
			}
		}
	}
}

func TestProjectValueValidation(t *testing.T) {
	for _, id := range []string{"", "general", "assignments", "unsorted", "Upper", "-left", "has spaces", "two/parts"} {
		if project.ParseProjectID(id).IsOk() {
			t.Errorf("accepted project ID %q", id)
		}
	}
	for _, kind := range []string{"", "routine", "kb_item", "unknown"} {
		if project.ParseSubjectKind(kind).IsOk() {
			t.Errorf("accepted kind %q", kind)
		}
	}
	for _, n := range []float64{math.NaN(), math.Inf(1), -0.1, 1.1} {
		if project.ParseConfidence(n).IsOk() {
			t.Errorf("accepted confidence %v", n)
		}
	}
	if project.NewFiling(project.StateAssigned(), opt.None[project.ProjectID]()).IsOk() {
		t.Error("accepted assigned without a project")
	}
	var confidence project.Confidence
	var reason project.Reason
	if project.NewProvenance(project.SourceRule(), project.LockOwner(), confidence, reason).IsOk() {
		t.Error("allowed a rule to lock an assignment")
	}
}

type decisionView struct {
	changed bool
	lock    bool
}

func (v *decisionView) VisitChanged(a project.Assignment)   { v.changed = true; a.Accept(v) }
func (v *decisionView) VisitUnchanged(a project.Assignment) { a.Accept(v) }
func (v *decisionView) VisitAssignment(_ project.Subject, _ project.Filing, origin project.Provenance, _ instant.Instant) {
	origin.Accept(v)
}

func (v *decisionView) VisitProvenance(_ project.Source, lock project.Lock, _ project.Confidence, _ project.Reason) {
	v.lock = lock == project.LockOwner()
}
