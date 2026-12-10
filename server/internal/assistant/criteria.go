package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/evidence/evidencestore"
	"github.com/nwverse/persona/server/internal/db"
)

// applyChecks records only the criteria actually checked, without deriving any
// task verdict from their count. Unmatched checks remain in the review history.
func (v *Supervision) applyChecks(checks []ReviewCheck, at time.Time, by string) {
	v.Criteria = evidencestore.ApplyChecks(v.DoneWhen, v.Criteria, criterionChecks(checks), at, by)
}

// completeReviewCriteriaError refuses an ordinary acceptance whose checks do not prove every current criterion.
// Callers use it only for accepted/done reviews: cannot, cancelled, criteria-free tasks and the judge keep their rules.
func completeReviewCriteriaError(doneWhen []string, checks []ReviewCheck) error {
	return evidencestore.CompleteReview(doneWhen, criterionChecks(checks))
}

// modelLedReviewCriteriaError relaxes 1:1 done_when repetition in model_led mode while still
// requiring non-empty acceptance proof (a non-empty note or at least one check with evidence).
// Uncovered done_when criteria remain visible via BriefResult.unsettled() audit records.
func modelLedReviewCriteriaError(doneWhen []string, note string, checks []ReviewCheck) error {
	return evidencestore.ModelLedReview(doneWhen, note, criterionChecks(checks))
}

// criterionReport uses the one-based position the agent saw in done_when. Text
// positions are checked against the observed contract; stable IDs retain identity.
type criterionReport struct {
	Number    int                    `json:"number"`
	State     string                 `json:"state"`
	Evidence  string                 `json:"evidence"`
	Artifacts []db.CriterionArtifact `json:"artifacts,omitempty"`
}

func cleanCriterionReports(reports []criterionReport, doneWhen []string) ([]criterionReport, error) {
	out := make([]criterionReport, 0, len(reports))
	seen := map[int]bool{}
	for _, r := range reports {
		if err := evidencestore.ReportError(r.Number, len(doneWhen), r.State, r.Evidence); err != nil {
			return nil, err
		}
		if seen[r.Number] {
			return nil, fmt.Errorf("criteria: number %d appears twice", r.Number)
		}
		seen[r.Number] = true
		r.Evidence = clip(strings.TrimSpace(r.Evidence), 600)
		var err error
		if r.Artifacts, err = evidencestore.CleanArtifacts(r.Artifacts); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *Service) recordCriterionReports(ctx context.Context, t Todo, machine, session string, reports []criterionReport, at time.Time) error {
	if len(reports) == 0 {
		return nil
	}
	moved := false // a reading changed: progress (supervise_progress.go)
	_, changed, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		moved = false
		// A concurrent criteria edit must not attach this report to a different entry.
		cur, ok := s.taskOf(ctx, machine, session)
		if !ok || cur.ID != t.ID || cur.DoneAt != nil || !slices.Equal(v.DoneWhen, t.Supervision.DoneWhen) {
			return false
		}
		v.Criteria = db.AlignTodoCriteria(v.DoneWhen, v.Criteria)
		for _, r := range reports {
			if old := v.Criteria[r.Number-1]; old.State != r.State || old.Evidence != r.Evidence {
				moved = true
			}
			c := &v.Criteria[r.Number-1]
			c.State, c.Evidence, c.At, c.By = r.State, r.Evidence, &at, "agent:"+machine+"/"+session
			if r.Artifacts != nil {
				c.Artifacts = r.Artifacts
			}
		}
		return true
	})
	if err == nil && !changed {
		return fmt.Errorf("task or done_when changed: read the current task and report again")
	}
	if err == nil && moved {
		s.progressMade(machine, session, at)
	}
	return err
}

// criterionView adds freshness without changing legacy state/evidence bytes.
func (s *Service) criterionView(ctx context.Context, t Todo) (Todo, error) {
	observations, err := evidencestore.Observations(ctx, s.store(), []string{t.ID})
	if err != nil {
		return t, err
	}
	if t.Supervision != nil {
		t.Supervision = t.Supervision.clone()
		t.Supervision.Criteria = evidencestore.ProjectTask(t.ID, t.Supervision.Criteria, observations)
	}
	return t, nil
}

// checkCriterionProof is a fast refusal; the database repeats it under the task
// write lock so an Inbox head change during review cannot race acceptance.
func (s *Service) checkCriterionProof(ctx context.Context, t Todo, checks []ReviewCheck) error {
	if t.Supervision == nil {
		return nil
	}
	return evidencestore.CheckReview(ctx, s.store(), t.ID, t.Supervision.DoneWhen, t.Supervision.Criteria, criterionChecks(checks), time.Now())
}
func criterionChecks(checks []ReviewCheck) []db.CriterionCheck {
	out := make([]db.CriterionCheck, 0, len(checks))
	for _, c := range checks {
		out = append(out, db.CriterionCheck{Criterion: c.Criterion, Met: c.Met, Evidence: c.Evidence, Artifacts: c.Artifacts})
	}
	return out
}

func normalizeReviewChecks(v *Supervision, checks []ReviewCheck) ([]ReviewCheck, error) {
	var criteria []db.TodoCriterion
	if v != nil {
		criteria = v.Criteria
	}
	records, err := evidencestore.NormalizeChecks(criteria, criterionChecks(checks))
	if err != nil {
		return nil, err
	}
	out := make([]ReviewCheck, 0, len(records))
	for _, c := range records {
		out = append(out, ReviewCheck{Criterion: c.Criterion, Met: c.Met, Evidence: c.Evidence, Artifacts: c.Artifacts})
	}
	return out, nil
}
