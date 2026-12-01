package proto

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPlanStepStatusValid(t *testing.T) {
	for _, st := range []PlanStepStatus{PlanStepPending, PlanStepInProgress, PlanStepDone, PlanStepSkipped, PlanStepFailed} {
		if !st.Valid() || st.String() != string(st) {
			t.Fatalf("status %q should be valid", st)
		}
	}
	for _, bad := range []PlanStepStatus{"", "completed", "running", "unknown", "DONE"} {
		if bad.Valid() {
			t.Fatalf("status %q should be invalid", bad)
		}
	}
}

func TestSanitizePlanStepsFilteringClippingAndWindowing(t *testing.T) {
	longText := strings.Repeat("🚀", 125) + "\nsecond line"
	raw := []PlanStep{
		{Text: "  First\r\nline two  ", Status: PlanStepDone},
		{Text: "   ", Status: PlanStepPending},
		{Text: "Ignored invalid status", Status: PlanStepStatus("bogus")},
		{Text: longText, Status: PlanStepInProgress},
		{Text: "Skipped step", Status: PlanStepSkipped},
		{Text: "Failed step", Status: PlanStepFailed},
	}
	got := SanitizePlanSteps(raw)
	if len(got) != 4 {
		t.Fatalf("sanitized len = %d (%+v), want 4", len(got), got)
	}
	if got[0].Text != "First" || got[0].Status != PlanStepDone {
		t.Fatalf("item[0] = %+v", got[0])
	}
	if r := []rune(got[1].Text); len(r) != PlanCurrentMaxRunes || r[len(r)-1] != '…' || strings.ContainsAny(got[1].Text, "\r\n") {
		t.Fatalf("item[1] clipped text = %q (%d runes)", got[1].Text, len(r))
	}
	if got[2] != (PlanStep{Text: "Skipped step", Status: PlanStepSkipped}) || got[3] != (PlanStep{Text: "Failed step", Status: PlanStepFailed}) {
		t.Fatalf("tail items = %+v", got[2:])
	}

	if SanitizePlanSteps(nil) != nil || SanitizePlanSteps([]PlanStep{{Text: " ", Status: PlanStepPending}, {Text: "bad", Status: "invalid"}}) != nil {
		t.Fatalf("empty/all-invalid steps should return nil")
	}

	// Windowing > 12 items keeps an active-focused 12-step window preserving order.
	big := make([]PlanStep, 20)
	for i := range big {
		st := PlanStepPending
		if i < 8 {
			st = PlanStepDone
		} else if i == 8 {
			st = PlanStepInProgress
		}
		big[i] = PlanStep{Text: fmt.Sprintf("Step %d", i+1), Status: st}
	}
	win := SanitizePlanSteps(big)
	if len(win) != PlanItemsMax {
		t.Fatalf("window len = %d, want %d", len(win), PlanItemsMax)
	}
	// anchor=8 -> start=8-3=5 -> Steps 6..17
	if win[0].Text != "Step 6" || win[3].Text != "Step 9" || win[3].Status != PlanStepInProgress || win[11].Text != "Step 17" {
		t.Fatalf("unexpected active window: first=%+v active=%+v last=%+v", win[0], win[3], win[11])
	}

	// Near end: anchor=18 clamps window to tail 12 (Steps 9..20).
	for i := range big {
		big[i].Status = PlanStepDone
	}
	big[18].Status = PlanStepInProgress
	big[19].Status = PlanStepPending
	tailWin := SanitizePlanSteps(big)
	if len(tailWin) != PlanItemsMax || tailWin[0].Text != "Step 9" || tailWin[10].Text != "Step 19" || tailWin[11].Text != "Step 20" {
		t.Fatalf("unexpected tail window: %+v", tailWin)
	}

	// All done: clamps to the last 12 steps (Steps 9..20).
	for i := range big {
		big[i].Status = PlanStepDone
	}
	doneWin := SanitizePlanSteps(big)
	if len(doneWin) != PlanItemsMax || doneWin[0].Text != "Step 9" || doneWin[11].Text != "Step 20" {
		t.Fatalf("unexpected all-done window: %+v", doneWin)
	}
}

func TestPlanInfoCloneAndJSONBackwardCompatibility(t *testing.T) {
	at := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	// Older node JSON without items unmarshals with nil Items and re-encodes without items key.
	var legacy PlanInfo
	if err := json.Unmarshal([]byte(`{"done":2,"total":5,"current":"Working","at":"2026-12-01T15:00:00Z"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Done != 2 || legacy.Total != 5 || legacy.Current != "Working" || legacy.Items != nil {
		t.Fatalf("legacy unmarshal = %+v", legacy)
	}
	b, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"items"`) {
		t.Fatalf("empty Items must be omitted from JSON: %s", b)
	}

	orig := &PlanInfo{
		Done:    1,
		Total:   2,
		Current: "Step 2",
		At:      at,
		Items: []PlanStep{
			{Text: "Step 1", Status: PlanStepDone},
			{Text: "Step 2", Status: PlanStepInProgress},
		},
	}
	cloned := orig.Clone()
	if !reflect.DeepEqual(orig, cloned) {
		t.Fatalf("clone mismatch: %+v vs %+v", cloned, orig)
	}
	cloned.Items[0].Text = "Mutated"
	if orig.Items[0].Text != "Step 1" {
		t.Fatalf("Clone aliased Items slice: %+v", orig.Items)
	}
	if (*PlanInfo)(nil).Clone() != nil {
		t.Fatal("nil Clone must return nil")
	}

	raw, err := json.Marshal(orig)
	if err != nil {
		t.Fatal(err)
	}
	var decoded PlanInfo
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*orig, decoded) {
		t.Fatalf("JSON roundtrip = %+v, want %+v", decoded, *orig)
	}
}
