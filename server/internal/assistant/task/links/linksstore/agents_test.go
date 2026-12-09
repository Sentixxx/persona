package linksstore

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentProjectionGovernanceOverridesMirror(t *testing.T) {
	at := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	release := at.Add(time.Minute)
	for _, mode := range []string{"confirmed", "released", "rejected", "suggested", "reference"} {
		t.Run(mode, func(t *testing.T) {
			a := db.TodoAgentRow{TodoID: "task", MachineID: "runtime-machine", SessionID: "runtime-handle", LinkedAt: at, Title: "Snapshot", Cwd: "/saved-space", Agent: "codex", Source: "spawned", Via: "computer/parent", StartError: "start failed"}
			old := a
			old.SessionID = "old-handle"
			old.ReleasedAt = &release
			meta := map[string]any{"agent_machine_id": a.MachineID, "agent_session_id": a.SessionID, "linked_at": at, "source": a.Source, "via": a.Via, "start_error": a.StartError, "agent_snapshot": a, "agent_history": []db.TodoAgentRow{old}}
			l := db.TaskLinkRow{ID: "binding", TaskID: "task", Kind: "session_tree_node", ExternalRef: "computer/durable", State: "confirmed", CreatedAt: at, UpdatedAt: release, TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkDelivery()}}
			switch mode {
			case "released":
				meta["released_at"] = release
			case "rejected":
				l.State = "rejected"
				l.RejectedAt = &release
			case "suggested":
				l.State = "suggested"
			case "reference":
				l.Role = db.TaskLinkReference()
			}
			l.MetaJSON, _ = json.Marshal(meta)
			missing := db.TodoAgentSource{TodoAgentRow: db.TodoAgentRow{TodoID: "task", MachineID: "computer", SessionID: "missing", LinkedAt: at}, NodeRef: "computer/missing"}
			input := db.TodoAgentProjection{Links: []db.TaskLinkRow{l}, Legacy: []db.TodoAgentSource{{TodoAgentRow: a, NodeRef: l.ExternalRef}, {TodoAgentRow: old, NodeRef: l.ExternalRef}, missing}, Nodes: []proto.SessionTreeNode{{MachineID: "computer", SessionID: "durable", Title: "Changed node", ResumeHandle: "newer-handle"}}}
			got, fallback, err := projectAgentRows(input)
			if err != nil || fallback != 1 || len(got) != 3 {
				t.Fatalf("agents=%+v fallback=%d err=%v", got, fallback, err)
			}
			bySession := map[string]db.TodoAgentRow{}
			for _, row := range got {
				bySession[row.SessionID] = row
			}
			if mode != "confirmed" {
				a.ReleasedAt = &release
			}
			if mode == "rejected" {
				a.DismissedAt = &release
			}
			if !reflect.DeepEqual(bySession[a.SessionID], a) || !reflect.DeepEqual(bySession[old.SessionID], old) {
				t.Fatalf("governance or snapshots changed: %+v", got)
			}
			// A stale legacy alias resolved to the same durable link cannot bypass it.
			stale := a
			stale.SessionID = "unrepresented-stale-alias"
			stale.ReleasedAt = nil
			input.Legacy = append(input.Legacy, db.TodoAgentSource{TodoAgentRow: stale, NodeRef: l.ExternalRef})
			again, count, err := projectAgentRows(input)
			if err != nil || count != 1 || !reflect.DeepEqual(got, again) {
				t.Fatalf("covered alias fell back: %+v %d %v", again, count, err)
			}
		})
	}
}

func TestAgentProjectionUsesNodeWithoutChangingRuntimeIdentity(t *testing.T) {
	at := time.Date(2020, 1, 2, 3, 4, 5, 123456789, time.UTC)
	l := db.TaskLinkRow{ID: "link", TaskID: "task", Kind: "session_tree_node", ExternalRef: "computer/durable", State: "confirmed", CreatedAt: at, UpdatedAt: at, TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkDelivery(), MetaJSON: json.RawMessage(`{"agent_session_id":"bound-handle"}`)}}
	got, count, err := projectAgentRows(db.TodoAgentProjection{Links: []db.TaskLinkRow{l}, Nodes: []proto.SessionTreeNode{{MachineID: "computer", SessionID: "durable", Title: "Live title", ResumeHandle: "newer-handle", Workspace: proto.SessionWorkspaceBinding{BaseCWD: "/work"}}}})
	if err != nil || count != 0 || len(got) != 1 || got[0].SessionID != "bound-handle" || got[0].Title != "Live title" || got[0].Cwd != "/work" || got[0].LinkedAt.Nanosecond() != 123456000 {
		t.Fatalf("projection=%+v fallback=%d err=%v", got, count, err)
	}
}

