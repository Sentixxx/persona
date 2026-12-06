package mail

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	maxPreviewSenderRunes  = 60
	maxPreviewSubjectRunes = 80
)

// PrepareMove describes the exact message(s) and target using read-only IMAP commands. Keep the resolved mailbox in
// the operation so a change to the server's SPECIAL-USE roles while the card is open cannot redirect the move.
func (s *Service) PrepareMove(ctx context.Context, args json.RawMessage) (string, mailwire.PreparedMove, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(args, &fields); err != nil {
		return "", nil, invalidMove
	}
	_, hasUID := fields["uid"]
	_, hasUIDs := fields["uids"]
	if hasUID == hasUIDs {
		return "", nil, invalidMove
	}
	if hasUID {
		return s.prepareSingleMove(ctx, args)
	}
	return s.prepareBatchMove(ctx, args)
}

func (s *Service) prepareSingleMove(ctx context.Context, args json.RawMessage) (string, mailwire.PreparedMove, error) {
	var req struct {
		AccountID string `json:"account_id"`
		UID       uint32 `json:"uid"`
		MoveRequest
	}
	if err := json.Unmarshal(args, &req); err != nil {
		return "", nil, invalidMove
	}
	a, err := s.moveAccount(req.AccountID, req.UID, req.MoveRequest)
	if err != nil {
		return "", nil, moveResponseError(err)
	}
	var destination, subject string
	err = s.withConn(ctx, a, "preview move", func(c *imapclient.Client) error {
		caps, err := moveCapabilities(c)
		if err != nil {
			return err
		}
		destination, subject, err = checkMove(c, caps, isGmailAccount(a), req.UID, req.MoveRequest, true)
		return err
	})
	if err != nil {
		return "", nil, moveResponseError(err)
	}
	l := i18n.From(ctx)
	if subject == "" {
		subject = i18n.T(l, "mail-errors.move_no_subject")
	}
	summary := i18n.T(l, "mail-errors.move_summary", i18n.Args{
		"account": strconv.QuoteToGraphic(a.Email), "source": strconv.QuoteToGraphic(req.Mailbox),
		"target": strconv.QuoteToGraphic(destination), "subject": strconv.QuoteToGraphic(subject),
	})
	req.To, req.ToMailbox = "", destination
	var consumed atomic.Bool
	return summary, func(ctx context.Context) (MoveOutcome, error) {
		if !consumed.CompareAndSwap(false, true) {
			return MoveOutcome{}, moveApprovalRequired
		}
		result, err := s.moveMessage(ctx, req.AccountID, req.UID, req.MoveRequest)
		if err != nil {
			return MoveOutcome{}, moveResponseError(err)
		}
		return MoveOutcome{Single: &result}, nil
	}, nil
}

func (s *Service) prepareBatchMove(ctx context.Context, args json.RawMessage) (string, mailwire.PreparedMove, error) {
	var req struct {
		AccountID string `json:"account_id"`
		BatchMoveRequest
	}
	if err := json.Unmarshal(args, &req); err != nil {
		return "", nil, invalidMove
	}
	a, uids, err := s.batchMoveAccount(req.AccountID, req.BatchMoveRequest)
	if err != nil {
		return "", nil, moveResponseError(err)
	}
	var preview batchPreviewResult
	err = s.withConnTimeoutRetry(ctx, a, "preview batch move", batchPreviewTimeout(len(uids)), func(c *imapclient.Client, deadline time.Time) error {
		caps, err := moveCapabilities(c)
		if err != nil {
			return err
		}
		previewCtx, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		preview, err = previewBatchMove(previewCtx, c, caps, isGmailAccount(a), uids, req.MoveRequest)
		return err
	}, nil)
	if err != nil {
		return "", nil, moveResponseError(err)
	}
	summary := formatBatchMoveSummary(i18n.From(ctx), a.Email, preview)
	// Pin exact resolved destination, source, deduplicated UIDs, and approved present subset.
	pinnedAccount := req.AccountID
	pinnedReq := BatchMoveRequest{
		MoveRequest: MoveRequest{
			Mailbox:     preview.source,
			UIDValidity: req.UIDValidity,
			ToMailbox:   preview.destination,
		},
		UIDs: slices.Clone(uids),
	}
	approvedUIDs := slices.Clone(preview.presentUIDs)
	var consumed atomic.Bool
	return summary, func(ctx context.Context) (MoveOutcome, error) {
		if !consumed.CompareAndSwap(false, true) {
			return MoveOutcome{}, moveApprovalRequired
		}
		result, err := s.moveMessagesChecked(ctx, pinnedAccount, pinnedReq, approvedUIDs)
		if err != nil {
			return MoveOutcome{}, moveResponseError(err)
		}
		return MoveOutcome{Batch: &result}, nil
	}, nil
}

