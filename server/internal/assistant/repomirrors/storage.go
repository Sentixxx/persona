package repomirrors

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// StorageInventory joins on-disk evidence to a bounded slice of the mirror
// ledger. An offline cache's last recorded size is never live disk usage.
func (c *Component) StorageInventory(ctx context.Context, report *proto.MachineGitStorageReport) {
	st, ok := c.host.Store().(interface {
		ListStorageRepoMirrors(context.Context, string, int) ([]repositorywire.RepoMirrorRecord, error)
	})
	if !ok {
		markMirrorInventoryUnavailable(report, "store_unavailable")
		return
	}
	rows, err := st.ListStorageRepoMirrors(ctx, report.MachineID.String(), proto.StorageInventoryLimit+1)
	if err != nil {
		markMirrorInventoryUnavailable(report, "store_unavailable")
		return
	}
	byRepo := make(map[repositorywire.RepositoryID]int, len(report.RepoMirrors))
	for i := range report.RepoMirrors {
		byRepo[report.RepoMirrors[i].RepoID] = i
	}
	for _, row := range rows {
		if i, exists := byRepo[row.RepoID]; exists {
			report.RepoMirrors[i].MirrorConfig = new(row)
			continue
		}
		if len(report.RepoMirrors) >= proto.StorageInventoryLimit {
			report.Partial = true
			continue
		}
		item := repositorywire.StorageResource{
			StorageTarget: repositorywire.StorageTarget{
				Kind: repositorywire.StorageRepoMirror, RepoID: row.RepoID,
				ResourceID: repositorywire.StorageResourceID(taskworkspace.Hash([]string{string(repositorywire.StorageRepoMirror), string(row.RepoID)})),
			},
			MirrorConfig: new(row), SkipReason: "not_on_disk",
		}
		if report.Unavailable != "" {
			item.SkipReason = report.Unavailable
		} else if report.Partial {
			item.SkipReason = "scan_budget"
		} else {
			item.MirrorPresence = repositorywire.StorageAbsent
		}
		report.RepoMirrors = append(report.RepoMirrors, item)
	}
	if len(rows) > proto.StorageInventoryLimit {
		markMirrorInventoryUnavailable(report, "scan_budget")
	}
}

func markMirrorInventoryUnavailable(report *proto.MachineGitStorageReport, reason string) {
	report.Partial = true
	for i := range report.RepoMirrors {
		item := &report.RepoMirrors[i]
		if item.SkipReason == "" && item.MirrorConfig == nil {
			item.SkipReason = reason
		}
	}
}

// RemoveStorageMirror uses the same exclusive removal path as Repositories.
// A new RPC method prevents a previous Node from ignoring the expected identity.
func (c *Component) RemoveStorageMirror(ctx context.Context, machine string, target repositorywire.StorageTarget,
	outcome repositorywire.RepoMirrorRemovalOutcome, updatedAt time.Time) repositorywire.StorageRemoval {
	item := repositorywire.StorageRemoval{ResourceID: target.ResourceID, Kind: target.Kind}
	if target.Kind != repositorywire.StorageRepoMirror || target.ExpectedVersion == "" || target.PhysicalIdentity == "" ||
		outcome != repositorywire.RepoMirrorCacheDeleted && outcome != repositorywire.RepoMirrorDisabled {
		item.SkipReason = "invalid_input"
		return item
	}
	repo := string(target.RepoID)
	release := c.activity.begin(machine, repo, true)
	if release == nil {
		item.SkipReason = "busy"
		return item
	}
	defer release()
	st, ok := c.host.Store().(interface {
		RepoMirror(context.Context, string, string) (*repositorywire.RepoMirrorRecord, error)
		FinishStorageMirrorRemoval(context.Context, string, string, time.Time, bool, time.Time) error
	})
	if !ok {
		item.SkipReason = "store_unavailable"
		return item
	}
	current, err := st.RepoMirror(ctx, machine, repo)
	if err != nil {
		item.SkipReason = "store_unavailable"
		return item
	}
	if (current == nil) != updatedAt.IsZero() || current != nil && !current.UpdatedAt.Equal(updatedAt) {
		item.SkipReason = "resource_changed"
		return item
	}
	if device, ok := c.host.Device(ctx, machine); !ok || !(device.Reachable || device.Online) {
		item.SkipReason = "node_unavailable"
		return item
	}
	var res repositorywire.MirrorRemoveResponse
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	err = c.host.Call(callCtx, machine, repositorywire.MethodRepoMirrorRemoveConfirmed, target, &res)
	cancel()
	if err != nil || res.RepoID != target.RepoID || res.Removed == (res.SkipReason != "") {
		item.SkipReason = "operation_unknown"
		return item
	}
	item.Removed, item.FreedBytes, item.SkipReason = res.Removed, res.MeasuredFreedBytes, res.SkipReason
	if !res.Removed {
		return item
	}
	saveCtx, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer done()
	if err := st.FinishStorageMirrorRemoval(saveCtx, machine, repo, updatedAt, outcome == repositorywire.RepoMirrorDisabled, c.clock()); err != nil {
		item.SkipReason = "persistence_failed"
		return item
	}
	item.MirrorAction = outcome
	return item
}
