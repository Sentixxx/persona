package linkstest

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// MalformedWakeCases includes a positive send control, each membership-dependent
// hold, and an identity quarantine with other healthy agents still on the task.
func MalformedWakeCases() []string {
	return []string{"open", "held/history", "held/snapshot", "parked", "completed", "quarantined"}
}

// PrepareMalformedWake uses exactly the active-link read-contract fixture. The
// wake is persisted separately so restoring it cannot repair corrupt metadata.
func PrepareMalformedWake(t *testing.T, d *db.DB, mode string, turn time.Time) (db.SessionWork, string) {
	t.Helper()
	PrepareAgentReads(t, d)
	ctx := t.Context()
	bad := `{"agent_history":"old annotation"}`
	why := ""
	state, reviews := "", `[]`
	switch mode {
	case "held/history", "held/snapshot":
		state, reviews = "needs_user", `[{"owner_response":"not_what_i_asked","hold_released":false}]`
		why = "held: the owner said this task is not what they asked"
		if mode == "held/snapshot" {
			bad = `{"agent_snapshot":"old annotation"}`
		}
	case "parked":
		state, reviews = "parked", `[{"verdict":"parked"}]`
		why = "held: its task is parked"
	case "completed":
		done := true
		if _, err := d.UpdateTodo(ctx, AgentReadTask, nil, nil, &done, time.Now()); err != nil {
			t.Fatal(err)
		}
		why = "task done"
	case "quarantined":
		bad, why = `{"agent_session_id":42}`, "todo state unavailable"
	}
	if err := d.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: AgentReadTask, Supervisor: "conv1", State: state, Reviews: json.RawMessage(reviews), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := d.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE task_links SET meta_json=meta_json||$1::jsonb
 WHERE task_id=$2 AND kind='session_tree_node' AND external_ref='server/active'`, bad, AgentReadTask)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	due := time.Now().Add(-time.Minute)
	e := db.SessionWork{MachineID: "server", SessionID: "active", TurnAt: turn, WakeAt: &due}
	e.Work.Phase, e.Work.On, e.Work.WakeAt = proto.WorkBlocked, proto.WaitTransient, &due
	if err := d.PutSessionWork(ctx, e); err != nil {
		t.Fatal(err)
	}
	return e, why
}
