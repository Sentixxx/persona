package conversationtopicsadapt

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/conversationtopics"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// errUnverifiedHandoff distinguishes a refused owner handoff inside the adapter; the application maps the public proof
// contract to its HTTP error without the adapter exporting a raw sentinel.
var errUnverifiedHandoff = errors.New("handed_off requires a valid to-do or confirmed conversation delivery")

// Record is the adapter's plain board/topic conversion shape. Application code maps it to storage and wire contracts.
type Record struct {
	MachineID             string
	Space                 string
	LogicalConversationID string
	Goal                  string
	Version               int64
	CoveredThroughItemID  string
	CoveredThroughSeq     int
	History               string
	Epoch                 int64
	ProjectionVersion     int64
	Freshness             string
	LastError             string
	ID                    string
	Title                 string
	Status                string
	Resolution            string
	TodoID                string
	TargetConversationID  string
	SourceItemID          string
	UserOverride          bool
	DeletedAt             *time.Time
	UpdatedAt             time.Time
}

// Key validates the owning logical conversation and space.
func Key(machine, space, conversation string) (Record, error) {
	if _, f := outcome.Unpack(conversationtopics.ParseMachineID(machine)); f != nil {
		return Record{}, errors.New("invalid conversation machine")
	}
	if _, f := outcome.Unpack(conversationtopics.ParseConversationID(conversation)); f != nil {
		return Record{}, errors.New("invalid logical conversation")
	}
	if utf8.RuneCountInString(space) > 512 {
		return Record{}, errors.New("invalid conversation space")
	}
	_ = conversationtopics.ParseSpace(space)
	return Record{MachineID: machine, Space: space, LogicalConversationID: conversation}, nil
}

// CheckVersion validates a mutation's required optimistic-concurrency token.
func CheckVersion(raw int64) error {
	if _, f := outcome.Unpack(conversationtopics.ParseVersion(raw)); f != nil {
		return errors.New("expected_version must be a safe positive integer")
	}
	return nil
}

func evidence(raw string) (conversationtopics.HandoffEvidence, error) {
	switch raw {
	case "", "none":
		return conversationtopics.HandoffEvidenceNone(), nil
	case "queued":
		return conversationtopics.HandoffEvidenceQueued(), nil
	case "todo":
		return conversationtopics.HandoffEvidenceTodo(), nil
	case "delivered":
		return conversationtopics.HandoffEvidenceDelivered(), nil
	default:
		return conversationtopics.HandoffEvidenceNone(), errors.New("invalid handoff evidence")
	}
}

type statusWord struct{ word string }

func (w *statusWord) VisitNeedsAction() { w.word = "needs_action" }
func (w *statusWord) VisitHandedOff()   { w.word = "handed_off" }
func (w *statusWord) VisitResolved()    { w.word = "resolved" }

type freshnessWord struct{ word string }

func (w *freshnessWord) VisitFresh()       { w.word = "fresh" }
func (w *freshnessWord) VisitStale()       { w.word = "stale" }
func (w *freshnessWord) VisitIncomplete()  { w.word = "incomplete" }
func (w *freshnessWord) VisitError()       { w.word = "error" }
func (w *freshnessWord) VisitUnavailable() { w.word = "unavailable" }
func (w *freshnessWord) VisitUnknown()     { w.word = "unknown" }

func checkedTopic(record Record) (conversationtopics.Status, error) {
	if _, f := outcome.Unpack(conversationtopics.ParseConversationID(record.LogicalConversationID)); f != nil {
		return conversationtopics.StatusNeedsAction(), errors.New("invalid topic conversation")
	}
	if _, f := outcome.Unpack(conversationtopics.ParseTopicID(record.ID)); f != nil || utf8.RuneCountInString(record.ID) > 64 {
		return conversationtopics.StatusNeedsAction(), errors.New("invalid topic id")
	}
	record.Title = strings.TrimSpace(record.Title)
	if _, f := outcome.Unpack(conversationtopics.ParseTitle(record.Title)); f != nil || utf8.RuneCountInString(record.Title) > 160 {
		return conversationtopics.StatusNeedsAction(), errors.New("topic title must be 1 to 160 characters")
	}
	if utf8.RuneCountInString(record.Resolution) > 1000 {
		return conversationtopics.StatusNeedsAction(), errors.New("topic resolution is too long")
	}
	_ = conversationtopics.ParseResolution(record.Resolution)
	for _, id := range []struct{ raw, name string }{{record.SourceItemID, "source item"}, {record.TodoID, "to-do"}, {record.TargetConversationID, "target conversation"}} {
		if id.raw == "" {
			continue
		}
		var bad bool
		switch id.name {
		case "source item":
			_, f := outcome.Unpack(conversationtopics.ParseItemID(id.raw))
			bad = f != nil
		case "to-do":
			_, f := outcome.Unpack(conversationtopics.ParseTodoID(id.raw))
			bad = f != nil
		default:
			_, f := outcome.Unpack(conversationtopics.ParseConversationID(id.raw))
			bad = f != nil
		}
		if bad || utf8.RuneCountInString(id.raw) > 512 {
			return conversationtopics.StatusNeedsAction(), errors.New("invalid " + id.name)
		}
	}
	status, f := outcome.Unpack(conversationtopics.ParseStatus(record.Status))
	if f != nil {
		return conversationtopics.StatusNeedsAction(), errors.New("invalid topic status")
	}
	if status == conversationtopics.StatusResolved() && strings.TrimSpace(record.Resolution) == "" {
		return conversationtopics.StatusNeedsAction(), errors.New("resolved topics need a resolution note")
	}
	return status, nil
}

