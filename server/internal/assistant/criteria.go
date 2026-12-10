package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/projects"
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
type criterionReport db.CriterionReport

func cleanCriterionReports(reports []criterionReport, doneWhen []string) ([]criterionReport, error) {
	out, err := evidencestore.CleanReports(evidencestore.Convert(reports, func(r criterionReport) db.CriterionReport { return db.CriterionReport(r) }), doneWhen)
	return evidencestore.Convert(out, func(r db.CriterionReport) criterionReport { return criterionReport(r) }), err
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
		v.Criteria, moved = evidencestore.ApplyReports(v.DoneWhen, v.Criteria, evidencestore.Convert(reports, func(r criterionReport) db.CriterionReport { return db.CriterionReport(r) }), at, "agent:"+machine+"/"+session)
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
	if t.Supervision == nil {
		return t, nil
	}
	t.Supervision = t.Supervision.clone()
	var err error
	t.Supervision.Criteria, err = evidencestore.ReadCriteria(ctx, s.store(), t.ID, t.Supervision.Criteria)
	return t, err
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
	return evidencestore.Convert(checks, func(c ReviewCheck) db.CriterionCheck { return db.CriterionCheck(c) })
}

func normalizeReviewChecks(v *Supervision, checks []ReviewCheck) ([]ReviewCheck, error) {
	var criteria []db.TodoCriterion
	if v != nil {
		criteria = v.Criteria
	}
	records, err := evidencestore.NormalizeChecks(criteria, criterionChecks(checks))
	return evidencestore.Convert(records, func(c db.CriterionCheck) ReviewCheck { return ReviewCheck(c) }), err
}

// Proposal ports keep all placement decisions and completion effects on the existing paths.
func (h treeHost) ProposalProjects() *projects.Component { return h.projects() }
func (h treeHost) ProposalTarget(ctx context.Context, task, conversation string) (string, string, error) {
	if conversation == "" {
		if err := h.ensureTodosLoaded(ctx); err != nil {
			return "", "", err
		}
		t, ok := h.todoNow(task)
		if !ok {
			return "", "", db.ErrTodoNotFound
		}
		conversation = h.effectiveSupervisor(ctx, h.settings(ctx), t)
	}
	target := h.targetConversation(ctx, h.settings(ctx), conversation)
	return target.MachineID, target.SessionID, nil
}
func (h treeHost) ReviewCloseProposal(ctx context.Context, p db.TodoProposalRow, args json.RawMessage) (string, error) {
	_, reviewer, err := h.ProposalTarget(ctx, p.TodoID, "")
	if err != nil {
		return "", err
	}
	return h.toolTaskReview(ctx, reviewer, args)
}
func (h treeHost) UndoCloseProposal(ctx context.Context, id string) error {
	return h.reopenTodo(ctx, id)
}
func (h treeHost) ProposalPublished(ctx context.Context, f db.FeedRow) {
	h.broadcastFeedItem(ctx, f.Conversation, FeedItem(f))
}
