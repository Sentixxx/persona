package linksstore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// Host is the transaction-bound persistence port for execution bindings. The caller
// owns the transaction, including node creation and the agent snapshot.
type Host interface {
	ResolveNode(context.Context, sessiontree.NodeKey, db.TodoAgentRow) (sessiontree.NodeKey, error)
	Lookup(context.Context, string, string, string) (db.TaskLinkRow, error)
	SaveBinding(context.Context, db.TaskLinkRow, db.TodoAgentRow, bool) error
	NewLinkID() string
	BindingTime() time.Time
}

// SyncTodoNodeBinding is the database callback shared by dispatch and membership changes. Registration is automatic even though its provenance is binding.
func (Policy) SyncTodoNodeBinding(ctx context.Context, host db.TodoNodeBindingStore, key sessiontree.NodeKey, source db.TodoAgentRow, automatic bool) error {
	if source.ReleasedAt != nil || source.DismissedAt != nil {
		return unbindTodoNode(ctx, host, source.TodoID, key, db.TaskLinkDelivery(), source)
	}
	return bindTodoNode(ctx, host, source.TodoID, key, db.TaskLinkDelivery(), source, automatic)
}

func bindTodoNode(ctx context.Context, host Host, todoID string, key sessiontree.NodeKey, role db.TaskLinkRole, source db.TodoAgentRow, automatic bool) error {
	return writeTodoNode(ctx, host, todoID, key, role, source, automatic)
}

// Unbinding retains the row and its original rejection time. A dismissal is an
// owner rejection; releasing work alone keeps a confirmed historical association.
func unbindTodoNode(ctx context.Context, host Host, todoID string, key sessiontree.NodeKey, role db.TaskLinkRole, source db.TodoAgentRow) error {
	return writeTodoNode(ctx, host, todoID, key, role, source, true)
}

func writeTodoNode(ctx context.Context, host Host, todoID string, key sessiontree.NodeKey, role db.TaskLinkRole, source db.TodoAgentRow, automatic bool) error {
	key, err := host.ResolveNode(ctx, key, source)
	if err != nil {
		return err
	}
	ref := db.SessionTreeTodoLinkRef(key.MachineID, key.SessionID)
	link, err := host.Lookup(ctx, todoID, "session_tree_node", ref)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	at := host.BindingTime()
	if source.ReleasedAt != nil {
		at = *source.ReleasedAt
	}
	if source.DismissedAt != nil {
		at = *source.DismissedAt
	}
	if at.IsZero() {
		return errors.New("execution binding requires a timestamp")
	}
	if errors.Is(err, pgx.ErrNoRows) {
		link = db.TaskLinkRow{ID: host.NewLinkID(), TaskID: todoID, Kind: "session_tree_node", ExternalRef: ref, CreatedAt: at}
	}
	meta := make(map[string]json.RawMessage)
	if len(link.MetaJSON) != 0 {
		if err := json.Unmarshal(link.MetaJSON, &meta); err != nil {
			return err
		}
	}
	if meta == nil {
		meta = make(map[string]json.RawMessage)
	}
	// Keep unrelated link metadata, including annotations from older peers.
	for name, value := range map[string]any{
		"linked_at": source.LinkedAt, "released_at": source.ReleasedAt,
		"source": source.Source, "via": source.Via, "start_error": source.StartError,
		"dismissed_at": source.DismissedAt, "agent_machine_id": source.MachineID,
		"agent_session_id": source.SessionID,
	} {
		if (name == "released_at" && source.ReleasedAt == nil) || (name == "dismissed_at" && source.DismissedAt == nil) {
			delete(meta, name)
			continue
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		meta[name] = encoded
	}
	link.MetaJSON, err = json.Marshal(meta)
	if err != nil {
		return err
	}
	link.Role, link.SourceKind, link.UpdatedAt = role, "binding", at.UTC()
	if source.Title != "" {
		link.Label = source.Title
	}
	return host.SaveBinding(ctx, link, source, automatic)
}
