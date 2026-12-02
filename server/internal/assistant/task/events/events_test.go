package events_test

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/events"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
)

// raises fails the test unless do raises the defect want ("<op>: <cause>").
func raises(t *testing.T, want string, do func()) {
	t.Helper()
	defer func() {
		t.Helper()
		r := recover()
		if d, ok := r.(defect.Defect); !ok || d.Error() != want {
			t.Errorf("raised %v, want the defect %q", r, want)
		}
	}()
	do()
}

func TestParseCauseIDRefusesInvalidInput(t *testing.T) {
	got := domaintest.Fails(t, events.ParseCauseID(" \t"))
	if want := "invalid events.cause.empty cause"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestTheZeroCauseRefIsADefect(t *testing.T) {
	var zero events.CauseRef
	raises(t, "events.CauseRef.Accept: the zero CauseRef", func() { zero.Accept(nil) })
}

func TestNewCauseRefRefusesPartsThatAreNoValue(t *testing.T) {
	var noCauseKind events.CauseKind
	var noCauseID events.CauseID
	got := domaintest.Fails(t, events.NewCauseRef(noCauseKind, noCauseID))
	if want := "invalid events.cause_ref.no_cause_kind causeKind; " +
		"invalid events.cause_ref.no_cause_id causeID"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

type eventParts struct {
	kind  events.Kind
	at    instant.Instant
	cause opt.Option[events.CauseRef]
}

func (p *eventParts) VisitEvent(kind events.Kind, at instant.Instant, cause opt.Option[events.CauseRef]) {
	*p = eventParts{kind: kind, at: at, cause: cause}
}

type causeParts struct {
	kind events.CauseKind
	id   events.CauseID
}

func (p *causeParts) VisitCauseRef(kind events.CauseKind, id events.CauseID) {
	*p = causeParts{kind: kind, id: id}
}

func TestEventAcceptPreservesOptionalCause(t *testing.T) {
	const rawID = "provider/example/run-1"
	id := domaintest.Ok(t, events.ParseCauseID(rawID))
	kind := events.CauseKindExternalRun()
	ref := domaintest.Ok(t, events.NewCauseRef(kind, id))
	var source causeParts
	ref.Accept(&source)
	if source.kind != kind || source.id != id {
		t.Fatalf("cause parts = %+v, want an external run with ID %q", source, rawID)
	}

	at := instant.At(time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC))
	for _, tc := range []struct {
		name  string
		cause opt.Option[events.CauseRef]
	}{
		{name: "with cause", cause: opt.Some(ref)},
		{name: "without cause", cause: opt.None[events.CauseRef]()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := domaintest.Ok(t, events.NewEvent(events.KindDelivered(), at, tc.cause))
			var got eventParts
			event.Accept(&got)
			if want := (eventParts{kind: events.KindDelivered(), at: at, cause: tc.cause}); got != want {
				t.Errorf("Accept told %+v, want %+v", got, want)
			}
		})
	}
}

func TestTheZeroEventIsADefect(t *testing.T) {
	var zero events.Event
	raises(t, "events.Event.Accept: the zero Event", func() { zero.Accept(nil) })
}

func TestNewEventRefusesPartsThatAreNoValue(t *testing.T) {
	var noKind events.Kind
	var noInstant instant.Instant
	var noCause events.CauseRef
	got := domaintest.Fails(t, events.NewEvent(noKind, noInstant, opt.Some(noCause)))
	if want := "invalid events.event.no_kind kind; " +
		"invalid events.event.no_at at; invalid events.event.no_cause_ref causeRef"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestTheZeroKindIsADefect(t *testing.T) {
	var zero events.Kind
	raises(t, "events.Kind.Accept: the zero Kind", func() { zero.Accept(nil) })
}

// kindNames is the test's own visitor: it keeps the name of each kind it is told.
type kindNames struct{ names []string }

func (r *kindNames) VisitCreated()   { r.names = append(r.names, "created") }
func (r *kindNames) VisitStarted()   { r.names = append(r.names, "started") }
func (r *kindNames) VisitDelivered() { r.names = append(r.names, "delivered") }
func (r *kindNames) VisitClosed()    { r.names = append(r.names, "closed") }
func (r *kindNames) VisitCancelled() { r.names = append(r.names, "cancelled") }
func (r *kindNames) VisitReopened()  { r.names = append(r.names, "reopened") }

func TestKindAcceptTellsEachKind(t *testing.T) {
	var got kindNames
	for _, x := range []events.Kind{events.KindCreated(), events.KindStarted(), events.KindDelivered(), events.KindClosed(), events.KindCancelled(), events.KindReopened()} {
		x.Accept(&got)
	}
	if want := []string{"created", "started", "delivered", "closed", "cancelled", "reopened"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}

func TestTheZeroCauseKindIsADefect(t *testing.T) {
	var zero events.CauseKind
	raises(t, "events.CauseKind.Accept: the zero CauseKind", func() { zero.Accept(nil) })
}

// causeKindNames is the test's own visitor: it keeps the name of each cause kind it is told.
type causeKindNames struct{ names []string }

func (r *causeKindNames) VisitTask()        { r.names = append(r.names, "task") }
func (r *causeKindNames) VisitDecision()    { r.names = append(r.names, "decision") }
func (r *causeKindNames) VisitGate()        { r.names = append(r.names, "gate") }
func (r *causeKindNames) VisitExternalRun() { r.names = append(r.names, "external_run") }

func TestCauseKindAcceptTellsEachCauseKind(t *testing.T) {
	var got causeKindNames
	for _, x := range []events.CauseKind{events.CauseKindTask(), events.CauseKindDecision(), events.CauseKindGate(), events.CauseKindExternalRun()} {
		x.Accept(&got)
	}
	if want := []string{"task", "decision", "gate", "external_run"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}
