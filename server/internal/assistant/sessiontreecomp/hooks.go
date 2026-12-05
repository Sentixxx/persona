package sessiontreecomp

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// Test hooks used solely by integration tests that still construct a full assistant.Service
// in package assistant. Production code never calls these (checked by
// TestComponentTestHooksAreNotCalledInProduction in internal/archguard).

const TestHookBackfillMarker = sessionTreeBackfillMarker

func TestHookOperationID(parts ...string) assistantwire.SessionTreeOperationID {
	return sessionTreeOperationID(parts...)
}

func TestHookApplyPermission(params map[string]any, write bool) {
	applySessionTreePermission(params, write)
}

func TestHookMakeEvent(ev proto.SessionTreeEvent) proto.SessionTreeEvent {
	return makeSessionTreeEvent(ev)
}

func (c *Component) TestHookPutNode(node proto.SessionTreeNode) {
	c.book.mu.Lock()
	defer c.book.mu.Unlock()
	c.book.ensureLocked()
	c.book.nodes[sessiontree.KeyOf(node)] = node
}

func (c *Component) TestHookUpdateNode(key sessiontree.NodeKey, fn func(*proto.SessionTreeNode)) {
	c.book.mu.Lock()
	defer c.book.mu.Unlock()
	c.book.ensureLocked()
	n := c.book.nodes[key]
	fn(&n)
	c.book.nodes[key] = n
}

func (c *Component) TestHookSetSessionStarted(key sessiontree.NodeKey, at time.Time) {
	c.rt.mu.Lock()
	defer c.rt.mu.Unlock()
	c.rt.ensureLocked()
	c.rt.sessionStarted[key] = at
}

func (c *Component) TestHookFindNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	return c.findSessionTreeNode(ctx, machine, session)
}

func (c *Component) TestHookBackfill(ctx context.Context) error {
	return c.backfillSessionTree(ctx)
}

func (c *Component) TestHookDeliverEvent(ctx context.Context, child proto.SessionTreeNode, ev proto.SessionTreeEvent) {
	c.deliverSessionTreeEvent(ctx, child, ev)
}

func (c *Component) TestHookReconcileLaunch(ctx context.Context, op assistantwire.SessionTreeLaunchOperation) {
	c.reconcileSessionTreeLaunch(ctx, op)
}

func (c *Component) TestHookReconcileLaunches(ctx context.Context) {
	c.reconcileSessionTreeLaunches(ctx)
}

func (c *Component) TestHookReconcilePublications(ctx context.Context, d assistantwire.DeviceSessions) {
	c.reconcileSessionTreePublications(ctx, d)
}

func (c *Component) TestHookDispatchRetry(ctx context.Context, n proto.SessionTreeNode, limit int) bool {
	return c.dispatchSessionTreeRetry(ctx, n, limit)
}

func (c *Component) TestHookDispatchHandoverPrompt(ctx context.Context, n proto.SessionTreeNode, handle string, kids []string) bool {
	return c.dispatchSessionTreeHandoverPrompt(ctx, n, handle, kids)
}

func (c *Component) TestHookFinishHandover(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	return c.finishSessionTreeHandover(ctx, node)
}
