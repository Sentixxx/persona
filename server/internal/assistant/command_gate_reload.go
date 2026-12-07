package assistant

import (
	"context"
	"os"
	"os/signal"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const defaultCommandGateReloadInterval = 5 * time.Second

// commandGatePolicyCache caches the file-only assistant.command_gate policy read from manager.json using
// os.Stat (mtime, size, and inode identity). On read or parse failure it fails closed by preserving the
// last valid policy (or the all-false zero policy before any valid read).
type commandGatePolicyCache struct {
	mu             sync.Mutex
	loaded         bool
	missing        bool
	info           os.FileInfo
	modTime        time.Time
	size           int64
	policy         proto.CommandGatePolicy
	errSeen        bool
	errInfo        os.FileInfo
	errModTime     time.Time
	errSize        int64
	broadcasted    proto.CommandGatePolicy
	broadcastedSet bool
}

func (c *commandGatePolicyCache) read(file string, force bool, logf func(string, ...any)) (proto.CommandGatePolicy, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if file == "" {
		return proto.CommandGatePolicy{}, false
	}
	info, err := os.Stat(file)
	if err != nil {
		if os.IsNotExist(err) {
			c.loaded, c.missing, c.info, c.modTime, c.size = true, true, nil, time.Time{}, 0
			c.errSeen, c.errInfo = false, nil
			c.policy = proto.CommandGatePolicy{}
			if !c.broadcastedSet {
				c.broadcasted, c.broadcastedSet = c.policy, true
			}
			return c.policy, c.policy != c.broadcasted
		}
		if !c.errSeen {
			c.errSeen = true
			if logf != nil {
				logf("assistant: %s: command_gate stat failed (%v); keeping previous policy", file, err)
			}
		}
		return c.policy, false
	}
	if !force && c.loaded && !c.missing && c.info != nil &&
		os.SameFile(c.info, info) && c.modTime.Equal(info.ModTime()) && c.size == info.Size() {
		return c.policy, c.broadcastedSet && c.policy != c.broadcasted
	}
	if !force && c.errSeen && c.errInfo != nil &&
		os.SameFile(c.errInfo, info) && c.errModTime.Equal(info.ModTime()) && c.errSize == info.Size() {
		return c.policy, false
	}
	policy, err := readCommandGatePolicy(file)
	if err != nil {
		c.errSeen, c.errInfo, c.errModTime, c.errSize = true, info, info.ModTime(), info.Size()
		if logf != nil {
			logf("assistant: %s: command_gate reload failed (%v); keeping previous policy", file, err)
		}
		return c.policy, false
	}
	c.loaded, c.missing, c.info, c.modTime, c.size = true, false, info, info.ModTime(), info.Size()
	c.errSeen, c.errInfo = false, nil
	c.policy = policy
	if !c.broadcastedSet {
		c.broadcasted, c.broadcastedSet = policy, true
	}
	return c.policy, c.policy != c.broadcasted
}

func (c *commandGatePolicyCache) takePendingBroadcast() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.broadcastedSet {
		c.broadcasted, c.broadcastedSet = c.policy, true
		return false
	}
	if c.policy == c.broadcasted {
		return false
	}
	c.broadcasted = c.policy
	return true
}

func (s *Service) commandGatePolicy() proto.CommandGatePolicy {
	policy, dirty := s.commandGate.read(s.repositoryConfig, false, s.logf)
	if dirty && s.commandGateWake != nil {
		select {
		case s.commandGateWake <- struct{}{}:
		default:
		}
	}
	return policy
}

func (s *Service) syncCommandGatePolicy(ctx context.Context, force bool) bool {
	s.commandGate.read(s.repositoryConfig, force, s.logf)
	if !s.commandGate.takePendingBroadcast() {
		return false
	}
	if _, err := s.invalidateAssistantLark(ctx); err != nil {
		s.logf("assistant: invalidate command gate policy: %v", err)
	}
	return true
}

func (s *Service) commandGateReloadInterval() time.Duration {
	if s.commandGateInterval > 0 {
		return s.commandGateInterval
	}
	return defaultCommandGateReloadInterval
}

// commandGateReloadLoop watches manager.json with a lightweight 5-second stat poll and SIGHUP (on Unix).
// Whenever assistant.command_gate changes, it broadcasts assistant.lark.invalidate to connected nodes so
// toggling a policy flag takes effect without restarting the manager.
func (s *Service) commandGateReloadLoop(ctx context.Context) {
	if s.repositoryConfig == "" {
		return
	}
	s.commandGate.read(s.repositoryConfig, false, s.logf)
	ticker := time.NewTicker(s.commandGateReloadInterval())
	defer ticker.Stop()

	sigs := make(chan os.Signal, 1)
	notifyCommandGateReloadSignals(sigs)
	defer signal.Stop(sigs)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.syncCommandGatePolicy(ctx, false)
		case <-sigs:
			s.syncCommandGatePolicy(ctx, true)
		case <-s.commandGateWake:
			s.syncCommandGatePolicy(ctx, false)
		}
	}
}