func matchingHandoff(record Record, status conversationtopics.Status, proof conversationtopics.HandoffEvidence) bool {
	if status != conversationtopics.StatusHandedOff() {
		return true
	}
	return proof == conversationtopics.HandoffEvidenceTodo() && record.TodoID != "" ||
		proof == conversationtopics.HandoffEvidenceDelivered() && record.TargetConversationID != ""
}

// Automatic validates a model proposal and demotes an unverified or merely queued handoff.
func Automatic(record Record, proof string) (Record, error) {
	record.Title = strings.TrimSpace(record.Title)
	status, err := checkedTopic(record)
	if err != nil {
		return Record{}, err
	}
	evidence, err := evidence(proof)
	if err != nil {
		return Record{}, err
	}
	status = conversationtopics.AutomaticStatus(status, evidence)
	if !matchingHandoff(record, status, evidence) {
		status = conversationtopics.StatusNeedsAction()
	}
	var word statusWord
	status.Accept(&word)
	record.Status = word.word
	record.UserOverride = false
	record.DeletedAt = nil
	return record, nil
}

// User validates an immediate owner correction. An unverified requested handoff is refused.
func User(record Record, proof string) (Record, error) {
	record.Title = strings.TrimSpace(record.Title)
	status, err := checkedTopic(record)
	if err != nil {
		return Record{}, err
	}
	evidence, err := evidence(proof)
	if err != nil {
		return Record{}, err
	}
	if !matchingHandoff(record, status, evidence) {
		return Record{}, errUnverifiedHandoff
	}
	record.UserOverride = true
	return record, nil
}

// CheckAutomaticWritable applies the core's owner-precedence rule to a stored row.
func CheckAutomaticWritable(record Record) error {
	override := conversationtopics.OverrideNone()
	if record.UserOverride {
		override = conversationtopics.OverrideUser()
	}
	deleted := conversationtopics.TombstoneAbsent()
	if record.DeletedAt != nil {
		deleted = conversationtopics.TombstonePresent()
	}
	if !override.AllowsAutomatic(deleted) {
		return errors.New("owner correction or tombstone wins")
	}
	return nil
}

// Stale invalidates a stored coverage state after a new item.
func Stale(raw string) (Record, error) {
	before, f := outcome.Unpack(conversationtopics.ParseFreshness(raw))
	if f != nil {
		return Record{}, errors.New("invalid topic freshness")
	}
	var word freshnessWord
	conversationtopics.FreshnessAfterMessage(before).Accept(&word)
	return Record{Freshness: word.word}, nil
}

// OrganizationFreshness maps a complete, incomplete, or failed attempt to its honest coverage state.
func OrganizationFreshness(raw string) (Record, error) {
	var result conversationtopics.OrganizationOutcome
	switch raw {
	case "complete":
		result = conversationtopics.OrganizationOutcomeComplete()
	case "incomplete":
		result = conversationtopics.OrganizationOutcomeIncomplete()
	case "failed":
		result = conversationtopics.OrganizationOutcomeFailed()
	default:
		return Record{}, errors.New("invalid organization outcome")
	}
	var word freshnessWord
	conversationtopics.FreshnessAfterOrganization(result).Accept(&word)
	return Record{Freshness: word.word}, nil
}

// AutomaticBoard validates coverage before it enters PostgreSQL.
func AutomaticBoard(board Record) error {
	if board.UpdatedAt.IsZero() || utf8.RuneCountInString(board.Goal) > 500 || utf8.RuneCountInString(board.LastError) > 2000 {
		return errors.New("invalid topic board metadata")
	}
	_ = conversationtopics.ParseGoal(board.Goal)
	_ = conversationtopics.ParseLastError(board.LastError)
	freshness, f := outcome.Unpack(conversationtopics.ParseFreshness(board.Freshness))
	if f != nil || freshness == conversationtopics.FreshnessUnknown() || freshness == conversationtopics.FreshnessUnavailable() {
		return errors.New("invalid durable topic freshness")
	}
	if board.CoveredThroughItemID != "" {
		if _, f := outcome.Unpack(conversationtopics.ParseItemID(board.CoveredThroughItemID)); f != nil {
			return errors.New("invalid covered item")
		}
	}
	if board.Freshness == "fresh" && (board.CoveredThroughItemID == "" || board.CoveredThroughSeq <= 0 || board.History == "") {
		return errors.New("fresh coverage needs an item, sequence, and history generation")
	}
	if board.MachineID == "" || board.LogicalConversationID == "" {
		return errors.New("invalid topic board owner")
	}
	return nil
}
