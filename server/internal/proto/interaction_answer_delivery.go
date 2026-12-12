package proto

import "time"

type answerPhase uint8

const (
	answerOpen answerPhase = iota
	answerQueued
	answerUnconfirmed
	answerDraft
	answerDialog
	answerGone
)

// AnswerDelivery is a closed delivery lifecycle with the accepted-at time belonging to that lifecycle.
// Its zero value is an unanswered occurrence. A queued zero timestamp is accepted only for older wire data
// which advertised queuing without an accepted-at time; clients then show waiting without an elapsed duration.
type AnswerDelivery struct {
	phase    answerPhase
	queuedAt time.Time
}

// QueueAnswer starts a fresh delivery, including its timestamp and recovery lifetime.
func QueueAnswer(at time.Time) AnswerDelivery {
	return AnswerDelivery{phase: answerQueued, queuedAt: at}
}

func (a AnswerDelivery) IsOpen() bool        { return a.phase == answerOpen }
func (a AnswerDelivery) IsQueued() bool      { return a.phase == answerQueued }
func (a AnswerDelivery) IsUnconfirmed() bool { return a.phase == answerUnconfirmed }
func (a AnswerDelivery) QueuedAt() time.Time { return a.queuedAt }

// Code is the legacy wire spelling; unknown external values never enter the closed phase set.
func (a AnswerDelivery) Code() string {
	switch a.phase {
	case answerQueued:
		return AnswerQueued
	case answerUnconfirmed:
		return AnswerUnconfirmed
	case answerDraft:
		return "input_draft"
	case answerDialog:
		return "dialog_open"
	case answerGone:
		return CodexAnswerGone
	default:
		return ""
	}
}

// AfterAttempt retains the accepted-at time while a refusal parks this occurrence. Unknown failures are
// unconfirmed, so they cannot accidentally reopen an answer whose delivery may have happened.
func (a AnswerDelivery) AfterAttempt(code string) AnswerDelivery {
	switch code {
	case "":
		return AnswerDelivery{}
	case AnswerQueued:
		a.phase = answerQueued
	case AnswerUnconfirmed:
		a.phase = answerUnconfirmed
	case "input_draft":
		a.phase = answerDraft
	case "dialog_open":
		a.phase = answerDialog
	case CodexAnswerGone:
		a.phase = answerGone
	default:
		a.phase = answerUnconfirmed
	}
	return a
}
