package capbridge

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
)

// HybridBackend prefers the upstream capability and uses the local store when it is absent.
type HybridBackend struct {
	upstream Backend
	local    Backend
}

func NewHybridBackend(upstream, local Backend) *HybridBackend {
	return &HybridBackend{upstream: upstream, local: local}
}

func prefer[T any](ctx context.Context, b *HybridBackend, call func(Backend) (T, error)) (T, error) {
	v, err := call(b.upstream)
	if ctx.Err() == nil && unavailable(err) {
		return call(b.local)
	}
	return v, err
}

func preferWrite(ctx context.Context, b *HybridBackend, call func(Backend) error) error {
	_, err := prefer(ctx, b, func(target Backend) (struct{}, error) { return struct{}{}, call(target) })
	return err
}

func (b *HybridBackend) Pools(ctx context.Context) (proto.ExecutionPoolCatalogView, error) {
	return prefer(ctx, b, func(target Backend) (proto.ExecutionPoolCatalogView, error) { return target.Pools(ctx) })
}

func (b *HybridBackend) SavePool(ctx context.Context, pool proto.ExecutionPoolConfig) error {
	return preferWrite(ctx, b, func(target Backend) error { return target.SavePool(ctx, pool) })
}

func (b *HybridBackend) DeletePool(ctx context.Context, id proto.ExecutionPoolID) error {
	return preferWrite(ctx, b, func(target Backend) error { return target.DeletePool(ctx, id) })
}

func (b *HybridBackend) Slots(ctx context.Context) ([]Slot, error) {
	return prefer(ctx, b, func(target Backend) ([]Slot, error) { return target.Slots(ctx) })
}

func (b *HybridBackend) SetSlot(ctx context.Context, id string, pool *proto.ExecutionPoolID, enabled *bool) error {
	return preferWrite(ctx, b, func(target Backend) error { return target.SetSlot(ctx, id, pool, enabled) })
}

func (b *HybridBackend) Tree(ctx context.Context) (proto.SessionTreeListResponse, error) {
	return prefer(ctx, b, func(target Backend) (proto.SessionTreeListResponse, error) { return target.Tree(ctx) })
}

func (b *HybridBackend) Node(ctx context.Context, ref proto.SessionTreeResumeRequest) (proto.SessionTreeView, error) {
	return prefer(ctx, b, func(target Backend) (proto.SessionTreeView, error) { return target.Node(ctx, ref) })
}

func (b *HybridBackend) Root(ctx context.Context, req proto.SessionTreeRootRequest) (json.RawMessage, error) {
	return prefer(ctx, b, func(target Backend) (json.RawMessage, error) { return target.Root(ctx, req) })
}

func (b *HybridBackend) ConfigureNode(ctx context.Context, req proto.SessionTreeConfigRequest) (json.RawMessage, error) {
	return prefer(ctx, b, func(target Backend) (json.RawMessage, error) { return target.ConfigureNode(ctx, req) })
}

func (b *HybridBackend) SetNodeState(ctx context.Context, req NodeStateUpdate) (json.RawMessage, error) {
	return prefer(ctx, b, func(target Backend) (json.RawMessage, error) { return target.SetNodeState(ctx, req) })
}

func (b *HybridBackend) DeleteNode(ctx context.Context, ref proto.SessionTreeResumeRequest) error {
	return preferWrite(ctx, b, func(target Backend) error { return target.DeleteNode(ctx, ref) })
}

func (b *HybridBackend) Events(ctx context.Context, ref proto.EntityRef) ([]proto.SessionTreeEvent, error) {
	return prefer(ctx, b, func(target Backend) ([]proto.SessionTreeEvent, error) { return target.Events(ctx, ref) })
}

func (b *HybridBackend) Worktree(ctx context.Context, n proto.SessionTreeNode) ([]proto.SessionTreeDiffFile, error) {
	return b.upstream.Worktree(ctx, n)
}

func (b *HybridBackend) Spawn(ctx context.Context, req proto.SessionTreeSpawnRequest) (json.RawMessage, error) {
	return prefer(ctx, b, func(target Backend) (json.RawMessage, error) { return target.Spawn(ctx, req) })
}

func (b *HybridBackend) Resume(ctx context.Context, ref proto.SessionTreeResumeRequest) (json.RawMessage, error) {
	return prefer(ctx, b, func(target Backend) (json.RawMessage, error) { return target.Resume(ctx, ref) })
}

func (b *HybridBackend) Retry(ctx context.Context, ref proto.SessionTreeResumeRequest, pool proto.ExecutionPoolID,
	prompt, key string) (json.RawMessage, error) {
	return prefer(ctx, b, func(target Backend) (json.RawMessage, error) { return target.Retry(ctx, ref, pool, prompt, key) })
}

func (b *HybridBackend) Approve(ctx context.Context, ref proto.SessionTreeResumeRequest) (json.RawMessage, error) {
	return prefer(ctx, b, func(target Backend) (json.RawMessage, error) { return target.Approve(ctx, ref) })
}
