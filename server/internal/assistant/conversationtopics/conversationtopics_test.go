package conversationtopics_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/conversationtopics"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
)

func TestAutomaticOrganizationNeverOverridesTheOwnerOrResurrectsATombstone(t *testing.T) {
	for _, tc := range []struct {
		name     string
		override conversationtopics.Override
		deleted  conversationtopics.Tombstone
	}{
		{name: "owner resolved", override: conversationtopics.OverrideUser(), deleted: conversationtopics.TombstoneAbsent()},
		{name: "owner reopened", override: conversationtopics.OverrideUser(), deleted: conversationtopics.TombstoneAbsent()},
		{name: "owner deleted", override: conversationtopics.OverrideNone(), deleted: conversationtopics.TombstonePresent()},
		{name: "owner edited and deleted", override: conversationtopics.OverrideUser(), deleted: conversationtopics.TombstonePresent()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.override.AllowsAutomatic(tc.deleted) {
				t.Fatal("a late automatic write was allowed to replace an owner decision or deletion tombstone")
			}
		})
	}
	if !conversationtopics.OverrideNone().AllowsAutomatic(conversationtopics.TombstoneAbsent()) {
		t.Fatal("an untouched automatic topic must remain incrementally writable")
	}
}

func TestConversationTopicsQueuedHandoffIsNotHandedOff(t *testing.T) {
	for _, evidence := range []conversationtopics.HandoffEvidence{
		conversationtopics.HandoffEvidenceNone(),
		conversationtopics.HandoffEvidenceQueued(),
	} {
		if got := conversationtopics.AutomaticStatus(conversationtopics.StatusHandedOff(), evidence); got != conversationtopics.StatusNeedsAction() {
			t.Fatalf("unverified handoff became %v; it must remain needs_action", got)
		}
	}
	for _, evidence := range []conversationtopics.HandoffEvidence{
		conversationtopics.HandoffEvidenceTodo(),
		conversationtopics.HandoffEvidenceDelivered(),
	} {
		if got := conversationtopics.AutomaticStatus(conversationtopics.StatusHandedOff(), evidence); got != conversationtopics.StatusHandedOff() {
			t.Fatalf("verified handoff became %v", got)
		}
	}
	if got := conversationtopics.AutomaticStatus(conversationtopics.StatusResolved(), conversationtopics.HandoffEvidenceNone()); got != conversationtopics.StatusResolved() {
		t.Fatal("handoff evidence changed an unrelated resolved state")
	}
}

func TestConversationTopicsNewMessageImmediatelyMarksCoverageStale(t *testing.T) {
	for _, before := range []conversationtopics.Freshness{
		conversationtopics.FreshnessFresh(),
		conversationtopics.FreshnessStale(),
		conversationtopics.FreshnessIncomplete(),
		conversationtopics.FreshnessError(),
	} {
		if got := conversationtopics.FreshnessAfterMessage(before); got != conversationtopics.FreshnessStale() {
			t.Fatalf("new content left coverage %v, want stale", got)
		}
	}
}

func TestConversationTopicsOrganizationOutcomeIsHonest(t *testing.T) {
	for _, tc := range []struct {
		outcome conversationtopics.OrganizationOutcome
		want    conversationtopics.Freshness
	}{
		{outcome: conversationtopics.OrganizationOutcomeComplete(), want: conversationtopics.FreshnessFresh()},
		{outcome: conversationtopics.OrganizationOutcomeIncomplete(), want: conversationtopics.FreshnessIncomplete()},
		{outcome: conversationtopics.OrganizationOutcomeFailed(), want: conversationtopics.FreshnessError()},
	} {
		if got := conversationtopics.FreshnessAfterOrganization(tc.outcome); got != tc.want {
			t.Fatalf("organization outcome produced %v, want %v", got, tc.want)
		}
	}
}

func TestConversationTopicsClosedSetsRefuseUnknownStoredValues(t *testing.T) {
	if got := domaintest.Fails(t, conversationtopics.ParseStatus("done")); got != "invalid conversationtopics.status.unknown status" {
		t.Fatalf("unexpected status failure %q", got)
	}
	if got := domaintest.Fails(t, conversationtopics.ParseFreshness("safe_to_archive")); got != "invalid conversationtopics.freshness.unknown freshness" {
		t.Fatalf("unexpected freshness failure %q", got)
	}
}

func TestConversationTopicsVersionIsPositiveAndBounded(t *testing.T) {
	for _, raw := range []int64{0, -1, 9007199254740991} {
		if conversationtopics.ParseVersion(raw).IsOk() {
			t.Fatalf("version %d was accepted", raw)
		}
	}
	got := domaintest.Ok(t, conversationtopics.ParseVersion(1))
	var zero conversationtopics.Version
	if got == zero {
		t.Fatal("ParseVersion returned the zero version")
	}
}
