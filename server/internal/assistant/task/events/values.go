package events

import (
	"strings"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// CauseID is the source's opaque ID within its cause kind. The zero CauseID is
// no ID. ParseCauseID never makes one.
type CauseID struct{ cause string }

// ParseCauseID rejects blank IDs and preserves the source's original text.
func ParseCauseID(raw string) (out outcome.Of[CauseID, Fail]) {
	if parts := wrong(nil, strings.TrimSpace(raw) != "", "events.cause.empty", "cause"); len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(CauseID{cause: raw})
}

// Wire is the original source ID, for adapters.
func (c CauseID) Wire() string { return c.cause }

// CauseRef identifies the immediate source of an event by kind and ID.
// The zero CauseRef is invalid and Accept raises a defect on it.
type CauseRef struct {
	causeKind CauseKind
	causeID   CauseID
}

// CauseRefVisitor receives the cause's kind and ID.
type CauseRefVisitor interface {
	VisitCauseRef(causeKind CauseKind, causeID CauseID)
}

// NewCauseRef requires both a cause kind and its source ID.
func NewCauseRef(causeKind CauseKind, causeID CauseID) (out outcome.Of[CauseRef, Fail]) {
	var parts []fail.Invalid
	parts = wrong(parts, causeKind != (CauseKind{}), "events.cause_ref.no_cause_kind", "causeKind")
	parts = wrong(parts, causeID != (CauseID{}), "events.cause_ref.no_cause_id", "causeID")
	if len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(CauseRef{causeKind: causeKind, causeID: causeID})
}

// Accept tells v the cause's kind and ID.
func (c CauseRef) Accept(v CauseRefVisitor) {
	if c == (CauseRef{}) {
		defect.Raise("events.CauseRef.Accept", "the zero CauseRef")
	}
	v.VisitCauseRef(c.causeKind, c.causeID)
}

// Event records a lifecycle fact for one task in that task's history.
// The zero Event is invalid and Accept raises a defect on it.
type Event struct {
	kind     Kind
	at       instant.Instant
	causeRef opt.Option[CauseRef]
}

// EventVisitor receives the kind, occurrence time, and optional immediate cause.
type EventVisitor interface {
	VisitEvent(kind Kind, at instant.Instant, causeRef opt.Option[CauseRef])
}

// NewEvent records a known kind and occurrence time, with a valid cause if supplied.
func NewEvent(kind Kind, at instant.Instant, causeRef opt.Option[CauseRef]) (out outcome.Of[Event, Fail]) {
	validCause := opt.Fold(causeRef, func(c CauseRef) bool { return c != (CauseRef{}) }, func() bool { return true })
	var parts []fail.Invalid
	parts = wrong(parts, kind != (Kind{}), "events.event.no_kind", "kind")
	parts = wrong(parts, at.Known(), "events.event.no_at", "at")
	parts = wrong(parts, validCause, "events.event.no_cause_ref", "causeRef")
	if len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(Event{kind: kind, at: at, causeRef: causeRef})
}

// Accept tells v what happened, when, and its cause if known.
func (x Event) Accept(v EventVisitor) {
	if x == (Event{}) {
		defect.Raise("events.Event.Accept", "the zero Event")
	}
	v.VisitEvent(x.kind, x.at, x.causeRef)
}
