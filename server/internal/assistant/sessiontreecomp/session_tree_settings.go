package sessiontreecomp

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// sessionTreeRuntimeConfig returns the active session-tree runtime thresholds (hibernation,
// per-machine live child cap, retry backoff, and parent handover) from assistant settings,
// normalized with safe defaults and bounds. Follows the idle_compact_settings.go pattern.
func (c *Component) sessionTreeRuntimeConfig(ctx context.Context) proto.SessionTreeRuntimeConfig {
	c.rt.mu.Lock()
	override := c.rt.configOverride
	c.rt.mu.Unlock()
	if override != nil {
		return sessiontree.NormalizeRuntimeConfig(*override)
	}
	if !c.host.HasHub() && !c.host.HasStoreFn() {
		return sessiontree.DefaultRuntimeConfig()
	}
	cfg := c.host.SessionTreeRuntimeSetting(ctx)
	if cfg == nil {
		return sessiontree.DefaultRuntimeConfig()
	}
	return sessiontree.NormalizeRuntimeConfig(*cfg)
}

// updateSessionTreeRuntimeConfig persists updated session-tree runtime thresholds in assistant settings.
func (c *Component) updateSessionTreeRuntimeConfig(ctx context.Context, next proto.SessionTreeRuntimeConfig) (proto.SessionTreeRuntimeConfig, error) {
	norm := sessiontree.NormalizeRuntimeConfig(next)
	if !c.host.HasHub() && !c.host.HasStoreFn() {
		c.rt.mu.Lock()
		cp := norm
		c.rt.configOverride = &cp
		c.rt.mu.Unlock()
		return norm, nil
	}
	if err := c.host.SaveSessionTreeRuntimeSetting(ctx, norm); err != nil {
		return proto.SessionTreeRuntimeConfig{}, err
	}
	return norm, nil
}