func formatBatchMoveSummary(l i18n.Lang, accountEmail string, preview batchPreviewResult) string {
	present := len(preview.presentUIDs)
	args := i18n.Args{
		"count":   present,
		"missing": preview.missingCount,
		"account": strconv.QuoteToGraphic(accountEmail),
		"source":  strconv.QuoteToGraphic(preview.source),
		"target":  strconv.QuoteToGraphic(preview.destination),
	}
	var headerKey string
	switch {
	case present == 1 && preview.missingCount > 0:
		headerKey = "mail-errors.move_batch_summary_one_skipped"
	case present == 1:
		headerKey = "mail-errors.move_batch_summary_one"
	case preview.missingCount > 0:
		headerKey = "mail-errors.move_batch_summary_skipped"
	default:
		headerKey = "mail-errors.move_batch_summary"
	}
	var b strings.Builder
	b.WriteString(i18n.T(l, headerKey, args))
	for _, item := range preview.items {
		sender := formatPreviewSender(item.from, l)
		subject := strings.TrimSpace(item.subject)
		if subject == "" {
			subject = i18n.T(l, "mail-errors.move_no_subject")
		}
		b.WriteString("\n- ")
		b.WriteString(quotePreviewField(sender, maxPreviewSenderRunes))
		b.WriteString(" — ")
		b.WriteString(quotePreviewField(subject, maxPreviewSubjectRunes))
	}
	if more := present - len(preview.items); more > 0 {
		b.WriteString("\n")
		b.WriteString(i18n.T(l, "mail-errors.move_batch_more", i18n.Args{"count": more}))
	}
	return b.String()
}

func formatPreviewSender(addr Address, l i18n.Lang) string {
	name := strings.TrimSpace(addr.Name)
	email := strings.TrimSpace(addr.Email)
	switch {
	case name != "" && email != "":
		return name + " <" + email + ">"
	case email != "":
		return email
	case name != "":
		return name
	default:
		return i18n.T(l, "mail-errors.move_unknown_sender")
	}
}

func quotePreviewField(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes > 0 {
		runes := []rune(s)
		if len(runes) > maxRunes {
			s = string(runes[:maxRunes]) + "…"
		}
	}
	return strconv.QuoteToGraphic(s)
}

func (s *Service) callMove(ctx context.Context, args json.RawMessage, approve func(context.Context, string, json.RawMessage) bool) proto.ToolResult {
	if approve == nil {
		return proto.TextResult(i18n.Localize(moveApprovalRequired, i18n.From(ctx)), true)
	}
	summary, move, err := s.PrepareMove(ctx, args)
	if err != nil {
		return proto.TextResult(moveToolError(ctx, err), true)
	}
	if !approve(ctx, summary, args) || ctx.Err() != nil {
		return proto.TextResult(i18n.Localize(moveApprovalRequired, i18n.From(ctx)), true)
	}
	result, err := move(ctx)
	if err != nil {
		return proto.TextResult(moveToolError(ctx, err), true)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return proto.TextResult(moveToolError(ctx, err), true)
	}
	return proto.TextResult(string(raw), false)
}

func moveToolError(ctx context.Context, err error) string {
	failure := moveResponseError(err)
	return failure.Code() + ": " + i18n.Localize(failure, i18n.From(ctx))
}
