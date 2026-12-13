package linksstore

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// LinkRecord fills the existing task-link wire contract.
func LinkRecord(l db.TaskLinkRow) assistantwire.TaskLinkRecord {
	return assistantwire.TaskLinkRecord{
		State: assistantwire.TaskLinkState(l.State), SourceKind: assistantwire.TaskLinkSourceKind(l.SourceKind),
		Confidence: assistantwire.TaskLinkConfidence(l.Confidence), RejectedAt: l.RejectedAt,
		ID: assistantwire.TaskLinkID(l.ID), Kind: assistantwire.TaskLinkKind(l.Kind), ExternalRef: l.ExternalRef, SourceExtension: l.SourceExtension,
		Role: assistantwire.TaskLinkRole(l.Role.String()), DeliveryState: assistantwire.TaskLinkDeliveryState(l.DeliveryState), Label: l.Label, URL: l.URL,
		Meta: assistantwire.TaskLinkMetadata(l.MetaJSON), CreatedAt: l.CreatedAt, UpdatedAt: l.UpdatedAt,
	}
}

// ListForTask returns the task's visible links in the existing wire contract.
func ListForTask(ctx context.Context, st db.TaskLinkStore, id string) ([]assistantwire.TaskLinkRecord, error) {
	rows, err := st.ListForTask(ctx, id, nil)
	if err != nil {
		return nil, err
	}
	links := make([]assistantwire.TaskLinkRecord, 0, len(rows))
	for _, row := range rows {
		links = append(links, LinkRecord(row))
	}
	return projectTaskLinks(links), nil
}

type taskCodeLinkGroup struct {
	index        int
	label        string
	inboxItemIDs map[assistantwire.ExternalInboxItemID]struct{}
}

// The code object is shown once. Its individual Inbox associations remain available to the Inbox workflow.
func projectTaskLinks(records []assistantwire.TaskLinkRecord) []assistantwire.TaskLinkRecord {
	out := make([]assistantwire.TaskLinkRecord, 0, len(records))
	byCodeURL := map[string]*taskCodeLinkGroup{}

	for _, link := range records {
		if link.Kind == "session_tree_node" || link.Kind == "external_binding" || link.State != "" && link.State != assistantwire.TaskLinkStateConfirmed {
			out = append(out, link)
			continue
		}
		if canonical, _, ok := repository.NormalizeTaskLinkURL(link.URL); ok {
			inboxID := taskLinkInboxItemID(link)
			link.URL = canonical
			group := byCodeURL[canonical]
			if group == nil {
				group = &taskCodeLinkGroup{index: len(out)}
				byCodeURL[canonical] = group
				out = append(out, link)
			} else if preferTaskCodeLink(link, out[group.index]) {
				out[group.index] = link
			}
			if group.label == "" {
				group.label = descriptiveTaskCodeLabel(link)
			}
			if inboxID != "" {
				if group.inboxItemIDs == nil {
					group.inboxItemIDs = map[assistantwire.ExternalInboxItemID]struct{}{}
				}
				group.inboxItemIDs[inboxID] = struct{}{}
			}
			continue
		}
		out = append(out, link)
	}
	for _, group := range byCodeURL {
		link := &out[group.index]
		if group.label != "" && descriptiveTaskCodeLabel(*link) == "" {
			link.Label = group.label
		}
		if len(group.inboxItemIDs) == 0 {
			continue
		}
		_, includesPrimary := group.inboxItemIDs[taskLinkInboxItemID(*link)]
		if len(group.inboxItemIDs) > 1 || !includesPrimary {
			link.InboxItemIDs = slices.Sorted(maps.Keys(group.inboxItemIDs))
		}
	}
	return out
}

func taskLinkInboxItemID(link assistantwire.TaskLinkRecord) assistantwire.ExternalInboxItemID {
	if link.Kind == "inbox_item" {
		return assistantwire.ExternalInboxItemID(strings.TrimSpace(link.ExternalRef))
	}
	if id, ok := strings.CutPrefix(link.ExternalRef, "inbox:"); ok && strings.TrimSpace(id) != "" {
		return assistantwire.ExternalInboxItemID(strings.TrimSpace(id))
	}
	if len(link.Meta) == 0 {
		return ""
	}
	var meta struct {
		InboxItemID string `json:"inbox_item_id"`
	}
	_ = json.Unmarshal(link.Meta, &meta)
	return assistantwire.ExternalInboxItemID(strings.TrimSpace(meta.InboxItemID))
}

func preferTaskCodeLink(candidate, current assistantwire.TaskLinkRecord) bool {
	if delivery := candidate.Role == assistantwire.TaskLinkRoleDelivery; delivery != (current.Role == assistantwire.TaskLinkRoleDelivery) {
		return delivery
	}
	if (candidate.DeliveryState != "") != (current.DeliveryState != "") {
		return candidate.DeliveryState != ""
	}
	// Keep the saved link's edit target when an Inbox event can only supply its title.
	if candidateInbox, currentInbox := taskLinkInboxItemID(candidate) != "", taskLinkInboxItemID(current) != ""; candidateInbox != currentInbox {
		return !candidateInbox
	}
	return descriptiveTaskCodeLabel(candidate) != "" && descriptiveTaskCodeLabel(current) == ""
}

func descriptiveTaskCodeLabel(link assistantwire.TaskLinkRecord) string {
	label := strings.TrimSpace(link.Label)
	if strings.EqualFold(label, link.ExternalRef) || strings.EqualFold(label, string(link.Kind)) {
		return ""
	}
	switch strings.ToLower(label) {
	case "github", "gitlab", "git", "repository", "pr", "mr", "pull request", "merge request", "issue":
		return ""
	}
	return label
}
