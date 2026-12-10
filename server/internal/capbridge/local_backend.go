package capbridge

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/execpoolhost"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/proto"
)

// LocalBackend owns a workspace's state independently of the Assistant manager.
// One bridge process owns each file. Readers see the last committed snapshot while a write is in progress.
type LocalBackend struct {
	path string
	hub  *HTTPBackend

	writer sync.Mutex
	state  atomic.Pointer[localState]
}

type localState struct {
	Version      int                                                 `json:"version"`
	HybridSource string                                              `json:"hybrid_source,omitempty"`
	Revision     int64                                               `json:"pool_revision"`
	Pools        map[proto.ExecutionPoolID]proto.ExecutionPoolConfig `json:"pools"`
	Slots        map[string]localSlot                                `json:"slots"`
	Nodes        map[proto.EntityRef]proto.SessionTreeNode           `json:"nodes"`
	Events       map[proto.EntityRef][]proto.SessionTreeEvent        `json:"events"`
	Launches     map[string]launchReceipt                            `json:"launches"`
}

type localSlot struct {
	Kind    proto.ExecutionPoolKind `json:"kind"`
	Pool    proto.ExecutionPoolID   `json:"pool_id,omitempty"`
	Enabled bool                    `json:"enabled"`
}

type launchReceipt struct {
	Request  string                `json:"request"`
	Node     proto.EntityRef       `json:"node_ref,omitempty"`
	Pool     proto.ExecutionPoolID `json:"pool_id,omitempty"`
	Checkout *proto.WorktreeAdded  `json:"checkout,omitempty"`
	Machine  string                `json:"machine_id,omitempty"`
	BaseCWD  string                `json:"base_cwd,omitempty"`
}

const localStateVersion = 1

// NewLocalBackend opens an atomic JSON state file. With no Hub client, tree operations update local
// records only. A Hub client lets the backend start and resume sessions on the connected computers.
func NewLocalBackend(path string, hub *HTTPBackend) (*LocalBackend, error) {
	if path == "" {
		return nil, errors.New("a workspace state file is required")
	}
	var s localState
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("decode workspace state: %w", err)
		}
		if s.Version != localStateVersion {
			return nil, fmt.Errorf("unsupported workspace state version %d", s.Version)
		}
	case errors.Is(err, os.ErrNotExist):
		s.Version, s.Revision = localStateVersion, 1
	default:
		return nil, fmt.Errorf("read workspace state: %w", err)
	}
	initializeMap(&s.Pools)
	initializeMap(&s.Slots)
	initializeMap(&s.Nodes)
	initializeMap(&s.Events)
	initializeMap(&s.Launches)
	b := &LocalBackend{path: path, hub: hub}
	b.state.Store(&s)
	return b, nil
}

func initializeMap[K comparable, V any](m *map[K]V) {
	if *m == nil {
		*m = make(map[K]V)
	}
}

// Updates replace map entries. Values that contain slices are copied before modification
// or return to a caller, keeping the previous snapshot immutable.
func (b *LocalBackend) update(ctx context.Context, change func(*localState) error) error {
	b.writer.Lock()
	defer b.writer.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	next := *b.state.Load()
	next.Pools = maps.Clone(next.Pools)
	next.Slots = maps.Clone(next.Slots)
	next.Nodes = maps.Clone(next.Nodes)
	next.Events = maps.Clone(next.Events)
	next.Launches = maps.Clone(next.Launches)
	if err := change(&next); err != nil {
		return err
	}
	return b.commit(&next)
}

func (b *LocalBackend) commit(next *localState) error {
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(b.path), 0o700); err != nil {
		return err
	}
	if err := managerconf.WriteFileAtomic(b.path, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	b.state.Store(next)
	return nil
}

func localStatus(status int) error { return &upstreamError{status: status} }

func clonePool(p proto.ExecutionPoolConfig) proto.ExecutionPoolConfig {
	p.Machines = slices.Clone(p.Machines)
	p.Candidates = slices.Clone(p.Candidates)
	p.Aliases = slices.Clone(p.Aliases)
	return p
}

func (s *localState) activePools() map[proto.ExecutionPoolID]int {
	active := make(map[proto.ExecutionPoolID]int)
	for _, receipt := range s.Launches {
		if receipt.Pool == "" {
			continue
		}
		if node, ok := s.Nodes[receipt.Node]; ok && !node.State.Terminal() && !node.Hibernated {
			active[receipt.Pool]++
		}
	}
	return active
}

