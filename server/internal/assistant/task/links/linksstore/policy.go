// Package linksstore installs the manager's task-link decisions at the database boundary.
//
//persona:layer application
package linksstore

import (
	"github.com/nwverse/persona/server/internal/assistant/task/evidence/evidencestore"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/links/linksadapt"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
)

// Policy is the stateless bridge from database contracts to the link domain adapter.
type Policy struct{}

// Install registers the same pure policy for pool-backed stores and caller-owned transactions.
func Install() {
	evidencestore.Install()
	db.RegisterTaskLinkGovernance(Policy{})
	db.RegisterTodoNodeBindingWriter(Policy{})
}

func storeDecision(decision linksadapt.Record) db.TaskLinkDecision {
	return db.TaskLinkDecision{Lifecycle: db.TaskLinkLifecycle{State: decision.State, SourceKind: decision.SourceKind, Confidence: decision.Confidence, RejectedAt: decision.RejectedAt}, ShouldWrite: decision.ShouldWrite, BlockedByTombstone: decision.BlockedByTombstone}
}

// Decide evaluates a guarded upsert.
func (Policy) Decide(current *db.TaskLinkLifecycle, source, confidence string, automatic bool, at time.Time) (db.TaskLinkDecision, error) {
	var record *linksadapt.Record
	if current != nil {
		converted := adaptLifecycle(*current)
		record = &converted
	}
	decision, err := linksadapt.DecideRecord(record, source, confidence, automatic, instant.At(at))
	return storeDecision(decision), err
}

// Confirm evaluates an explicit owner confirmation.
func (Policy) Confirm(current db.TaskLinkLifecycle, at time.Time) (db.TaskLinkDecision, error) {
	decision, err := linksadapt.ConfirmRecord(adaptLifecycle(current), instant.At(at))
	return storeDecision(decision), err
}

// Reject evaluates an explicit owner rejection.
func (Policy) Reject(current db.TaskLinkLifecycle, at time.Time) (db.TaskLinkDecision, error) {
	decision, err := linksadapt.RejectRecord(adaptLifecycle(current), instant.At(at))
	return storeDecision(decision), err
}

// AllowsAutomation permits side effects only after validating a confirmed state.
func (Policy) AllowsAutomation(state string) (bool, error) {
	record, err := linksadapt.AllowsAutomationRecord(state)
	return record.AllowsAutomation, err
}

func adaptLifecycle(current db.TaskLinkLifecycle) linksadapt.Record {
	return linksadapt.Record{State: current.State, SourceKind: current.SourceKind, Confidence: current.Confidence, RejectedAt: current.RejectedAt}
}