func TestAgentProjectionMalformedDisplayRetainsExecution(t *testing.T) {
	at := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, raw := range []string{`{"agent_history":"annotation"}`, `{"agent_snapshot":42}`, `{"agent_snapshot":{}}`, `{"agent_history":[null]}`, `{"source":42,"via":[],"start_error":{}}`} {
		l := db.TaskLinkRow{ID: "active", TaskID: "task", Kind: "session_tree_node", ExternalRef: "computer/active", State: "confirmed", CreatedAt: at, TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkDelivery(), MetaJSON: json.RawMessage(raw)}}
		result := (Policy{}).ProjectTodoAgents(db.TodoAgentProjection{Links: []db.TaskLinkRow{l}})
		if result.MalformedLinks != 1 || len(result.QuarantinedTasks) != 0 || len(result.Agents) != 1 || result.Agents[0].SessionID != "active" || result.Agents[0].ReleasedAt != nil || result.Agents[0].DismissedAt != nil {
			t.Fatalf("display corruption removed execution: %+v", result)
		}
	}
}

func TestAgentProjectionQuarantinesUndecodableExecution(t *testing.T) {
	for _, raw := range []string{`{"linked_at":"invalid"}`, `{"agent_session_id":42}`, `{"agent_machine_id":null}`, `null`, `[]`} {
		l := db.TaskLinkRow{ID: "bad", TaskID: "task", Kind: "session_tree_node", ExternalRef: "computer/active", State: "confirmed", TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkDelivery(), MetaJSON: json.RawMessage(raw)}}
		result := (Policy{}).ProjectTodoAgents(db.TodoAgentProjection{Links: []db.TaskLinkRow{l}, Legacy: []db.TodoAgentSource{{TodoAgentRow: db.TodoAgentRow{TodoID: "task", MachineID: "computer", SessionID: "active"}, NodeRef: l.ExternalRef}}})
		if result.MalformedLinks != 1 || len(result.QuarantinedTasks) != 1 || result.QuarantinedTasks[0] != "task" || len(result.Agents) != 0 || len(result.Unresolved) != 0 {
			t.Fatalf("undecodable execution vanished or used fallback: %+v", result)
		}
	}
}

func TestAgentProjectionScopedExecutionOwners(t *testing.T) {
	at := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	legacy := db.TodoAgentSource{TodoAgentRow: db.TodoAgentRow{TodoID: "fallback", MachineID: "computer", SessionID: "alias", LinkedAt: at}, NodeRef: "computer/durable"}
	for _, malformed := range []bool{false, true} {
		owner := db.TodoNodeExecution{TaskID: "governed", NodeRef: legacy.NodeRef, LinkedAt: at, Valid: !malformed, Active: !malformed, Quarantined: malformed}
		result := (Policy{}).ProjectTodoAgents(db.TodoAgentProjection{Legacy: []db.TodoAgentSource{legacy}, Owners: []db.TodoNodeExecution{owner}})
		if len(result.Agents) != 1 || result.Agents[0].ReleasedAt == nil || result.Agents[0].TodoID != "fallback" || len(result.QuarantinedTasks) != 0 {
			t.Fatalf("scoped fallback stole external execution owner: %+v", result)
		}
	}
}

// Valid fixtures must complete projection without skips or unresolved identities.
func projectAgentRows(input db.TodoAgentProjection) ([]db.TodoAgentRow, int, error) {
	result := (Policy{}).ProjectTodoAgents(input)
	if result.MalformedLinks != 0 || len(result.Unresolved) != 0 {
		return result.Agents, result.Fallbacks, errors.New("valid fixture was skipped or unresolved")
	}
	return result.Agents, result.Fallbacks, nil
}

