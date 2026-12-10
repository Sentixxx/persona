package linksstore

import (
	"context"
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
	return links, nil
}
