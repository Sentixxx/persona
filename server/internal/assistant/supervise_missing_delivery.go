package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Reuse the durable report outbox and its deduplication rather than creating
// a separate notification channel for delivery association failures.
func (s *Service) watchMissingDeliveryPR(ctx context.Context, t Todo, now time.Time) {
	if !s.taskMissingDeliveryPR(ctx, t) {
		return
	}

	s.signal(superviseSignal{Todo: t.ID, Kind: sigReport, Key: "missing-delivery-pr:" + t.Stage, At: now, Report: upReportBlocked,
		Detail: i18n.T(s.lang(ctx), "assistant-tasks.delivery_pr_missing")})
}

func (s *Service) taskMissingDeliveryPR(ctx context.Context, t Todo) bool {
	if t.Supervision == nil || t.DoneAt != nil || t.StageKind != "code" || (t.Stage != "review" && t.Stage != "deploy") || t.PRURL != "" || len(t.PRs) != 0 {
		return false
	}
	rows, ok := s.replyRepositoryBindings(ctx, t.ID)
	if !ok {
		return false
	}
	for _, row := range rows {
		for _, link := range row.Links {
			role, _ := repository.NormalizeLinkRole(link.Role)
			if link.Kind == "pull_request" && role == repository.LinkRoleDelivery {
				return false
			}
		}
	}
	return true
}
