package prompts

import (
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const approvalResultID = `[A-Za-z0-9_.:-]+`

// ApprovalRestartCancelledText is the original restart cancellation instruction.
const ApprovalRestartCancelledText = "The assistant restarted, so nothing was applied and the retained operation was cancelled without executing. Ask for a fresh approval card if the change is still wanted."

var (
	legacyApprovalResultRe = lazyre.New(`^Approval (` + approvalResultID + `) is ([^.\n]+) and is no longer pending\.(?:\s|$)`)
	legacyQuestionResultRe = lazyre.New(`^Question (` + approvalResultID + `) was cancelled by a restart or upgrade and is no longer pending\.(?:\s|$)`)
	legacyConsumedResultRe = lazyre.New(`^Approval (` + approvalResultID + `) is no longer pending\. Its one-time continuation was already consumed or is no longer available\.(?:\s|$)`)
)

var legacyApprovalStatuses = map[string]string{
	"approved": "approved", "applied": "applied", "covered by a newer Always allow": "covered", "denied": "denied",
	"expired": "expired", "cancelled": "cancelled", "stale and cancelled": "stale", "replaced": "replaced",
	"dismissed": "dismissed", "left with an uncertain execution outcome": "failed", "finished": "finished",
}

// ApprovalResultIdentity returns the interaction ID and approval_* state from a terminal result relay.
func ApprovalResultIdentity(text string) (id, state string) {
	text = strings.TrimSpace(text)
	if _, end := compat.FindLeadingContextBlocks(text); end > 0 {
		text = strings.TrimSpace(text[end:])
	}
	switch {
	case strings.HasPrefix(text, "Question "):
		if m := legacyQuestionResultRe.FindStringSubmatch(text); m != nil {
			return m[1], "approval_question_invalidated"
		}
	case strings.HasPrefix(text, "Approval "):
		if m := legacyConsumedResultRe.FindStringSubmatch(text); m != nil {
			return m[1], "approval_consumed"
		}
		if m := legacyApprovalResultRe.FindStringSubmatch(text); m != nil {
			status := legacyApprovalStatuses[m[2]]
			if status == "cancelled" && strings.HasSuffix(text, ApprovalRestartCancelledText) {
				status = "invalidated"
			}
			if status != "" {
				return m[1], "approval_" + status
			}
		}
	}
	return "", ""
}
