package conversationtopics

import (
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// ParseStatus restores a stored discussion state. Unknown values never become a real state.
func ParseStatus(raw string) (out outcome.Of[Status, Fail]) {
	switch raw {
	case "needs_action":
		return out.Ok(StatusNeedsAction())
	case "handed_off":
		return out.Ok(StatusHandedOff())
	case "resolved":
		return out.Ok(StatusResolved())
	default:
		return out.Err(invalid{fail.NewInvalids(fail.NewInvalid(fail.NewCode("conversationtopics.status.unknown"), fail.NewPart("status")))})
	}
}

// ParseFreshness restores coverage state. Archive safety is deliberately not a value.
func ParseFreshness(raw string) (out outcome.Of[Freshness, Fail]) {
	switch raw {
	case "fresh":
		return out.Ok(FreshnessFresh())
	case "stale":
		return out.Ok(FreshnessStale())
	case "incomplete":
		return out.Ok(FreshnessIncomplete())
	case "error":
		return out.Ok(FreshnessError())
	case "unavailable":
		return out.Ok(FreshnessUnavailable())
	case "unknown":
		return out.Ok(FreshnessUnknown())
	default:
		return out.Err(invalid{fail.NewInvalids(fail.NewInvalid(fail.NewCode("conversationtopics.freshness.unknown"), fail.NewPart("freshness")))})
	}
}

// AllowsAutomatic says whether a late automatic result may replace a stored topic.
// The owner's correction and every deletion tombstone always win.
func (o Override) AllowsAutomatic(deleted Tombstone) bool {
	if o != OverrideNone() && o != OverrideUser() {
		defect.Raise("conversationtopics.Override.AllowsAutomatic", "the zero Override")
	}
	if deleted != TombstoneAbsent() && deleted != TombstonePresent() {
		defect.Raise("conversationtopics.Override.AllowsAutomatic", "the zero Tombstone")
	}
	return o == OverrideNone() && deleted == TombstoneAbsent()
}

// AutomaticStatus keeps an unverified or merely queued handoff in needs_action.
func AutomaticStatus(requested Status, evidence HandoffEvidence) Status {
	switch requested {
	case StatusNeedsAction(), StatusResolved():
		return requested
	case StatusHandedOff():
	default:
		defect.Raise("conversationtopics.AutomaticStatus", "the zero Status")
	}
	switch evidence {
	case HandoffEvidenceTodo(), HandoffEvidenceDelivered():
		return StatusHandedOff()
	case HandoffEvidenceNone(), HandoffEvidenceQueued():
		return StatusNeedsAction()
	default:
		defect.Raise("conversationtopics.AutomaticStatus", "the zero HandoffEvidence")
		return StatusNeedsAction()
	}
}

// FreshnessAfterMessage invalidates durable coverage as soon as new content arrives.
// Compatibility states stay explicit: they are not evidence of zero pending topics.
func FreshnessAfterMessage(before Freshness) Freshness {
	switch before {
	case FreshnessFresh(), FreshnessStale(), FreshnessIncomplete(), FreshnessError():
		return FreshnessStale()
	case FreshnessUnavailable(), FreshnessUnknown():
		return before
	default:
		defect.Raise("conversationtopics.FreshnessAfterMessage", "the zero Freshness")
		return FreshnessUnknown()
	}
}

// FreshnessAfterOrganization reports only what the organization attempt established.
func FreshnessAfterOrganization(result OrganizationOutcome) Freshness {
	switch result {
	case OrganizationOutcomeComplete():
		return FreshnessFresh()
	case OrganizationOutcomeIncomplete():
		return FreshnessIncomplete()
	case OrganizationOutcomeFailed():
		return FreshnessError()
	default:
		defect.Raise("conversationtopics.FreshnessAfterOrganization", "the zero OrganizationOutcome")
		return FreshnessUnknown()
	}
}
