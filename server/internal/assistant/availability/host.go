// Package availability records reply, round, queue and supervision metrics.
//
//persona:layer application
package availability

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the component needs from the rest of the assistant.
type Host interface {
	platform.Base

	FullRole(r *http.Request) bool

	// AssistantConversation is Service.availabilityAssistantConversation (1 uses).
	AssistantConversation(machine string, session string) bool
	// Handle is Service.handle (1 uses).
	Handle(pattern string, fn http.HandlerFunc)
	// IsBackground is Service.isBackground (1 uses).
	IsBackground(ctx context.Context, id string) bool
	// IsLeader is Service.isLeader (1 uses).
	IsLeader(ctx context.Context, id string) bool
	// IsMain is Service.isMain (4 uses).
	IsMain(ctx context.Context, id string) bool
	// NodeSession is Service.nodeSession (2 uses).
	NodeSession(machine string, id string) (proto.Session, bool)
	// OpenTasks is Service.availOpenTasks (1 uses).
	OpenTasks() int
	// QueuedConversations is Service.availabilityQueued (1 uses).
	QueuedConversations(ctx context.Context, now time.Time) []QueuedNow
	// TaskAsks is Service.availabilityAsks (1 uses).
	TaskAsks(ctx context.Context, since time.Time) []TaskAsk
	// WorkEvent is Service.workEvent (4 uses).
	WorkEvent(machine string, session string, kind string, detail map[string]any)
	// WorkEvents is Service.availabilityWorkEvents (1 uses).
	WorkEvents(ctx context.Context, since time.Time) ([]db.WorkEvent, bool, error)
}

// Component holds the state that was Service's.
type Component struct {
	host  Host
	avail availBook
}

// New is the component on h.
func New(h Host) *Component { return &Component{host: h} }
