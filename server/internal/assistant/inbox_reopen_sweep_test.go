package assistant

import "testing"

func TestShouldReopenIntoLooking(t *testing.T) {
	cases := []struct {
		name               string
		twinDisabled       bool
		twinNever          bool
		source, kind       string
		sessionID, itemCtx string
		externallyRouted   bool
		visibilityExcluded bool
		agentOf, itemLast  string
		want               bool
	}{
		{
			name:      "eligible_reopen_with_session_and_new_last",
			source:    "lark",
			kind:      KindGroup,
			sessionID: "s-existing",
			itemCtx:   "Alice: follow-up question",
			agentOf:   "900",
			itemLast:  "1060",
			want:      true,
		},
		{
			name:         "twin_disabled",
			twinDisabled: true,
			source:       "lark",
			kind:         KindGroup,
			sessionID:    "s-existing",
			itemCtx:      "Alice: follow-up",
			agentOf:      "900",
			itemLast:     "1060",
			want:         false,
		},
		{
			name:      "policy_twin_never",
			twinNever: true,
			source:    "lark",
			kind:      KindGroup,
			sessionID: "s-existing",
			itemCtx:   "Alice: follow-up",
			agentOf:   "900",
			itemLast:  "1060",
			want:      false,
		},
		{
			name:      "no_existing_session",
			source:    "lark",
			kind:      KindGroup,
			sessionID: "",
			itemCtx:   "Alice: follow-up",
			agentOf:   "900",
			itemLast:  "1060",
			want:      false,
		},
		{
			name:      "empty_context_would_be_skipped_by_escalate",
			source:    "lark",
			kind:      KindGroup,
			sessionID: "s-existing",
			itemCtx:   "",
			agentOf:   "900",
			itemLast:  "1060",
			want:      false,
		},
		{
			name:             "externally_routed_would_be_skipped_by_escalate",
			source:           "lark",
			kind:             KindGroup,
			sessionID:        "s-existing",
			itemCtx:          "Alice: follow-up",
			externallyRouted: true,
			agentOf:          "900",
			itemLast:         "1060",
			want:             false,
		},
		{
			name:               "visibility_excluded_would_be_skipped_by_escalate",
			source:             "lark",
			kind:               KindGroup,
			sessionID:          "s-existing",
			itemCtx:            "Alice: follow-up",
			visibilityExcluded: true,
			agentOf:            "900",
			itemLast:           "1060",
			want:               false,
		},
		{
			name:      "larkcli_bot_handoff_excluded",
			source:    "larkcli",
			kind:      "bot_handoff",
			sessionID: "s-existing",
			itemCtx:   "Owner: command",
			agentOf:   "900",
			itemLast:  "1060",
			want:      false,
		},
		{
			name:      "unchanged_last_rejected_even_if_previously_interrupted",
			source:    "lark",
			kind:      KindGroup,
			sessionID: "s-existing",
			itemCtx:   "Alice: follow-up",
			agentOf:   "1060",
			itemLast:  "1060",
			want:      false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ShouldReopenIntoLooking(
				tc.twinDisabled, tc.twinNever, tc.source, tc.kind,
				tc.sessionID, tc.itemCtx, tc.externallyRouted, tc.visibilityExcluded,
				tc.agentOf, tc.itemLast,
			)
			if got != tc.want {
				t.Fatalf("ShouldReopenIntoLooking() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIsUnstartedLookingCompiledPendingAndQueuePolicyReleaseKey(t *testing.T) {
	if !IsUnstartedLooking(true, true, "s1", "900", "1060", false, false, false, false) {
		t.Fatal("expected unstarted reopened Looking item to return true")
	}
	for _, tc := range []struct {
		name              string
		open, looking     bool
		sessionID         string
		agentOf, itemLast string
		hasStartedAt      bool
		wake, hasReady    bool
		savingRetry       bool
	}{
		{"closed", false, true, "s1", "900", "1060", false, false, false, false},
		{"not_looking", true, false, "s1", "900", "1060", false, false, false, false},
		{"no_session", true, true, "", "900", "1060", false, false, false, false},
		{"already_escalated_same_last", true, true, "s1", "1060", "1060", false, false, false, false},
		{"started_at_set", true, true, "s1", "900", "1060", true, false, false, false},
		{"wake_set", true, true, "s1", "900", "1060", false, true, false, false},
		{"ready_pending", true, true, "s1", "900", "1060", false, false, true, false},
		{"saving_retry", true, true, "s1", "900", "1060", false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if IsUnstartedLooking(tc.open, tc.looking, tc.sessionID, tc.agentOf, tc.itemLast, tc.hasStartedAt, tc.wake, tc.hasReady, tc.savingRetry) {
				t.Fatalf("expected false for %s", tc.name)
			}
		})
	}

	compiledCases := []struct {
		name                        string
		applies, hasSnap            bool
		snapCV, curCV               string
		snapRev, policyRev, snapErr string
		requireReview, snapReviewed bool
		want                        bool
	}{
		{"not_applicable", false, false, "", "cv1", "", "rev1", "", false, false, false},
		{"missing_snapshot", true, false, "", "cv1", "", "rev1", "", false, false, true},
		{"stale_content_version", true, true, "cv0", "cv1", "rev1", "rev1", "", false, false, true},
		{"stale_content_version_even_with_prior_error", true, true, "cv0", "cv1", "rev1", "rev1", "old err", false, false, true},
		{"stale_policy_revision", true, true, "cv1", "cv1", "rev0", "rev1", "", false, false, true},
		{"current_snapshot_unreviewed_when_review_required", true, true, "cv1", "cv1", "rev1", "rev1", "", true, false, true},
		{"current_snapshot_error_settled_fail_closed", true, true, "cv1", "cv1", "rev1", "rev1", "classifier failed", true, false, false},
		{"current_snapshot_reviewed", true, true, "cv1", "cv1", "rev1", "rev1", "", true, true, false},
		{"current_snapshot_no_review_required", true, true, "cv1", "cv1", "rev1", "rev1", "", false, false, false},
	}
	for _, tc := range compiledCases {
		t.Run("compiled_pending/"+tc.name, func(t *testing.T) {
			got := CompiledReplyPolicyPending(
				tc.applies, tc.hasSnap, tc.snapCV, tc.curCV, tc.snapRev, tc.policyRev, tc.snapErr, tc.requireReview, tc.snapReviewed,
			)
			if got != tc.want {
				t.Fatalf("CompiledReplyPolicyPending() = %v, want %v", got, tc.want)
			}
		})
	}

	policyCases := []struct {
		name                string
		twinNever           bool
		legacyBlocked       bool
		legacyPending       bool
		compiledPending     bool
		compiledAllowed     bool
		unstartedIneligible bool
		want                string
	}{
		{"twin_never", true, false, false, false, true, false, "assistant-inbox_agent.never"},
		{"legacy_blocked", false, true, false, false, true, false, "assistant-inbox_agent.never"},
		{"unstarted_drift_ineligible", false, false, false, false, true, true, "assistant-inbox_agent.never"},
		{"legacy_pending_waits", false, false, true, false, false, false, ""},
		{"compiled_pending_waits", false, false, false, true, false, false, ""},
		{"compiled_blocked", false, false, false, false, false, false, "assistant-inbox_agent.reply_policy_blocked"},
		{"allowed", false, false, false, false, true, false, ""},
	}
	for _, tc := range policyCases {
		t.Run("policy/"+tc.name, func(t *testing.T) {
			got := QueuePolicyReleaseKey(
				tc.twinNever, tc.legacyBlocked, tc.legacyPending, tc.compiledPending, tc.compiledAllowed, tc.unstartedIneligible,
			)
			if got != tc.want {
				t.Fatalf("QueuePolicyReleaseKey() = %q, want %q", got, tc.want)
			}
		})
	}

	if got := fallbackEventTitle("ChatA：Release check", "ChatA"); got != "Release check" {
		t.Fatalf("FallbackEventTitle trimmed prefix = %q", got)
	}
	if got := fallbackEventTitle("ChatA：", "ChatA"); got != "ChatA：" {
		t.Fatalf("FallbackEventTitle empty remainder = %q", got)
	}
}
