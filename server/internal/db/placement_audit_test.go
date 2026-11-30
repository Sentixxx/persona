package db

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestPlacementAuditQueryFiltersSinceAndLimit(t *testing.T) {
	d, ctx := open(t), context.Background()
	now := time.Now().UTC()
	decision := func(action string, at time.Time) json.RawMessage {
		raw, err := json.Marshal(map[string]any{"scheduler_action": action, "scheduler_at": at})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for _, row := range []PlacementRow{
		{ID: "audit-normal", At: now.Add(-2 * time.Minute), Decision: json.RawMessage(`{"choice":"box"}`)},
		{ID: "audit-blocked", TaskID: "old", Machine: "box", At: now.Add(-time.Minute), Decision: decision("blocked", now.Add(-time.Minute))},
		{ID: "audit-forced", TaskID: "new", Machine: "box", At: now.Add(-time.Hour), Decision: decision("forced", now)},
	} {
		if err := d.PutPlacement(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := d.PlacementAudit(ctx, time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ID != "audit-forced" || rows[1].ID != "audit-blocked" {
		t.Fatalf("audit rows = %+v, want forced then blocked only", rows)
	}
	rows, err = d.PlacementAudit(ctx, now.Add(-30*time.Second), 10)
	if err != nil || len(rows) != 1 || rows[0].ID != "audit-forced" {
		t.Fatalf("audit since rows = %+v, err=%v", rows, err)
	}
	rows, err = d.PlacementAudit(ctx, time.Time{}, 1)
	if err != nil || len(rows) != 1 || rows[0].ID != "audit-forced" {
		t.Fatalf("audit limit rows = %+v, err=%v", rows, err)
	}
}
