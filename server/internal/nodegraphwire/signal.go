package nodegraphwire

import (
	"encoding/json"
	"time"
)

// Named identifier and version primitives (contract-bare-id compliant).
type (
	SignalID        string
	SignalKind      string
	SignalState     string
	IdempotencyKey  string
	CorrelationID   string
	LeaseOwner      string
	CommitID        string
	ClaimGeneration int64
	Epoch           int64
)

const (
	SignalRetryDue         SignalKind = "retry_due"
	SignalHibernateDue     SignalKind = "hibernate_due"
	SignalHandoverPrompt   SignalKind = "handover_prompt"
	SignalHandoverFinish   SignalKind = "handover_finish"
	SignalReportDeliver    SignalKind = "report_deliver"
	SignalOutboundDispatch SignalKind = "outbound_dispatch"
	SignalNodeWake         SignalKind = "node_wake"
)

const (
	SignalPending   SignalState = "pending"
	SignalLeased    SignalState = "leased"
	SignalDelivered SignalState = "delivered"
	SignalFenced    SignalState = "fenced"
	SignalDead      SignalState = "dead"
	SignalCancelled SignalState = "cancelled"
)

// GrantHop identifies one directed Connection and its expected Epoch along an Authority chain.
type GrantHop struct {
	Edge  ConnectionID `json:"edge"`
	Epoch Epoch        `json:"epoch,omitempty"`
}

// Authority records the ordered delegation chain and monotonic permission bounds backing a Signal or action.
type Authority struct {
	Principal NodeID     `json:"principal,omitempty"`
	Target    NodeID     `json:"target,omitempty"`
	Action    Action     `json:"action,omitempty"`
	Chain     []GrantHop `json:"chain,omitempty"`
	Perms     []Perm     `json:"perms,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// Signal is the persistent, time-scheduled, idempotent delivery unit flowing along the Node & Connection graph.
type Signal struct {
	ID             SignalID        `json:"id"`
	Kind           SignalKind      `json:"kind"`
	Src            NodeID          `json:"src,omitempty"`
	Dst            NodeID          `json:"dst"`
	DeliverAt      time.Time       `json:"deliver_at"`
	IdempotencyKey IdempotencyKey  `json:"idempotency_key"`
	CorrelationID  CorrelationID   `json:"correlation_id,omitempty"`
	Authority      Authority       `json:"authority,omitempty"`
	Epoch          Epoch           `json:"epoch,omitempty"`
	LeaseEdge      ConnectionID    `json:"lease_edge,omitempty"`
	State          SignalState     `json:"state"`
	Payload        json.RawMessage `json:"payload,omitempty"`
	Attempts       int             `json:"attempts,omitempty"`
	MaxAttempts    int             `json:"max_attempts,omitempty"`
	Generation     ClaimGeneration `json:"generation,omitempty"`
	LeaseOwner     LeaseOwner      `json:"lease_owner,omitempty"`
	LeaseUntil     *time.Time      `json:"lease_until,omitempty"`
	LastError      string          `json:"last_error,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
	DeliveredAt    *time.Time      `json:"delivered_at,omitempty"`
}

// Claim identifies a leased Signal delivery attempt with its fencing generation.
type Claim struct {
	SignalID   SignalID        `json:"signal_id"`
	Generation ClaimGeneration `json:"generation"`
}

// Delivery pairs a claimed Signal with its Claim token and lease deadline.
type Delivery struct {
	Signal     Signal    `json:"signal"`
	Claim      Claim     `json:"claim"`
	LeaseUntil time.Time `json:"lease_until"`
}

// SignalFilter selects signals matching non-zero fields.
type SignalFilter struct {
	Dst            *NodeID        `json:"dst,omitempty"`
	Kind           SignalKind     `json:"kind,omitempty"`
	State          SignalState    `json:"state,omitempty"`
	IdempotencyKey IdempotencyKey `json:"idempotency_key,omitempty"`
	DueBefore      *time.Time     `json:"due_before,omitempty"`
	Limit          int            `json:"limit,omitempty"`
}
