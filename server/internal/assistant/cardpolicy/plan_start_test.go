package cardpolicy

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestPlanStartOneTimeBatch(t *testing.T) {
	tasks := []PlanStartTask{{ConfirmOutbound: new(false)}, {OwnerStep: true, RequestGate: true}}
	view := PlanStartView(tasks, false)
	if view == nil || view.Reason != assistantwire.PlanStartReasonOwnerStep || len(view.Remember) != 0 {
		t.Fatalf("mixed plan: %+v", view)
	}
	tasks[0].Sensitive = true
	if view := PlanStartView(tasks, false); view == nil || view.Reason != assistantwire.PlanStartReasonOutboundConfirmation || len(view.Remember) != 0 {
		t.Fatalf("outbound confirmation must take precedence: %+v", view)
	}
	if PlanStartView([]PlanStartTask{{}}, false) != nil {
		t.Fatal("legacy plan offered a grant")
	}
}
