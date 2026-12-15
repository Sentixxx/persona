package fleetinventory

import (
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// SidebarPublisher serializes reads through delivery so an older total cannot follow a newer one. Its zero value is ready.
type SidebarPublisher struct {
	mu       sync.Mutex
	last     *assistantwire.Sidebar
	observed *assistantwire.Sidebar
}

// Publish sends the first total, then only changes; read must return the manager's current assistant view rows.
func (p *SidebarPublisher) Publish(manager string, read func() []proto.Session, send func(assistantwire.SidebarEvent)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.publish(manager, SidebarCount(read(), manager), send)
}

// Observe retains a requested view total without adding a broadcast or another inventory read.
func (p *SidebarPublisher) Observe(next assistantwire.Sidebar) {
	p.mu.Lock()
	p.observed = &next
	p.mu.Unlock()
}

// PublishObserved never invents zero before an inventory has supplied a total.
func (p *SidebarPublisher) PublishObserved(manager string, send func(assistantwire.SidebarEvent)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.observed != nil {
		p.publish(manager, *p.observed, send)
	}
}

func (p *SidebarPublisher) publish(manager string, next assistantwire.Sidebar, send func(assistantwire.SidebarEvent)) {
	p.observed = &next
	if p.last != nil && *p.last == next {
		return
	}
	send(assistantwire.SidebarEvent{Type: assistantwire.SettingsChangedEventType, Manager: assistantwire.ManagerID(manager), Sidebar: next})
	p.last = &next
}

// Reset republishes the total when a manager connection is restored.
func (p *SidebarPublisher) Reset() {
	p.mu.Lock()
	p.last = nil
	p.mu.Unlock()
}
