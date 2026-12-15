package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// notificationRoutes are the assistant's unified notification log routes: full-access clients
// read durable notify_user and scheduled-task push records and mark them handled or unhandled.
var notificationRoutes = []string{
	"GET /api/v1/assistant/notifications",
	"POST /api/v1/assistant/notifications/{id}/ack",
}

func init() { Routes = append(Routes, notificationRoutes...) }

// NotificationsChangedEventType names the WebSocket event telling clients to reload the notification timeline.
type NotificationsChangedEventType string

// EventNotificationsChanged is broadcast over ws.broadcast whenever a notification is recorded or acknowledged.
const EventNotificationsChanged NotificationsChangedEventType = "assistant_notifications"

// NotificationsChangedEvent tells full-access clients that the assistant notification log changed.
type NotificationsChangedEvent struct {
	Type NotificationsChangedEventType `json:"type"`
}

// NotificationID identifies one notification record in the unified assistant notification log.
type NotificationID string

// PushGateClass classifies why a notification is allowed to ring the phone when push grading is off
// (the default "only ring what needs the owner" policy). Unknown values from newer peers keep their
// raw string and report Valid() == false.
type PushGateClass string

const (
	PushGateDecision   PushGateClass = "decision"   // owner decision card (card ledger 1-6, ask_user, needs_user, escalated)
	PushGateSubscribed PushGateClass = "subscribed" // owner-subscribed alert/reminder (card ledger 7, scheduled/watch task, verified owner_quote)
	PushGateUrgent     PushGateClass = "urgent"     // explicit P0 urgency after track push_cap
	PushGateSilent     PushGateClass = "silent"     // non-decision, non-subscribed, non-P0: keep off phone, record in App notification list
)

// Valid reports whether c is a known push decision-rights gate class.
func (c PushGateClass) Valid() bool {
	switch c {
	case PushGateDecision, PushGateSubscribed, PushGateUrgent, PushGateSilent:
		return true
	default:
		return false
	}
}

// Held reasons recorded when the default decision-rights gate keeps a push off the phone (push grading off).
const (
	PushHeldDecisionGate                = "decision_gate_not_owner_action"
	PushHeldDecisionGateQuoteUnverified = "decision_gate_quote_unverified"
	PushHeldDecisionGateQuoteUsed       = "decision_gate_quote_used"
)

// ScheduledTaskID identifies a scheduled routine or one-off task.
type ScheduledTaskID string

// ScheduleRunID identifies one recorded execution of a scheduled task.
type ScheduleRunID string

// NotificationKind classifies a persisted assistant notification record. Unknown values from newer peers keep
// their raw string and report Valid() == false.
type NotificationKind string

const (
	NotificationKindNotifyUser  NotificationKind = "notify_user"
	NotificationKindRoutinePush NotificationKind = "routine_push"
)

// Valid reports whether k is a known notification kind.
func (k NotificationKind) Valid() bool {
	switch k {
	case NotificationKindNotifyUser, NotificationKindRoutinePush:
		return true
	default:
		return false
	}
}

// NotificationRunStatus classifies the execution status of a scheduled run attached to a notification record.
// Unknown values from newer peers keep their raw string and report Valid() == false.
type NotificationRunStatus string

const (
	NotificationRunStatusOK      NotificationRunStatus = "ok"
	NotificationRunStatusFailed  NotificationRunStatus = "failed"
	NotificationRunStatusSkipped NotificationRunStatus = "skipped"
)

// Valid reports whether s is a known notification run status.
func (s NotificationRunStatus) Valid() bool {
	switch s {
	case NotificationRunStatusOK, NotificationRunStatusFailed, NotificationRunStatusSkipped:
		return true
	default:
		return false
	}
}

// NotificationAckState classifies whether a notification record has been handled by the user.
// Unknown values from newer peers keep their raw string and report Valid() == false.
type NotificationAckState string

const (
	NotificationAckUnhandled NotificationAckState = "unhandled"
	NotificationAckHandled   NotificationAckState = "handled"
)

// Valid reports whether s is a known notification acknowledgment state.
func (s NotificationAckState) Valid() bool {
	switch s {
	case NotificationAckUnhandled, NotificationAckHandled:
		return true
	default:
		return false
	}
}

// NotificationAck holds a notification's acknowledgment state and the UTC timestamp when it was handled.
type NotificationAck struct {
	State NotificationAckState `json:"state"`
	At    time.Time            `json:"at,omitzero"`
}

// Handled reports whether the notification has been acknowledged as handled.
func (a NotificationAck) Handled() bool {
	return a.State == NotificationAckHandled
}

// UnhandledNotificationAck returns the unhandled acknowledgment state.
func UnhandledNotificationAck() NotificationAck {
	return NotificationAck{State: NotificationAckUnhandled}
}

// HandledNotificationAck returns the handled acknowledgment state stamped at at (UTC).
func HandledNotificationAck(at time.Time) NotificationAck {
	return NotificationAck{State: NotificationAckHandled, At: at.UTC()}
}

// NotificationRecord is one persisted notify_user or scheduled-task push record returned by
// GET /api/v1/assistant/notifications.
type NotificationRecord struct {
	ID                NotificationID        `json:"id"`
	Kind              NotificationKind      `json:"kind"`
	Source            string                `json:"source,omitempty"`
	Title             string                `json:"title"`
	Body              string                `json:"body,omitempty"`
	At                time.Time             `json:"at"`
	MachineID         wireids.MachineID     `json:"machine_id,omitempty"`
	SessionID         wireids.SessionID     `json:"session_id,omitempty"`
	ConversationTitle string                `json:"conversation_title,omitempty"`
	TodoID            wireids.TodoID        `json:"todo_id,omitempty"`
	TaskID            ScheduledTaskID       `json:"task_id,omitempty"`
	TaskTitle         string                `json:"task_title,omitempty"`
	RunID             ScheduleRunID         `json:"run_id,omitempty"`
	RunStatus         NotificationRunStatus `json:"run_status,omitempty"`
	Space             string                `json:"space,omitempty"`
	Held              bool                  `json:"held,omitempty"`
	HeldReason        string                `json:"held_reason,omitempty"`
	Ack               NotificationAck       `json:"ack"`
}

// NotificationsResponse answers GET /api/v1/assistant/notifications, newest first.
type NotificationsResponse struct {
	Notifications []NotificationRecord `json:"notifications"`
}

// NotificationAckRequest is the optional body of POST /api/v1/assistant/notifications/{id}/ack.
// Omitting State (or sending an empty string) defaults to NotificationAckHandled.
type NotificationAckRequest struct {
	State NotificationAckState `json:"state,omitempty"`
}

// NotificationAckResponse answers POST /api/v1/assistant/notifications/{id}/ack.
type NotificationAckResponse struct {
	Notification NotificationRecord `json:"notification"`
}

// ExternalReceipt is one deterministic terminal outcome for an owner-resolved outward-write approval.
type ExternalReceipt struct {
	ID    NotificationID `json:"id"`
	Code  string         `json:"code"`
	Title string         `json:"title"`
	Body  string         `json:"body"`
}
