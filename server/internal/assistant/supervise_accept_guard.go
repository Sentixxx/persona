package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/evidence/evidencestore"
	"github.com/nwverse/persona/server/internal/closeout"
)

// acceptOpenDecisionError protects the current owner request for a task with a declared contract.
// Review prose and Agent reports are evaluated by the supervisor.
func (s *Service) acceptOpenDecisionError(t Todo) error {
	if t.Supervision == nil || len(t.Supervision.DoneWhen) == 0 {
		return nil
	}
	brief, _ := s.committedBriefOfTodo(t.ID)
	if !brief.workModeDeclared() && !brief.CompletionModeNow.Valid() {
		return nil
	}
	a, readable, ok := s.askCopyReadable(t.ID)
	if !readable {
		return errors.New("bare accepted refused: the owner request ledger could not be read. Retry the review")
	}
	if ok && a.AcceptedAt.IsZero() && !acceptAskStale(&a, t) && !acceptAskEnded(&a, t) {
		return errors.New("bare accepted refused: the owner request is still open. Resolve it or withdraw an unneeded decision before accepting")
	}
	return nil
}

// Older agents used a translated Missing label. Normalize only whole field prefixes;
// deliveryCloseout still enforces a complete, final, unquoted report.
var acceptanceReportLabels = strings.NewReplacer("\n- 还缺：", "\n- Missing: ", "\n- 还缺:", "\n- Missing:") // i18n-ignore: legacy report field

// acceptedGapError guards concrete unfinished-work signals even when model-led review
// accepts a short note. Dispositions are recorded in the review, not inferred from optimism.
func (s *Service) acceptedGapError(ctx context.Context, t Todo, checks []ReviewCheck, note, reason, scope, followUpID string) error {
	var gaps []string
	for _, check := range checks {
		if !check.Met {
			gaps = append(gaps, check.Criterion)
		} else if evidencestore.EvidenceHasGap(check.Evidence) {
			gaps = append(gaps, check.Evidence)
		}
	}
	for _, agent := range t.Agents {
		if agent.ReleasedAt != nil || agent.DismissedAt != nil {
			continue
		}
		if current, linked := s.taskOf(ctx, agent.MachineID, agent.SessionID); !linked || current.ID != t.ID {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		// Apply the same task attribution as reportedTaskPR: a latest turn that
		// answers another request, a peer/side/injected exchange, or a reply older
		// than the link is not this task's report and cannot gate it. Unlike the PR
		// reader, re-fetch a clipped final report in full so a Missing/Waiting line
		// past the preview limit is still seen (ARK review #21629).
		items, _, _, attributed := s.attributedTaskTurn(readCtx, t, agent)
		var answer string
		if attributed {
			_, preview := turnExchange(items)
			answer = s.taskAnswer(readCtx, agent.MachineID, agent.SessionID, items, preview)
		}
		cancel()
		if !attributed {
			continue
		}
		if report := deliveryCloseout(acceptanceReportLabels.Replace(answer)); report != "" {
			if c, _, ok := closeout.Parse(report); ok {
				// An outstanding Closeout Waiting line is the same hand-off signal as
				// Missing: bare acceptance must name a disposition for it too (#21629).
				if c.Missing != "" {
					gaps = append(gaps, c.Missing)
				}
				if c.Waiting != "" {
					gaps = append(gaps, c.Waiting)
				}
			}
		}
	}
	// The existing write-boundary guard validates that this follow-up is open and linked.
	for _, gap := range gaps {
		if followUpID != "" && strings.Contains(strings.ToLower(oneLine(scope)), strings.ToLower(oneLine(gap))) {
			continue
		}
		if !evidencestore.ReviewDeclinesGap(note+"\n"+reason, gap) {
			return fmt.Errorf("bare accepted refused: outstanding acceptance gap %q (criterion not met or evidence missing). Use rework, needs_user, deferred_scope with an open linked follow_up_todo_id, or record No follow-up: <exact gap>. <reason> in note. nothing was written", clip(gap, 300))
		}
	}
	return nil
}
