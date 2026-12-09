// Package supervisionwire carries internal shadow audit records; it adds no client protocol.
//
//persona:layer contract
package supervisionwire

import (
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// NodeRecord augments the existing session-tree contract with independently
// established assistant identity. Supervisor is a routing spelling, never a ledger.
type NodeRecord struct {
	proto.SessionTreeNode
	Supervisor        string   `json:"supervisor,omitempty"`
	SupervisorAliases []string `json:"supervisor_aliases,omitempty"`
	Assistant         bool     `json:"assistant"`
}

// EntryRecord is an audit row, not a routing decision. Class distinguishes the
// legacy assignment's provenance; TreeStatus explains an absent tree supervisor.
type EntryRecord struct {
	TodoID          wireids.TodoID    `json:"todo_id"`
	Source          string            `json:"supervisor_source"`
	Stored          string            `json:"stored_supervisor"`
	LegacyEffective string            `json:"legacy_effective_supervisor"`
	Tree            string            `json:"tree_supervisor"`
	TreeMachine     wireids.MachineID `json:"tree_machine"`
	TreeSession     wireids.SessionID `json:"tree_session"`
	Class           string            `json:"class"`
	TreeStatus      string            `json:"tree_status"`
	Different       bool              `json:"different"`
}

// MetricsRecord counts comparisons, disagreements, failed reads and suppressed
// logs independently. Shadow errors never authorize or prevent a delivery.
type MetricsRecord struct {
	Compared, Different, Defaults, Overrides, Other, Errors, Suppressed uint64
}
