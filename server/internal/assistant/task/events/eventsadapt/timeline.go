// Package eventsadapt converts Core lifecycle facts to the Task timeline contract.
//
//persona:layer adapter
package eventsadapt

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/events"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Append adds a recorded lifecycle fact to the wire timeline.
func Append(timeline []assistantwire.TaskLifecycleEvent, kind events.Kind, at instant.Instant, causeKind events.CauseKind, causeID string) []assistantwire.TaskLifecycleEvent {
	cause := opt.None[events.CauseRef]()
	if causeID != "" {
		if id, invalid := outcome.Unpack(events.ParseCauseID(causeID)); invalid == nil {
			cause = opt.Some(outcome.Must("task event cause", events.NewCauseRef(causeKind, id)))
		}
	}
	event := outcome.Must("task lifecycle event", events.NewEvent(kind, at, cause))
	var v eventWire
	event.Accept(&v)
	return append(timeline, v.wire)
}

type eventWire struct {
	wire assistantwire.TaskLifecycleEvent
}

func (v *eventWire) VisitEvent(kind events.Kind, at instant.Instant, cause opt.Option[events.CauseRef]) {
	kind.Accept(v)
	v.wire.At = time.Unix(0, at.Wire()).UTC()
	v.wire.CauseRef = opt.Fold(cause, func(ref events.CauseRef) *assistantwire.TaskCauseRef {
		var wire causeWire
		ref.Accept(&wire)
		return &wire.wire
	}, func() *assistantwire.TaskCauseRef { return nil })
}

func (v *eventWire) VisitCreated()   { v.wire.Kind = assistantwire.TaskEventCreated }
func (v *eventWire) VisitStarted()   { v.wire.Kind = assistantwire.TaskEventStarted }
func (v *eventWire) VisitDelivered() { v.wire.Kind = assistantwire.TaskEventDelivered }
func (v *eventWire) VisitClosed()    { v.wire.Kind = assistantwire.TaskEventClosed }
func (v *eventWire) VisitCancelled() { v.wire.Kind = assistantwire.TaskEventCancelled }
func (v *eventWire) VisitReopened()  { v.wire.Kind = assistantwire.TaskEventReopened }

type causeWire struct{ wire assistantwire.TaskCauseRef }

func (v *causeWire) VisitCauseRef(kind events.CauseKind, id events.CauseID) {
	kind.Accept(v)
	v.wire.ID = assistantwire.TaskCauseID(id.Wire())
}

func (v *causeWire) VisitTask()        { v.wire.Kind = assistantwire.TaskCauseTask }
func (v *causeWire) VisitDecision()    { v.wire.Kind = assistantwire.TaskCauseDecision }
func (v *causeWire) VisitGate()        { v.wire.Kind = assistantwire.TaskCauseGate }
func (v *causeWire) VisitExternalRun() { v.wire.Kind = assistantwire.TaskCauseExternalRun }
