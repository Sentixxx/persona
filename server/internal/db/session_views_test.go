package db

import (
	"context"
	"math"
	"testing"
	"time"
)

func TestSessionViewsEngagementAndSeenIsolation(t *testing.T) {
	d, ctx := open(t), context.Background()
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	tOpen := t0.Add(1 * time.Minute)
	tMsg := t0.Add(2 * time.Minute)
	tSeen := t0.Add(3 * time.Minute)

	// 1. Recording an open before any MarkSeen must NOT appear as a real seen_at in SeenTimes.
	if err := d.RecordSessionOpened(ctx, "m1", "s-open-only", tOpen, 1.0); err != nil {
		t.Fatalf("RecordSessionOpened: %v", err)
	}
	seen, err := d.SeenTimes(ctx)
	if err != nil {
		t.Fatalf("SeenTimes: %v", err)
	}
	if _, leaked := seen[[2]string{"m1", "s-open-only"}]; leaked {
		t.Fatalf("RecordSessionOpened leaked placeholder seen_at into SeenTimes: %+v", seen)
	}

	eng, err := d.SessionEngagements(ctx)
	if err != nil {
		t.Fatalf("SessionEngagements: %v", err)
	}
	rec := eng[[2]string{"m1", "s-open-only"}]
	if !rec.LastOpenedAt.Equal(tOpen) || math.Abs(rec.OpenEMA-1.0) > 1e-6 || !rec.SeenAt.IsZero() || !rec.LastUserMsgAt.IsZero() {
		t.Fatalf("unexpected open-only engagement row: %+v", rec)
	}

	// 2. Recording a user message updates last_user_msg_at and advances last_opened_at without touching open_ema or seen_at.
	if err := d.RecordSessionUserMessage(ctx, "m1", "s-open-only", tMsg); err != nil {
		t.Fatalf("RecordSessionUserMessage: %v", err)
	}
	eng, err = d.SessionEngagements(ctx)
	if err != nil {
		t.Fatalf("SessionEngagements after msg: %v", err)
	}
	rec = eng[[2]string{"m1", "s-open-only"}]
	if !rec.LastUserMsgAt.Equal(tMsg) || !rec.LastOpenedAt.Equal(tMsg) || math.Abs(rec.OpenEMA-1.0) > 1e-6 || !rec.SeenAt.IsZero() {
		t.Fatalf("unexpected engagement row after user msg: %+v", rec)
	}

	// 3. MarkSeen (e.g. bulk mark-all-read or /seen) updates seen_at ONLY and never touches engagement columns.
	if err := d.MarkSeen(ctx, "m1", "s-open-only", tSeen); err != nil {
		t.Fatalf("MarkSeen existing: %v", err)
	}
	if err := d.MarkSeen(ctx, "m1", "s-seen-only", tSeen); err != nil {
		t.Fatalf("MarkSeen seen-only: %v", err)
	}
	eng, err = d.SessionEngagements(ctx)
	if err != nil {
		t.Fatalf("SessionEngagements after MarkSeen: %v", err)
	}
	rec = eng[[2]string{"m1", "s-open-only"}]
	if !rec.SeenAt.Equal(tSeen) || !rec.LastOpenedAt.Equal(tMsg) || !rec.LastUserMsgAt.Equal(tMsg) || math.Abs(rec.OpenEMA-1.0) > 1e-6 {
		t.Fatalf("MarkSeen mutated engagement columns: %+v", rec)
	}
	seenOnly := eng[[2]string{"m1", "s-seen-only"}]
	if !seenOnly.SeenAt.Equal(tSeen) || !seenOnly.LastOpenedAt.IsZero() || !seenOnly.LastUserMsgAt.IsZero() || seenOnly.OpenEMA != 0 {
		t.Fatalf("MarkSeen fabricated engagement on seen-only row: %+v", seenOnly)
	}
}
