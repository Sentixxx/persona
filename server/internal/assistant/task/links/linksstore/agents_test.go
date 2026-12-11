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

func TestAgentProjectionGovernanceAndSnapshots(t *testing.T) {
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
			input := db.TodoAgentProjection{Links: []db.TaskLinkRow{l}, Nodes: []proto.SessionTreeNode{{MachineID: "computer", SessionID: "durable", Title: "Changed node", ResumeHandle: "newer-handle"}}}
			got, err := projectAgentRows(input)
			if err != nil || len(got) != 2 {
				t.Fatalf("agents=%+v err=%v", got, err)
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

		})
	}
}

func TestAgentProjectionUsesNodeWithoutChangingRuntimeIdentity(t *testing.T) {
	at := time.Date(2020, 1, 2, 3, 4, 5, 123456789, time.UTC)
	l := db.TaskLinkRow{ID: "link", TaskID: "task", Kind: "session_tree_node", ExternalRef: "computer/durable", State: "confirmed", CreatedAt: at, UpdatedAt: at, TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkDelivery(), MetaJSON: json.RawMessage(`{"agent_session_id":"bound-handle"}`)}}
	got, err := projectAgentRows(db.TodoAgentProjection{Links: []db.TaskLinkRow{l}, Nodes: []proto.SessionTreeNode{{MachineID: "computer", SessionID: "durable", Title: "Live title", ResumeHandle: "newer-handle", Workspace: proto.SessionWorkspaceBinding{BaseCWD: "/work"}}}})
	if err != nil || len(got) != 1 || got[0].SessionID != "bound-handle" || got[0].Title != "Live title" || got[0].Cwd != "/work" || got[0].LinkedAt.Nanosecond() != 123456000 {
		t.Fatalf("projection=%+v err=%v", got, err)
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
		result := (Policy{}).ProjectTodoAgents(db.TodoAgentProjection{Links: []db.TaskLinkRow{l}})
		if result.MalformedLinks != 1 || len(result.QuarantinedTasks) != 1 || result.QuarantinedTasks[0] != "task" || len(result.Agents) != 0 {
			t.Fatalf("undecodable execution escaped quarantine: %+v", result)
		}
	}
}

// Valid fixtures must complete projection without degraded records.
func projectAgentRows(input db.TodoAgentProjection) ([]db.TodoAgentRow, error) {
	result := (Policy{}).ProjectTodoAgents(input)
	if result.MalformedLinks != 0 {
		return result.Agents, errors.New("valid fixture was skipped or degraded")
	}
	return result.Agents, nil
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
	got, err := projectAgentRows(db.TodoAgentProjection{Links: []db.TaskLinkRow{l}})
	if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], kept) {
		t.Fatalf("removed and retained histories confused: %+v err=%v", got, err)
	}
	if string(l.MetaJSON) != before {
		t.Fatal("read discarded retained history")
	}
}

func TestAgentProjectionPreservesInputSequenceForTiedTimestamps(t *testing.T) {
	at := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	var input db.TodoAgentProjection
	for _, sid := range []string{"z-last-lexically", "a-first-lexically"} {
		a := db.TodoAgentRow{TodoID: "task", MachineID: "computer", SessionID: sid, LinkedAt: at}
		meta, _ := json.Marshal(map[string]any{"agent_snapshot": a})
		input.Links = append(input.Links, db.TaskLinkRow{ID: sid, TaskID: "task", Kind: "session_tree_node", ExternalRef: "computer/" + sid, State: "confirmed", CreatedAt: at, TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkDelivery(), MetaJSON: meta}})
	}
	result := (Policy{}).ProjectTodoAgents(input)
	if result.MalformedLinks != 0 || len(result.Agents) != 2 || result.Agents[0].SessionID != "z-last-lexically" {
		t.Fatalf("tie order changed: %+v", result)
	}
}
