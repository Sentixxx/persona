package linksstore

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type bindingHost struct {
	existing  db.TaskLinkRow
	saved     db.TaskLinkRow
	automatic bool
	now       time.Time
}

func (h *bindingHost) BindingTime() time.Time { return h.now }
func (*bindingHost) NewLinkID() string        { return "new-link" }
func (*bindingHost) ResolveNode(context.Context, sessiontree.NodeKey, db.TodoAgentRow) (sessiontree.NodeKey, error) {
	return sessiontree.NodeKey{MachineID: "computer", SessionID: "durable-node"}, nil
}
func (h *bindingHost) Lookup(_ context.Context, taskID, kind, ref string) (db.TaskLinkRow, error) {
	if taskID != h.existing.TaskID || kind != h.existing.Kind || ref != h.existing.ExternalRef {
		return db.TaskLinkRow{}, errors.New("binding did not use the persistent node key")
	}
	return h.existing, nil
}
func (h *bindingHost) SaveBinding(_ context.Context, link db.TaskLinkRow, _ db.TodoAgentRow, automatic bool) error {
	h.saved, h.automatic = link, automatic
	return nil
}

func TestBindingKeepsProvenanceAndAnnotationsAcrossRelease(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	h := &bindingHost{now: at.Add(time.Hour), existing: db.TaskLinkRow{
		ID: "existing-link", TaskID: "todo", Kind: "session_tree_node", ExternalRef: "computer/durable-node", CreatedAt: at,
		TaskLinkAttributes: db.TaskLinkAttributes{MetaJSON: json.RawMessage(`{"annotation":{"keep":true},"released_at":"2026-11-01T00:00:00Z","dismissed_at":"2026-11-01T00:00:00Z"}`)},
	}}
	source := db.TodoAgentRow{TodoID: "todo", MachineID: "runtime-computer", SessionID: "live-handle", LinkedAt: at, Title: "Work", Source: "spawned", Via: "computer/parent", StartError: "failed start"}
	key := sessiontree.NodeKey{MachineID: source.MachineID, SessionID: source.SessionID}
	if err := bindTodoNode(t.Context(), h, "todo", key, db.TaskLinkDelivery(), source, false); err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	if err := json.Unmarshal(h.saved.MetaJSON, &meta); err != nil {
		t.Fatal(err)
	}
	if h.saved.ID != "existing-link" || h.saved.SourceKind != "binding" || h.saved.Role != db.TaskLinkDelivery() || h.automatic || !h.saved.UpdatedAt.Equal(h.now) {
		t.Fatalf("binding lost identity, authority, role, or clock: %+v, automatic=%v", h.saved, h.automatic)
	}
	if meta["annotation"] == nil || meta["released_at"] != nil || meta["dismissed_at"] != nil || meta["source"] != "spawned" || meta["via"] != "computer/parent" || meta["start_error"] != "failed start" || meta["agent_session_id"] != "live-handle" {
		t.Fatalf("binding metadata=%s", h.saved.MetaJSON)
	}
	h.existing = h.saved
	released := at.Add(2 * time.Hour)
	source.ReleasedAt, source.DismissedAt = &released, &released
	if err := unbindTodoNode(t.Context(), h, "todo", key, db.TaskLinkDelivery(), source); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(h.saved.MetaJSON, &meta); err != nil {
		t.Fatal(err)
	}
	if meta["released_at"] != released.Format(time.RFC3339) || meta["dismissed_at"] != released.Format(time.RFC3339) || meta["annotation"] == nil || !h.automatic {
		t.Fatalf("release lost history or automatic authority: %s, automatic=%v", h.saved.MetaJSON, h.automatic)
	}
}
