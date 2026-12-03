package assistantwire

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// SessionTreeOperationID identifies one persisted node launch.
type SessionTreeOperationID string

// SessionTreeLaunchReservation identifies a child start before the node is asked to run it.
type SessionTreeLaunchReservation struct {
	OperationID SessionTreeOperationID
	Target      wireids.SessionID
	Brief       string
	MachineCap  int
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
}

const (
	SessionTreeLaunchReserved   = "reserved"
	SessionTreeLaunchDispatched = "dispatched"
	SessionTreeLaunchStarted    = "started"
	SessionTreeLaunchFailed     = "failed"
)

// SessionTreeBrief holds the first message until the node can accept it.
type SessionTreeBrief struct {
	Machine wireids.MachineID
	Target  wireids.SessionID
	Node    wireids.SessionID
	Text    string
}
