package cardpolicy

import "github.com/nwverse/persona/server/internal/assistantwire"

type PlanStartTask struct {
	Readonly, Sensitive, OwnerStep, RequestGate, Continuation bool
	ConfirmOutbound                                           *bool
}

func PlanStartView(tasks []PlanStartTask, outbound bool) *assistantwire.PlanStartView {
	var legacy, ownerStep, requestGate, continuation bool
	for _, task := range tasks {
		legacy = legacy || task.ConfirmOutbound == nil
		outbound = outbound || task.Sensitive || task.ConfirmOutbound != nil && *task.ConfirmOutbound
		ownerStep = ownerStep || task.OwnerStep
		requestGate = requestGate || task.RequestGate
		continuation = continuation || task.Continuation
	}
	start := &assistantwire.PlanStartView{}
	switch {
	case outbound:
		start.Reason = assistantwire.PlanStartReasonOutboundConfirmation
	case ownerStep:
		start.Reason = assistantwire.PlanStartReasonOwnerStep
	case requestGate:
		start.Reason = assistantwire.PlanStartReasonRequestGate
	case continuation:
		start.Reason = assistantwire.PlanStartReasonContinuation
	case legacy:
		return nil
	default:
		start.Reason = assistantwire.PlanStartReasonStartAuthorization
		for index, task := range tasks {
			if !task.Readonly {
				start.Remember = append(start.Remember, index)
			}
		}
	}
	return start
}
