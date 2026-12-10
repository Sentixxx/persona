package capbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// HybridBackend chooses one workspace authority before serving requests. The choice
// is saved with local state so an outage or restart cannot fork the workspace.
type HybridBackend struct {
	upstream Backend
	local    *LocalBackend
	selectMu sync.Mutex
}

func NewHybridBackend(upstream Backend, local *LocalBackend) *HybridBackend {
	return &HybridBackend{upstream: upstream, local: local}
}

func (b *HybridBackend) authority(ctx context.Context) (Backend, error) {
	b.selectMu.Lock()
	defer b.selectMu.Unlock()

	state := b.local.state.Load()
	source := state.HybridSource
	if source == "" {
		source = "local"
		// Preserve data written by a bridge that predates the authority field.
		if b.upstream != nil && state.Revision <= 1 &&
			len(state.Pools)+len(state.Slots)+len(state.Nodes)+len(state.Events)+len(state.Launches) == 0 {
			// Probe collections before writing. Pools and trees belong together
			// because a tree dispatch resolves its execution pool in the same store.
			_, err := b.upstream.Pools(ctx)
			if err == nil {
				_, err = b.upstream.Tree(ctx)
			}
			switch {
			case err == nil:
				source = "upstream"
			case ctx.Err() != nil || !canSelectLocal(err):
				return nil, err
			}
		}
		if err := b.local.update(ctx, func(s *localState) error {
			s.HybridSource = source
			return nil
		}); err != nil {
			return nil, err
		}
	}
	switch source {
	case "local":
		return b.local, nil
	case "upstream":
		if b.upstream == nil {
			return nil, ErrUnavailable
		}
		return b.upstream, nil
	default:
		return nil, fmt.Errorf("invalid workspace authority %q", source)
	}
}

func useAuthority[T any](ctx context.Context, b *HybridBackend, call func(Backend) (T, error)) (T, error) {
	target, err := b.authority(ctx)
	if err != nil {
		var zero T
		return zero, err
	}
	return call(target)
}

func writeToAuthority(ctx context.Context, b *HybridBackend, call func(Backend) error) error {
	_, err := useAuthority(ctx, b, func(target Backend) (struct{}, error) { return struct{}{}, call(target) })
	return err
}

func (b *HybridBackend) Pools(ctx context.Context) (proto.ExecutionPoolCatalogView, error) {
	return useAuthority(ctx, b, func(target Backend) (proto.ExecutionPoolCatalogView, error) { return target.Pools(ctx) })
}

func (b *HybridBackend) SavePool(ctx context.Context, pool proto.ExecutionPoolConfig) error {
	return writeToAuthority(ctx, b, func(target Backend) error { return target.SavePool(ctx, pool) })
}

func (b *HybridBackend) DeletePool(ctx context.Context, id proto.ExecutionPoolID) error {
	return writeToAuthority(ctx, b, func(target Backend) error { return target.DeletePool(ctx, id) })
}

func (b *HybridBackend) Slots(ctx context.Context) ([]Slot, error) {
	return useAuthority(ctx, b, func(target Backend) ([]Slot, error) { return target.Slots(ctx) })
}

func (b *HybridBackend) SetSlot(ctx context.Context, id string, pool *proto.ExecutionPoolID, enabled *bool) error {
	return writeToAuthority(ctx, b, func(target Backend) error { return target.SetSlot(ctx, id, pool, enabled) })
}

func (b *HybridBackend) Tree(ctx context.Context) (proto.SessionTreeListResponse, error) {
	return useAuthority(ctx, b, func(target Backend) (proto.SessionTreeListResponse, error) { return target.Tree(ctx) })
}

func (b *HybridBackend) Node(ctx context.Context, ref proto.SessionTreeResumeRequest) (proto.SessionTreeView, error) {
	return useAuthority(ctx, b, func(target Backend) (proto.SessionTreeView, error) { return target.Node(ctx, ref) })
}

func (b *HybridBackend) Root(ctx context.Context, req proto.SessionTreeRootRequest) (json.RawMessage, error) {
	return useAuthority(ctx, b, func(target Backend) (json.RawMessage, error) { return target.Root(ctx, req) })
}

func (b *HybridBackend) ConfigureNode(ctx context.Context, req proto.SessionTreeConfigRequest) (json.RawMessage, error) {
	return useAuthority(ctx, b, func(target Backend) (json.RawMessage, error) { return target.ConfigureNode(ctx, req) })
}

func (b *HybridBackend) SetNodeState(ctx context.Context, req NodeStateUpdate) (json.RawMessage, error) {
	return useAuthority(ctx, b, func(target Backend) (json.RawMessage, error) { return target.SetNodeState(ctx, req) })
}

func (b *HybridBackend) DeleteNode(ctx context.Context, ref proto.SessionTreeResumeRequest) error {
	return writeToAuthority(ctx, b, func(target Backend) error { return target.DeleteNode(ctx, ref) })
}

func (b *HybridBackend) Events(ctx context.Context, ref proto.EntityRef) ([]proto.SessionTreeEvent, error) {
	return useAuthority(ctx, b, func(target Backend) ([]proto.SessionTreeEvent, error) { return target.Events(ctx, ref) })
}

func (b *HybridBackend) Worktree(ctx context.Context, n proto.SessionTreeNode) ([]proto.SessionTreeDiffFile, error) {
	return useAuthority(ctx, b, func(target Backend) ([]proto.SessionTreeDiffFile, error) { return target.Worktree(ctx, n) })
}

func (b *HybridBackend) Spawn(ctx context.Context, req proto.SessionTreeSpawnRequest) (json.RawMessage, error) {
	return useAuthority(ctx, b, func(target Backend) (json.RawMessage, error) { return target.Spawn(ctx, req) })
}

func (b *HybridBackend) Resume(ctx context.Context, ref proto.SessionTreeResumeRequest) (json.RawMessage, error) {
	return useAuthority(ctx, b, func(target Backend) (json.RawMessage, error) { return target.Resume(ctx, ref) })
}

func (b *HybridBackend) Retry(ctx context.Context, ref proto.SessionTreeResumeRequest, pool proto.ExecutionPoolID,
	prompt, key string) (json.RawMessage, error) {
	return useAuthority(ctx, b, func(target Backend) (json.RawMessage, error) { return target.Retry(ctx, ref, pool, prompt, key) })
}

func (b *HybridBackend) Approve(ctx context.Context, ref proto.SessionTreeResumeRequest) (json.RawMessage, error) {
	return useAuthority(ctx, b, func(target Backend) (json.RawMessage, error) { return target.Approve(ctx, ref) })
}
