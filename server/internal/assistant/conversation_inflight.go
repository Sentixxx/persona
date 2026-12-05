package assistant

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// conversationInflight counts the conversation writes out on a node right now, by the conversations they name
// (#18578). conversationWrites is held only over a write's availability check and its entry here, never across the
// node call itself: a slow node no longer holds the read lock for its whole call, so a deletion's Lock no longer waits
// behind it, and no other write waits behind that Lock. A deletion takes the lock and refuses (conversation_busy) a
// conversation a write is still out on; a write that enters after the deletion finds its tombstone in its check.
type conversationInflight struct {
	mu      sync.Mutex
	n       map[string]int
	changed chan struct{} // closed and replaced when a write leaves
}

// conversationDeleteDrain is how long a deletion waits, holding no lock, for the writes out on its conversation to
// come back before it takes the lock and checks again.
const conversationDeleteDrain = 2 * time.Second

// enter counts a write out on ids; the func it returns ends it (once).
func (c *conversationInflight) enter(ids [3]string) func() {
	c.mu.Lock()
	if c.n == nil {
		c.n = map[string]int{}
	}
	for _, id := range ids {
		if id != "" {
			c.n[id]++
		}
	}
	c.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			for _, id := range ids {
				if id == "" {
					continue
				}
				if c.n[id]--; c.n[id] <= 0 {
					delete(c.n, id)
				}
			}
			if c.changed != nil {
				close(c.changed)
				c.changed = nil
			}
			c.mu.Unlock()
		})
	}
}

// busy says whether a write is out on id.
func (c *conversationInflight) busy(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n[id] > 0
}

// drain waits, at most d or until ctx ends, for no write to be out on id.
func (c *conversationInflight) drain(ctx context.Context, id string, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		c.mu.Lock()
		if c.n[id] <= 0 {
			c.mu.Unlock()
			return
		}
		if c.changed == nil {
			c.changed = make(chan struct{})
		}
		wait := c.changed
		c.mu.Unlock()
		select {
		case <-wait:
		case <-t.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

// admitConversationWrite checks a write to the conversations params names under conversationWrites and counts it
// out on them; the func it returns ends it. check is the availability check (nil: none).
func (s *Service) admitConversationWrite(params any, check func() error) (func(), error) {
	s.conversationWrites.RLock()
	defer s.conversationWrites.RUnlock()
	if check != nil {
		if err := check(); err != nil {
			return func() {}, err
		}
	}
	return s.conversationsOut.enter(assistantwire.ConversationParamIDs(params)), nil
}
