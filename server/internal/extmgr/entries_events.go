package extmgr

import (
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func init() {
	onAssistantEvent(assistantwire.EventAssistantEntriesChanged, func(h *Manager, raw json.RawMessage) {
		var p assistantwire.AssistantEntriesChanged
		if json.Unmarshal(raw, &p) != nil || p.ID == "" || p.RecordID == "" {
			return
		}
		switch p.Status {
		case "wrong":
		case "active", "superseded": // managed rulebook writes only
			if p.Rulebook == "" {
				return
			}
		default:
			return
		}
		if h.extensions.todoWanted(assistantwire.EventAssistantEntriesChanged) {
			payload := map[string]any{"id": p.ID, "record_id": p.RecordID, "status": p.Status}
			if p.Rulebook != "" {
				payload["rulebook"] = p.Rulebook
			}
			h.extensions.queueOn(&h.extensions.events, extensionNotice{topic: assistantwire.EventAssistantEntriesChanged, entryPersonal: p.Personal, payload: payload})
		}
	})
}
