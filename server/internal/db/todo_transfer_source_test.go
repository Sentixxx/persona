package db

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestExplicitTransferSourceRoundTripAndLegacyRead(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	for _, source := range []string{"explicit", "explicit_transfer"} {
		if err := d.CreateTodo(ctx, TodoRow{ID: source, Title: "Transferred task", Origin: "main0001", DirectionID: "lead0001", CreatedAt: at, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
		if err := d.PutTodoSupervision(ctx, TodoSupervisionRow{TodoID: source, Supervisor: "lead0001", SupervisorSource: source, DoneWhen: []string{"checks pass"}, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := d.ListTodoSupervision(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatalf("read transfer provenance: %+v %v", rows, err)
	}
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil || row.Supervisor != "lead0001" || row.SupervisorSource != row.TodoID || len(row.DoneWhen) != 1 || row.DoneWhen[0] != "checks pass" || !strings.Contains(string(raw), `"supervisor_source":"`+row.TodoID+`"`) {
			t.Fatalf("legacy/new source changed assignment: %+v %s %v", row, raw, err)
		}
	}
	prior := TodoSupervisionRow{TodoID: "explicit", Supervisor: "lead0001", UpdatedAt: at}
	if err := d.Transaction(ctx, func(tx pgx.Tx) error {
		changed, err := TransferTodoSupervisionTx(ctx, tx, prior, "lead0002", at.Add(time.Second))
		if err == nil && !changed {
			t.Fatal("transactional transfer did not update its expected ledger")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rows, err = d.ListTodoSupervision(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatalf("read transferred ledger: %+v %v", rows, err)
	}
	for _, row := range rows {
		want := "lead0001"
		if row.TodoID == "explicit" {
			want = "lead0002"
		}
		if row.Supervisor != want || row.SupervisorSource != "explicit_transfer" || len(row.DoneWhen) != 1 || row.DoneWhen[0] != "checks pass" {
			t.Fatalf("transfer changed more than assignment/source: %+v", row)
		}
	}
	if err := d.Transaction(ctx, func(tx pgx.Tx) error {
		changed, err := TransferTodoSupervisionTx(ctx, tx, prior, "lead0002", at.Add(2*time.Second))
		if changed {
			t.Fatal("stale transfer changed the ledger")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