func TestAgentProjectionMissingLinkCannotCompeteWithGovernedOwner(t *testing.T) {
	at := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	l := db.TaskLinkRow{ID: "link", TaskID: "current", Kind: "session_tree_node", ExternalRef: "computer/durable", State: "confirmed", CreatedAt: at, UpdatedAt: at, TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkDelivery(), MetaJSON: json.RawMessage(`{}`)}}
	legacy := db.TodoAgentSource{TodoAgentRow: db.TodoAgentRow{TodoID: "missing", MachineID: "computer", SessionID: "old-handle", LinkedAt: at}, NodeRef: l.ExternalRef}
	got, count, err := projectAgentRows(db.TodoAgentProjection{Links: []db.TaskLinkRow{l}, Legacy: []db.TodoAgentSource{legacy}})
	if err != nil || count != 1 || len(got) != 2 {
		t.Fatalf("agents=%+v fallback=%d err=%v", got, count, err)
	}
	for _, a := range got {
		if a.TodoID == "missing" && a.ReleasedAt == nil {
			t.Fatal("fallback competed with governed owner")
		}
	}
}

func TestAgentProjectionDistinguishesRemovedAndRetainedHistory(t *testing.T) {
	at := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	row := db.TodoAgentRow{TodoID: "task", MachineID: "computer", SessionID: "current", LinkedAt: at, ReleasedAt: &at, DismissedAt: &at, Title: "Retained", Source: "space", Via: "computer/old"}
	history := row
	history.SessionID = "removed-alias"
	kept := row
	kept.SessionID = "kept-alias"
	l := db.TaskLinkRow{ID: "link", TaskID: "task", Kind: "session_tree_node", ExternalRef: "computer/durable", State: "rejected", CreatedAt: at, UpdatedAt: at, TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkDelivery()}}
	l.MetaJSON, _ = json.Marshal(map[string]any{"agent_machine_id": row.MachineID, "agent_session_id": row.SessionID, "linked_at": at, "released_at": at, "dismissed_at": at, "source": row.Source, "via": row.Via,
		"agent_snapshot": db.TodoAgentSnapshot{TodoAgentRow: row, ProjectionRemoved: true}, "agent_history": []db.TodoAgentSnapshot{{TodoAgentRow: history, ProjectionRemoved: true}, {TodoAgentRow: kept}}})
	before := string(l.MetaJSON)
	// A retired alias may no longer resolve through the node's current handle. A
	// stale legacy row still cannot override its stored omission marker.
	got, fallback, err := projectAgentRows(db.TodoAgentProjection{Links: []db.TaskLinkRow{l}, Legacy: []db.TodoAgentSource{{TodoAgentRow: history, NodeRef: "computer/removed-alias"}}})
	if err != nil || fallback != 0 || len(got) != 1 || !reflect.DeepEqual(got[0], kept) {
		t.Fatalf("removed and retained histories confused: %+v fallback=%d err=%v", got, fallback, err)
	}
	if string(l.MetaJSON) != before {
		t.Fatal("read discarded retained history")
	}
}

func TestAgentProjectionPreservesLegacySequenceForTiedTimestamps(t *testing.T) {
	at := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	var input db.TodoAgentProjection
	for _, sid := range []string{"z-last-lexically", "a-first-lexically"} {
		a := db.TodoAgentRow{TodoID: "task", MachineID: "computer", SessionID: sid, LinkedAt: at}
		meta, _ := json.Marshal(map[string]any{"agent_snapshot": a})
		input.Links = append(input.Links, db.TaskLinkRow{ID: sid, TaskID: "task", Kind: "session_tree_node", ExternalRef: "computer/" + sid, State: "confirmed", CreatedAt: at, TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkDelivery(), MetaJSON: meta}})
		input.Legacy = append(input.Legacy, db.TodoAgentSource{TodoAgentRow: a})
	}
	// Link query order is deliberately different from the original reader's order.
	input.Links[0], input.Links[1] = input.Links[1], input.Links[0]
	result := (Policy{}).ProjectTodoAgents(input)
	if result.MalformedLinks != 0 || len(result.Unresolved) != 0 || len(result.Agents) != 2 || result.Agents[0].SessionID != "z-last-lexically" {
		t.Fatalf("tie order changed: %+v", result)
	}
}
