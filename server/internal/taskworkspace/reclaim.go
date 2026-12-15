package taskworkspace

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

type Retention = assistantwire.WorkspaceRetention
type RetentionSetting = assistantwire.WorkspaceRetentionSetting
type ReclaimWindow = assistantwire.WorkspaceReclaimWindow
type MergeProof = repositorywire.WorkspaceMergeProof
type ReclaimClaim = repositorywire.WorkspaceReclaimClaim
type ReclaimRequest = repositorywire.WorkspaceReclaimRequest

const (
	RetentionOff          = assistantwire.WorkspaceRetentionOff
	RetentionImmediate    = assistantwire.WorkspaceRetentionImmediate
	RetentionSettingKey   = assistantwire.WorkspaceRetentionSettingKey
	MaxRetentionHours     = assistantwire.MaxWorkspaceRetentionHours
	ReclaimMethod         = "reclaim"
	ReclaimPreviewMethod  = "reclaim-preview"
	ReclaimSelectedMethod = "reclaim-selected"
)

func RetentionFromLegacy(hours *int) Retention {
	return assistantwire.WorkspaceRetentionFromLegacy(hours)
}

// ReclaimCandidate is a workspace revision tied to one completion.
type ReclaimCandidate struct {
	record      Record
	closedAt    time.Time
	reopenEpoch int64
	aliases     []string
}

func NewReclaimCandidate(record Record, closedAt time.Time, reopenEpoch int64) ReclaimCandidate {
	return ReclaimCandidate{record: record, closedAt: closedAt, reopenEpoch: reopenEpoch}
}

func (c ReclaimCandidate) Snapshot() (Record, time.Time) { return c.record, c.closedAt }

func (c ReclaimCandidate) MatchesClosure(closedAt time.Time, reopenEpoch int64) bool {
	return c.closedAt.Equal(closedAt) && c.reopenEpoch == reopenEpoch
}

func (c ReclaimCandidate) WithRecord(record Record) ReclaimCandidate {
	c.record = record
	return c
}

func (c ReclaimCandidate) WithAliases(aliases []string) ReclaimCandidate {
	c.aliases = aliases
	return c
}

func (c ReclaimCandidate) OccupancyMachines() []string {
	return append([]string{c.record.Plan.Source.MachineID}, c.aliases...)
}

func (r Record) MatchesReclaimReceipt(reply Record) bool {
	return r.Plan.Source.MachineID != "" && reply.Plan.Source.MachineID == r.Plan.Source.MachineID &&
		r.WorkspaceID != "" && reply.WorkspaceID == r.WorkspaceID &&
		r.OperationID != "" && r.NodeOperationID == r.OperationID &&
		reply.OperationID == r.OperationID && reply.NodeOperationID == r.OperationID &&
		r.InputDigest != "" && reply.InputDigest == r.InputDigest &&
		r.Plan.Digest != "" && reply.Plan.Digest == r.Plan.Digest
}

// StorageTask is the Manager's view of a receipt's workspace and task.
type StorageTask struct {
	record      *Record
	title       string
	closedAt    time.Time
	reopenEpoch int64
	merges      []MergeProof
}

func NewStorageTask(r *Record, title string, closedAt time.Time, reopenEpoch int64, merges []MergeProof) StorageTask {
	return StorageTask{r, title, closedAt, reopenEpoch, merges}
}

func (s StorageTask) Snapshot() (r *Record, title string, closedAt time.Time, reopenEpoch int64, merges []MergeProof) {
	return s.record, s.title, s.closedAt, s.reopenEpoch, s.merges
}

// ClaimAttempt gives both claim modes their positive Node attempt number.
func ClaimAttempt(r Record) int64 {
	return max(r.ReclaimClaim.Attempt, -r.ReclaimClaim.Attempt)
}

func (r Record) ConflictingDeliveryMerges() bool {
	seen := make(map[string]bool, len(r.DeliveryMerges))
	for _, proof := range r.DeliveryMerges {
		if !proof.Valid() || seen[proof.PRURL] {
			return true
		}
		seen[proof.PRURL] = true
	}
	return false
}
