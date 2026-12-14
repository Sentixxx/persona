package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type chatTerminationRoundKey struct{}

func terminationRoundCurrent(t Todo, askedAt time.Time) bool {
	review := triageLatestReview(t.Supervision)
	return t.DoneAt == nil && t.Supervision.state(t) == reviewNeedsUser &&
		review != nil && review.Verdict == reviewNeedsUser && !review.At.After(askedAt) &&
		(t.ReopenedAt == nil || !askedAt.Before(*t.ReopenedAt))
}

func terminationWords(text string) bool {
	// i18n-ignore: strip punctuation from the owner's original message.
	switch strings.TrimRight(strings.ToLower(strings.TrimSpace(text)), ".!。！") {
	case "cancel task", "cancel this task", "terminate", "terminate the task",
		// i18n-ignore: match explicit termination words in the original decision.
		"终止", "终止任务", "终止，不再跟进", "不再跟进":
		return true
	}
	return false
}

func (s *Service) cancelFromChatDecision(ctx context.Context, task Todo, ask acceptAsk, machine, self, choice, said, source string) (string, error) {
	quote, err := s.resolveQuote(ctx, self, cmp.Or(strings.TrimSpace(source), said))
	if err != nil || quote == nil || quote.Part || quote.Truncated || quote.Conversation != self ||
		!terminationWords(quote.Text) || quote.At.Before(ask.AskedAt.Truncate(time.Microsecond)) {
		return "", errors.New("task cancellation requires verified words from the owner")
	}
	args, err := json.Marshal(map[string]string{"todo_id": task.ID, "verdict": reviewCancelled, "note": quote.Text})
	if err != nil {
		return "", err
	}
	ctx = context.WithValue(ctx, chatTerminationRoundKey{}, ask.AskedAt)
	result, err := s.toolTaskReview(ctx, self, args)
	if err != nil {
		return "", err
	}
	if err := s.recordToldDecision(ctx, task.ID, &ask, choice, machine, self, quote.Text); err != nil {
		s.logf("task %s: record termination decision: %v", task.ID, err)
	}
	return result, nil
}