func (b *LocalBackend) Pools(context.Context) (proto.ExecutionPoolCatalogView, error) {
	s := b.state.Load()
	out := proto.ExecutionPoolCatalogView{
		Revision:  s.Revision,
		Pools:     make([]proto.ExecutionPoolView, 0, len(s.Pools)),
		Rollbacks: []proto.ExecutionPoolRevision{},
	}
	active := s.activePools()
	for _, id := range slices.Sorted(maps.Keys(s.Pools)) {
		p := s.Pools[id]
		free := -1
		if p.MaxConcurrentTasks > 0 {
			free = max(0, p.MaxConcurrentTasks-active[id])
		}
		out.Pools = append(out.Pools, proto.ExecutionPoolView{
			ExecutionPoolConfig: clonePool(p), ReadyMachines: []string{}, ActiveTasks: active[id], AvailableSlots: free,
		})
	}
	return out, nil
}

func (b *LocalBackend) SavePool(ctx context.Context, p proto.ExecutionPoolConfig) error {
	p.Kind = cmp.Or(p.Kind, proto.ExecutionPoolNode)
	if p.Kind == proto.ExecutionPoolNode {
		p.MemberMode = cmp.Or(p.MemberMode, proto.PoolMembersAutoMatching)
	}
	if !execpoolhost.ValidPoolID(string(p.ID)) || !p.Kind.Valid() || p.MaxConcurrentTasks < 0 ||
		p.Kind == proto.ExecutionPoolAPI && (p.MemberMode != "" || len(p.Machines) != 0) ||
		p.Kind == proto.ExecutionPoolNode && !p.MemberMode.Valid() {
		return localStatus(http.StatusBadRequest)
	}
	for _, id := range p.Machines {
		if !validSlotID(id) {
			return localStatus(http.StatusBadRequest)
		}
	}
	p.Source, p.LegacyRef, p.Updated = proto.PoolSourceExplicit, "", time.Now().UTC()
	return b.update(ctx, func(s *localState) error {
		for _, slot := range s.Slots {
			if slot.Pool == p.ID && slot.Kind != p.Kind {
				return localStatus(http.StatusConflict)
			}
		}
		s.Pools[p.ID] = clonePool(p)
		s.Revision++
		return nil
	})
}

func (b *LocalBackend) DeletePool(ctx context.Context, id proto.ExecutionPoolID) error {
	return b.update(ctx, func(s *localState) error {
		if _, ok := s.Pools[id]; !ok {
			return localStatus(http.StatusNotFound)
		}
		delete(s.Pools, id)
		for key, slot := range s.Slots {
			if slot.Pool == id {
				slot.Pool, slot.Enabled = "", false
				s.Slots[key] = slot
			}
		}
		s.Revision++
		return nil
	})
}

func (b *LocalBackend) Slots(context.Context) ([]Slot, error) {
	s := b.state.Load()
	out := make([]Slot, 0, len(s.Slots))
	for _, id := range slices.Sorted(maps.Keys(s.Slots)) {
		slot := s.Slots[id]
		out = append(out, NewSlot(id, "", slot.Kind, slot.Pool, slot.Enabled))
	}
	return out, nil
}

func (b *LocalBackend) SetSlot(ctx context.Context, id string, pool *proto.ExecutionPoolID, enabled *bool) error {
	if !validSlotID(id) || pool == nil && enabled == nil {
		return localStatus(http.StatusBadRequest)
	}
	return b.update(ctx, func(s *localState) error {
		slot, exists := s.Slots[id]
		if !exists && (pool == nil || *pool == "") {
			return localStatus(http.StatusNotFound)
		}
		if pool != nil {
			if *pool != "" {
				p, ok := s.Pools[*pool]
				if !ok || exists && slot.Kind != p.Kind {
					return localStatus(http.StatusBadRequest)
				}
				slot.Kind = p.Kind
			}
			slot.Pool, slot.Enabled = *pool, *pool != ""
		}
		if enabled != nil {
			if *enabled && slot.Pool == "" {
				return localStatus(http.StatusBadRequest)
			}
			slot.Enabled = *enabled
		}
		s.Slots[id] = slot
		return nil
	})
}
