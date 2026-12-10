package linksstore

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// GovernLink applies an explicit command, including revival of a tombstone,
// after checking task ownership and the existing restriction on managed links.
func GovernLink(ctx context.Context, st db.TaskLinkStore, task, id string, confirm bool, at time.Time) (db.TaskLinkRow, error) {
	row, err := st.GetLinkIncludingRejected(ctx, id)
	if err != nil {
		return row, err
	}
	if row.TaskID != task {
		return row, pgx.ErrNoRows
	}
	if row.Kind == personalTodoLinkKind {
		return row, errTaskLinkManaged
	}
	if confirm {
		return st.ConfirmLink(ctx, task, id, at)
	}
	return st.RejectLink(ctx, task, id, at)
}

// WriteGovernance uses the same membership-aware transaction as generic edits.
// Repeated reject preserves the tombstone; only an owner confirm may revive it.
func WriteGovernance(w http.ResponseWriter, r *http.Request, write func(func(db.TaskLinkStore) (db.TaskLinkRow, error)) (db.TaskLinkRow, error), task string) {
	row, err := write(func(st db.TaskLinkStore) (db.TaskLinkRow, error) {
		return GovernLink(r.Context(), st, task, r.PathValue("lid"), r.Pattern == assistantwire.RouteTaskConfirmLink, time.Now().UTC())
	})
	if err != nil {
		WriteError(w, err)
		return
	}
	apierr.WriteJSON(w, assistantwire.TaskLinkReply{Link: LinkRecord(row)})
}
