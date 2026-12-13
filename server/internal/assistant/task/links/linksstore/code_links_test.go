package linksstore

import (
	"slices"
	"testing"

	w "github.com/nwverse/persona/server/internal/assistantwire"
)

func TestProjectTaskLinksKeepsCodeIdentityAndDelivery(t *testing.T) {
	const repo = "https://github.com/example/project"
	const pr = repo + "/pull/12"
	const doc = "https://example.com/notes"
	got := projectTaskLinks([]w.TaskLinkRecord{
		{ID: "review", Kind: "github_pr", ExternalRef: "inbox:review", Role: w.TaskLinkRoleContext, URL: pr + "#review", Label: "Publish the release"},
		{ID: "issue", Kind: "github_issue", ExternalRef: "example/project#12", Role: w.TaskLinkRoleReference, URL: repo + "/issues/12"},
		{ID: "delivery", Kind: "github_pr", ExternalRef: "example/project#12", Role: w.TaskLinkRoleDelivery, URL: pr, Label: "example/project#12", DeliveryState: "merged"},
		{ID: "conflict", Kind: "github_pr", ExternalRef: "legacy:conflict", Role: w.TaskLinkRoleContext, URL: pr, Meta: w.TaskLinkMetadata(`{"inbox_item_id":"conflict"}`)},
		{ID: "note-1", Kind: "web", ExternalRef: "inbox:note-1", Role: w.TaskLinkRoleContext, URL: doc},
		{ID: "note-2", Kind: "web", ExternalRef: "inbox:note-2", Role: w.TaskLinkRoleContext, URL: doc},
	})
	var ids []w.TaskLinkID
	for _, link := range got {
		ids = append(ids, link.ID)
	}
	if !slices.Equal(ids, []w.TaskLinkID{"delivery", "issue", "note-1", "note-2"}) {
		t.Fatalf("projected link IDs = %v", ids)
	}
	if link := got[0]; link.Role != w.TaskLinkRoleDelivery || link.DeliveryState != "merged" || link.Label != "Publish the release" ||
		!slices.Equal(link.InboxItemIDs, []w.ExternalInboxItemID{"conflict", "review"}) {
		t.Fatalf("projected delivery link = %+v", link)
	}
}

func TestForwardedCodeLinksProjectOnce(t *testing.T) {
	for _, tc := range []struct {
		name, url, notificationURL string
		provider                   w.ExternalProvider
		withDelivery               bool
	}{
		{"github-pr", "https://github.com/example/project/pull/12", "https://www.github.com/Example/Project/pull/12/files#diff-1", "github", true},
		{"github-issue", "https://github.com/example/project/issues/12", "https://github.com/Example/Project/issues/12/?tab=activity#comment-1", "github", false},
		{"gitlab-mr", "https://gitlab.com/example/team/project/-/merge_requests/12", "https://gitlab.com/example/team/project/merge_requests/12/diffs#note-1", "gitlab", false},
		{"gitlab-issue", "https://gitlab.com/example/team/project/-/issues/12", "https://gitlab.com/example/team/project/issues/12#note-1", "gitlab", false},
	} {
		t.Run(tc.name, func(t *testing.T) {

			records := []w.TaskLinkRecord{
				{ID: "first", Kind: "inbox_item", ExternalRef: "event-1", URL: tc.notificationURL, Label: "Publish the release", State: "confirmed"},
				{ID: "second", Kind: "inbox_item", ExternalRef: "event-2", URL: tc.url, State: "confirmed"},
				{ID: "node", Kind: "session_tree_node", ExternalRef: "box/session", URL: tc.url},
				{ID: "rejected", Kind: "inbox_item", ExternalRef: "rejected", URL: tc.url, State: "rejected"},
			}
			if tc.withDelivery {
				records = append(records, w.TaskLinkRecord{ID: "delivery", Kind: "github_pr", URL: tc.url, Role: w.TaskLinkRoleDelivery})
			}
			got := projectTaskLinks(records)
			if len(got) != 3 || got[0].URL != tc.url || got[0].Label != "Publish the release" || !slices.Equal(got[0].InboxItemIDs, []w.ExternalInboxItemID{"event-1", "event-2"}) ||
				got[1].ID != "node" || got[2].ID != "rejected" || tc.withDelivery && got[0].ID != "delivery" || records[0].URL != tc.notificationURL {
				t.Fatalf("projected links = %+v, records = %+v", got, records)
			}
		})
	}
}
