package events

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// Kind identifies a fact in a task's lifecycle history. The zero Kind is invalid
// and Accept raises a defect on it.
type Kind struct{ kind uint8 }

const (
	created uint8 = iota + 1
	started
	delivered
	closed
	cancelled
	reopened
)

// KindCreated records the creation of a task.
func KindCreated() Kind { return Kind{kind: created} }

// KindStarted records the start of task execution.
func KindStarted() Kind { return Kind{kind: started} }

// KindDelivered records the delivery of a task's result.
func KindDelivered() Kind { return Kind{kind: delivered} }

// KindClosed records the closing of a task.
func KindClosed() Kind { return Kind{kind: closed} }

// KindCancelled records the cancellation of a task.
func KindCancelled() Kind { return Kind{kind: cancelled} }

// KindReopened records the reopening of a task.
func KindReopened() Kind { return Kind{kind: reopened} }

// KindVisitor handles each kind of lifecycle fact.
type KindVisitor interface {
	VisitCreated()
	VisitStarted()
	VisitDelivered()
	VisitClosed()
	VisitCancelled()
	VisitReopened()
}

// Accept visits the lifecycle fact's kind.
func (k Kind) Accept(v KindVisitor) {
	switch k.kind {
	case created:
		v.VisitCreated()
	case started:
		v.VisitStarted()
	case delivered:
		v.VisitDelivered()
	case closed:
		v.VisitClosed()
	case cancelled:
		v.VisitCancelled()
	case reopened:
		v.VisitReopened()
	default:
		defect.Raise("events.Kind.Accept", "the zero Kind")
	}
}

// CauseKind identifies the kind of source that triggered a lifecycle fact.
// The zero CauseKind is invalid and Accept raises a defect on it.
type CauseKind struct{ causeKind uint8 }

const (
	taskCause uint8 = iota + 1
	decisionCause
	gateCause
	externalRunCause
)

// CauseKindTask identifies a task as the source.
func CauseKindTask() CauseKind { return CauseKind{causeKind: taskCause} }

// CauseKindDecision identifies a decision as the source.
func CauseKindDecision() CauseKind { return CauseKind{causeKind: decisionCause} }

// CauseKindGate identifies an execution gate as the source.
func CauseKindGate() CauseKind { return CauseKind{causeKind: gateCause} }

// CauseKindExternalRun identifies an external run as the source.
func CauseKindExternalRun() CauseKind { return CauseKind{causeKind: externalRunCause} }

// CauseKindVisitor handles each kind of cause.
type CauseKindVisitor interface {
	VisitTask()
	VisitDecision()
	VisitGate()
	VisitExternalRun()
}

// Accept visits the source's kind.
func (c CauseKind) Accept(v CauseKindVisitor) {
	switch c.causeKind {
	case taskCause:
		v.VisitTask()
	case decisionCause:
		v.VisitDecision()
	case gateCause:
		v.VisitGate()
	case externalRunCause:
		v.VisitExternalRun()
	default:
		defect.Raise("events.CauseKind.Accept", "the zero CauseKind")
	}
}
