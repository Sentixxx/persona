package assistantwire

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// SessionTreeOperationID identifies one persisted node start or resume.
type SessionTreeOperationID string

// SessionTreeLaunchReservation identifies a child start or resume before the node is asked to run it.
type SessionTreeLaunchReservation struct {
	OperationID SessionTreeOperationID
	Target      wireids.SessionID
	Brief       string
	MachineCap  int
	StartParams json.RawMessage
	Resume      bool
}

// SessionTreeLaunchOperation records which starts have been sent and which still need a receipt.
type SessionTreeLaunchOperation struct {
	OperationID SessionTreeOperationID
	MachineID   wireids.MachineID
	SessionID   wireids.SessionID
	Target      wireids.SessionID
	Phase       string
	CreatedAt   time.Time
	StartParams json.RawMessage
	Resume      bool
}

const (
	SessionTreeLifecycleCapability = "session_tree_lifecycle_v1"
	DeviceSessionTreeIdleSend      = "session.tree.send_if_idle"
	DeviceSessionTreeWriterStart   = "session.tree.writer_start"
	DeviceSessionTreeProcess       = "session.tree.process"
	DeviceSessionTreeStop          = "session.tree.stop_if_idle"
	SessionTreeStartAbsent         = "absent"
	SessionTreeStartRefused        = "refused"

	SessionTreeLaunchReserved   = "reserved"
	SessionTreeLaunchDispatched = "dispatched"
	SessionTreeLaunchStarted    = "started"
	SessionTreeLaunchFailed     = "failed"

	DefaultSessionTreeEventLimit = 200
	MaxSessionTreeEventLimit     = 1000
)

// SessionTreeEventPage bounds one durable event read and continues after AfterID.
type SessionTreeEventPage struct {
	AfterID int64
	Limit   int
}

// Normalize clamps the page limit to [1, MaxSessionTreeEventLimit] and AfterID to >= 0.
func (p SessionTreeEventPage) Normalize() SessionTreeEventPage {
	if p.AfterID < 0 {
		p.AfterID = 0
	}
	if p.Limit <= 0 {
		p.Limit = DefaultSessionTreeEventLimit
	} else if p.Limit > MaxSessionTreeEventLimit {
		p.Limit = MaxSessionTreeEventLimit
	}
	return p
}

// SessionTreeBrief holds the first message until the node can accept it.
type SessionTreeBrief struct {
	Machine wireids.MachineID
	Target  wireids.SessionID
	Node    wireids.SessionID
	Text    string
}
