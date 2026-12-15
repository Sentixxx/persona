package platformtest

import (
	"context"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/wireids"
	"slices"
	"strings"
	"sync"
	"time"
)

type MirrorRows struct {
	mmu           sync.Mutex
	mirrors       map[string]repository.RepoMirrorRecord
	EnrollmentErr error
}

func NewMirrorRows() *MirrorRows {
	return &MirrorRows{

		mirrors: map[string]repository.RepoMirrorRecord{},
	}
}

func mirrorKey(machineID, repoID string) string { return machineID + "\x00" + repoID }

func (m *MirrorRows) RepoMirror(_ context.Context, machineID, repoID string) (*repository.RepoMirrorRecord, error) {
	m.mmu.Lock()
	defer m.mmu.Unlock()
	rec, ok := m.mirrors[mirrorKey(machineID, repoID)]
	if !ok {
		return nil, nil
	}
	cp := rec
	return &cp, nil
}

func (m *MirrorRows) ListRepoMirrors(_ context.Context, machineID, repoID string) ([]repository.RepoMirrorRecord, error) {
	m.mmu.Lock()
	defer m.mmu.Unlock()
	out := []repository.RepoMirrorRecord{}
	for _, rec := range m.mirrors {
		if machineID != "" && rec.MachineID.String() != machineID {
			continue
		}
		if repoID != "" && string(rec.RepoID) != repoID {
			continue
		}
		out = append(out, rec)
	}
	slices.SortFunc(out, func(a, b repository.RepoMirrorRecord) int {
		if a.MachineID != b.MachineID {
			return strings.Compare(a.MachineID.String(), b.MachineID.String())
		}
		return strings.Compare(string(a.RepoID), string(b.RepoID))
	})
	return out, nil
}

func (m *MirrorRows) CreateOnDemandRepoMirror(_ context.Context, machineID, repoID string, policy repository.RepoMirrorDefaultPolicy, now time.Time) (*repository.RepoMirrorRecord, error) {
	m.mmu.Lock()
	defer m.mmu.Unlock()
	if m.EnrollmentErr != nil {
		return nil, m.EnrollmentErr
	}
	key := mirrorKey(machineID, repoID)
	rec, ok := m.mirrors[key]
	if !ok {
		rec = repository.RepoMirrorRecord{
			MachineID:           wireids.MachineID(machineID),
			RepoID:              repository.RepositoryID(repoID),
			Enabled:             true,
			AutoSync:            policy.Mode == repository.RepoMirrorAutoSync,
			SyncIntervalMinutes: policy.SyncIntervalMinutes,
			UpdatedAt:           now,
		}
		if rec.AutoSync {
			rec.NextSyncAt = now.Add(time.Duration(rec.SyncIntervalMinutes) * time.Minute)
		}
		m.mirrors[key] = rec
	}
	return &rec, nil
}

func (m *MirrorRows) ListDueAutoSyncRepoMirrors(_ context.Context, now time.Time) ([]repository.RepoMirrorRecord, error) {
	m.mmu.Lock()
	defer m.mmu.Unlock()
	out := []repository.RepoMirrorRecord{}
	for _, rec := range m.mirrors {
		if !rec.Enabled || !rec.AutoSync || rec.ManualOnly {
			continue
		}
		if rec.NextSyncAt.IsZero() || !rec.NextSyncAt.After(now) {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (m *MirrorRows) UpsertRepoMirrorConfig(_ context.Context, cfg repository.RepoMirrorRecord) (repository.RepoMirrorRecord, error) {
	m.mmu.Lock()
	defer m.mmu.Unlock()
	key := mirrorKey(cfg.MachineID.String(), string(cfg.RepoID))
	existing, ok := m.mirrors[key]
	if ok {
		existing.Enabled = cfg.Enabled
		existing.AutoSync = cfg.AutoSync
		existing.ManualOnly = cfg.ManualOnly
		existing.SyncIntervalMinutes = cfg.SyncIntervalMinutes
		existing.NextSyncAt = cfg.NextSyncAt
		if !cfg.Enabled || !cfg.AutoSync {
			existing.ConsecutiveFailures = 0
		}
		if !cfg.UpdatedAt.After(existing.UpdatedAt) {
			cfg.UpdatedAt = existing.UpdatedAt.Add(time.Microsecond)
		}
		existing.UpdatedAt = cfg.UpdatedAt
		m.mirrors[key] = existing
		return existing, nil
	}
	m.mirrors[key] = cfg
	return cfg, nil
}

func (m *MirrorRows) SaveRepoMirrorSyncResult(_ context.Context, machineID, repoID string, res repository.RepoMirrorSyncUpdate) error {
	m.mmu.Lock()
	defer m.mmu.Unlock()
	key := mirrorKey(machineID, repoID)
	rec, ok := m.mirrors[key]
	if !ok || !rec.Enabled || !rec.UpdatedAt.Equal(res.ExpectedUpdatedAt) {
		return nil
	}
	if res.LastSyncedAt != nil {
		rec.LastSyncedAt = res.LastSyncedAt.UTC()
	}
	if res.LastHeadCommit != "" {
		rec.LastHeadCommit = res.LastHeadCommit
	}
	if res.LastDefaultRef != "" {
		rec.LastDefaultRef = res.LastDefaultRef
	}
	rec.LastError = res.LastError
	if res.HasDiskBytes {
		rec.DiskBytes = res.DiskBytes
	}
	rec.ConsecutiveFailures = res.ConsecutiveFailures
	rec.NextSyncAt = time.Time{}
	if res.NextSyncAt != nil {
		rec.NextSyncAt = *res.NextSyncAt
	}
	if !res.UpdatedAt.After(rec.UpdatedAt) {
		res.UpdatedAt = rec.UpdatedAt.Add(time.Microsecond)
	}
	rec.UpdatedAt = res.UpdatedAt
	m.mirrors[key] = rec
	return nil
}

func (m *MirrorRows) DeleteRepoMirror(_ context.Context, machineID, repoID string) error {
	m.mmu.Lock()
	defer m.mmu.Unlock()
	delete(m.mirrors, mirrorKey(machineID, repoID))
	return nil
}
