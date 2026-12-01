package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// sessionTreeRuntimeConfig returns the active session-tree runtime thresholds (hibernation,
// per-machine live child cap, retry backoff, and parent handover) from assistant settings,
// normalized with safe defaults and bounds. Follows the idle_compact_settings.go pattern.
func (s *Service) sessionTreeRuntimeConfig(ctx context.Context) proto.SessionTreeRuntimeConfig {
	s.sessionTreeRT.mu.Lock()
	override := s.sessionTreeRT.configOverride
	s.sessionTreeRT.mu.Unlock()
	if override != nil {
		return sessiontree.NormalizeRuntimeConfig(*override)
	}
	if s.hub == nil && s.storeFn.Load() == nil {
		return sessiontree.DefaultRuntimeConfig()
	}
	cfg := s.settings(ctx).SessionTreeRuntime
	if cfg == nil {
		return sessiontree.DefaultRuntimeConfig()
	}
	return sessiontree.NormalizeRuntimeConfig(*cfg)
}

// updateSessionTreeRuntimeConfig persists updated session-tree runtime thresholds in assistant settings.
func (s *Service) updateSessionTreeRuntimeConfig(ctx context.Context, next proto.SessionTreeRuntimeConfig) (proto.SessionTreeRuntimeConfig, error) {
	norm := sessiontree.NormalizeRuntimeConfig(next)
	if s.hub == nil && s.storeFn.Load() == nil {
		s.sessionTreeRT.mu.Lock()
		cp := norm
		s.sessionTreeRT.configOverride = &cp
		s.sessionTreeRT.mu.Unlock()
		return norm, nil
	}
	_, err := s.updateSettings(ctx, func(st *Settings) error {
		cp := norm
		st.SessionTreeRuntime = &cp
		return nil
	})
	if err != nil {
		return proto.SessionTreeRuntimeConfig{}, err
	}
	return norm, nil
}
