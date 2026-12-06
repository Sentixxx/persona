package nodegraph

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/nodegraphwire"
)

type connTriplet struct {
	src  nodegraphwire.NodeID
	dst  nodegraphwire.NodeID
	kind nodegraphwire.ConnectionKind
}

// MemGraph is a thread-safe in-memory implementation of Port and HookSink.
// It never holds its internal mutex across Subscriber, Decorator, or PolicyHook callbacks.
type MemGraph struct {
	mu            sync.RWMutex
	nodes         map[nodegraphwire.NodeID]nodegraphwire.Node
	conns         map[nodegraphwire.ConnectionID]nodegraphwire.Connection
	connByTriplet map[connTriplet]nodegraphwire.ConnectionID
	constraints   []Constraint
	subscribers   []Subscriber
	decorators    []Decorator
	policyHooks   []PolicyHook
	seq           atomic.Int64
}

// NewMemGraph constructs an empty thread-safe MemGraph.
func NewMemGraph() *MemGraph {
	return &MemGraph{
		nodes:         make(map[nodegraphwire.NodeID]nodegraphwire.Node),
		conns:         make(map[nodegraphwire.ConnectionID]nodegraphwire.Connection),
		connByTriplet: make(map[connTriplet]nodegraphwire.ConnectionID),
	}
}

// RegisterConstraint registers c to validate connection puts and removals.
func (g *MemGraph) RegisterConstraint(c Constraint) {
	if c == nil {
		return
	}
	name := ""
	if named, ok := c.(interface{ Name() string }); ok {
		name = named.Name()
	}
	typeName := fmt.Sprintf("%T", c)
	g.mu.Lock()
	for _, existing := range g.constraints {
		if name != "" {
			if en, ok := existing.(interface{ Name() string }); ok && en.Name() == name {
				g.mu.Unlock()
				return
			}
			continue
		}
		if fmt.Sprintf("%T", existing) == typeName {
			g.mu.Unlock()
			return
		}
	}
	g.constraints = append(g.constraints, c)
	g.mu.Unlock()
}

// RegisterSubscriber registers s to receive graph events outside MemGraph.mu.
func (g *MemGraph) RegisterSubscriber(s Subscriber) {
	if s == nil {
		return
	}
	g.mu.Lock()
	for _, existing := range g.subscribers {
		if existing.Name() == s.Name() && s.Name() != "" {
			g.mu.Unlock()
			return
		}
	}
	g.subscribers = append(g.subscribers, s)
	g.mu.Unlock()
}

// RegisterDecorator registers d to annotate nodes on Decorate calls.
func (g *MemGraph) RegisterDecorator(d Decorator) {
	if d == nil {
		return
	}
	g.mu.Lock()
	for _, existing := range g.decorators {
		if existing.Key() == d.Key() && d.Key() != "" {
			g.mu.Unlock()
			return
		}
	}
	g.decorators = append(g.decorators, d)
	g.mu.Unlock()
}

type namedPolicyHook interface {
	Name() string
}

// RegisterPolicyHook registers p to evaluate authorization queries in Can.
func (g *MemGraph) RegisterPolicyHook(p PolicyHook) {
	if p == nil {
		return
	}
	g.mu.Lock()
	if np, ok := p.(namedPolicyHook); ok && np.Name() != "" {
		for _, existing := range g.policyHooks {
			if ep, ok := existing.(namedPolicyHook); ok && ep.Name() == np.Name() {
				g.mu.Unlock()
				return
			}
		}
	}
	g.policyHooks = append(g.policyHooks, p)
	g.mu.Unlock()
}

// GetNode returns a cloned copy of the node with id, or nil if absent.
func (g *MemGraph) GetNode(_ context.Context, id nodegraphwire.NodeID) (*nodegraphwire.Node, error) {
	g.mu.RLock()
	n, ok := g.nodes[id]
	g.mu.RUnlock()
	if !ok {
		return nil, nil
	}
	cp := cloneNode(n)
	return &cp, nil
}

// ListNodes returns all nodes matching filter in deterministic ID order.
func (g *MemGraph) ListNodes(_ context.Context, filter nodegraphwire.NodeFilter) ([]nodegraphwire.Node, error) {
	g.mu.RLock()
	var out []nodegraphwire.Node
	for _, n := range g.nodes {
		if matchesNodeFilter(n, filter) {
			out = append(out, cloneNode(n))
		}
	}
	g.mu.RUnlock()
	slices.SortFunc(out, func(a, b nodegraphwire.Node) int {
		return cmp.Compare(a.ID.String(), b.ID.String())
	})
	return out, nil
}

// ListConnections returns all connections matching filter in deterministic ID order.
func (g *MemGraph) ListConnections(_ context.Context, filter nodegraphwire.ConnFilter) ([]nodegraphwire.Connection, error) {
	g.mu.RLock()
	var out []nodegraphwire.Connection
	for _, c := range g.conns {
		if matchesConnFilter(c, filter) {
			out = append(out, cloneConn(c))
		}
	}
	g.mu.RUnlock()
	slices.SortFunc(out, func(a, b nodegraphwire.Connection) int {
		return cmp.Compare(a.ID, b.ID)
	})
	return out, nil
}

// Can evaluates action from src to dst against registered PolicyHooks.
func (g *MemGraph) Can(ctx context.Context, src, dst nodegraphwire.NodeID, action nodegraphwire.Action) (nodegraphwire.Decision, error) {
	return evalPolicyHooks(ctx, g, g.snapshotPolicyHooks(), src, dst, action)
}

// Decorate runs registered Decorators for ids outside MemGraph.mu.
func (g *MemGraph) Decorate(ctx context.Context, ids []nodegraphwire.NodeID) (map[nodegraphwire.NodeID][]nodegraphwire.NodeDecoration, error) {
	return runDecorators(ctx, g.snapshotDecorators(), ids)
}

// UpsertNode inserts or updates node and notifies subscribers outside MemGraph.mu.
func (g *MemGraph) UpsertNode(ctx context.Context, node nodegraphwire.Node) (nodegraphwire.Node, error) {
	if node.ID.IsZero() {
		return nodegraphwire.Node{}, fmt.Errorf("nodegraph: node id is required")
	}
	now := time.Now().UTC()
	g.mu.Lock()
	prev, existed := g.nodes[node.ID]
	saved := cloneNode(node)
	if saved.Kind == "" {
		saved.Kind = saved.ID.Kind
	}
	if existed && !prev.CreatedAt.IsZero() {
		saved.CreatedAt = prev.CreatedAt
	} else if saved.CreatedAt.IsZero() {
		saved.CreatedAt = now
	}
	if saved.UpdatedAt.IsZero() {
		saved.UpdatedAt = now
	}
	g.nodes[saved.ID] = cloneNode(saved)
	subs := slices.Clone(g.subscribers)
	g.mu.Unlock()

	kind := nodegraphwire.NodeUpserted
	if existed && prev.State != saved.State {
		kind = nodegraphwire.NodeStateChanged
	}
	g.notifySubscribers(ctx, subs, nodegraphwire.Event{
		ID:        g.nextEventID(),
		Kind:      kind,
		Seq:       g.seq.Add(1),
		Timestamp: now,
		NodeID:    saved.ID,
	})
	return saved, nil
}

// PutConnection validates constraints, persists conn atomically, and notifies subscribers outside MemGraph.mu.
// For single-target functional edges (ConnParent, ConnBelongsTo), any previous edge of the same kind from conn.Src
// to a different Dst is validated for removal and replaced atomically.
func (g *MemGraph) PutConnection(ctx context.Context, conn nodegraphwire.Connection) (nodegraphwire.Connection, error) {
	if conn.Src.IsZero() || conn.Dst.IsZero() || conn.Kind == "" {
		return nodegraphwire.Connection{}, fmt.Errorf("nodegraph: connection src, dst, and kind are required")
	}
	now := time.Now().UTC()
	g.mu.Lock()
	lr := &lockedMemReader{g: g}
	var replaced []nodegraphwire.Connection
	if conn.Kind == nodegraphwire.ConnParent || conn.Kind == nodegraphwire.ConnBelongsTo {
		for _, existing := range g.conns {
			if existing.Src == conn.Src && existing.Kind == conn.Kind && existing.Dst != conn.Dst {
				if err := g.validateRemoveLocked(ctx, lr, existing); err != nil {
					g.mu.Unlock()
					return nodegraphwire.Connection{}, err
				}
				replaced = append(replaced, existing)
			}
		}
	}

	next := cloneConn(conn)
	triplet := connTriplet{src: next.Src, dst: next.Dst, kind: next.Kind}
	if prevID, ok := g.connByTriplet[triplet]; ok {
		prev := g.conns[prevID]
		if next.ID == "" {
			next.ID = prev.ID
		}
		if prev.CreatedAt.IsZero() {
			next.CreatedAt = now
		} else {
			next.CreatedAt = prev.CreatedAt
		}
		next.Revision = prev.Revision + 1
	} else {
		if next.ID == "" {
			next.ID = defaultConnectionID(next.Src, next.Kind, next.Dst)
		}
		if next.CreatedAt.IsZero() {
			next.CreatedAt = now
		}
		if next.Revision <= 0 {
			next.Revision = 1
		}
	}
	if next.UpdatedAt.IsZero() {
		next.UpdatedAt = now
	}
	if err := g.validatePutLocked(ctx, lr, next); err != nil {
		g.mu.Unlock()
		return nodegraphwire.Connection{}, err
	}
	for _, old := range replaced {
		delete(g.conns, old.ID)
		delete(g.connByTriplet, connTriplet{src: old.Src, dst: old.Dst, kind: old.Kind})
	}
	g.conns[next.ID] = cloneConn(next)
	g.connByTriplet[triplet] = next.ID
	subs := slices.Clone(g.subscribers)
	g.mu.Unlock()

	for _, old := range replaced {
		cp := cloneConn(old)
		g.notifySubscribers(ctx, subs, nodegraphwire.Event{
			ID:        g.nextEventID(),
			Kind:      nodegraphwire.ConnectionRemoved,
			Seq:       g.seq.Add(1),
			Timestamp: now,
			NodeID:    cp.Src,
			Conn:      &cp,
		})
	}
	cp := cloneConn(next)
	g.notifySubscribers(ctx, subs, nodegraphwire.Event{
		ID:        g.nextEventID(),
		Kind:      nodegraphwire.ConnectionPut,
		Seq:       g.seq.Add(1),
		Timestamp: now,
		NodeID:    cp.Src,
		Conn:      &cp,
	})
	return next, nil
}

// RemoveConnection validates removal constraints and deletes the connection with id.
func (g *MemGraph) RemoveConnection(ctx context.Context, id nodegraphwire.ConnectionID) error {
	now := time.Now().UTC()
	g.mu.Lock()
	prev, ok := g.conns[id]
	if !ok {
		g.mu.Unlock()
		return nil
	}
	lr := &lockedMemReader{g: g}
	if err := g.validateRemoveLocked(ctx, lr, prev); err != nil {
		g.mu.Unlock()
		return err
	}
	delete(g.conns, id)
	delete(g.connByTriplet, connTriplet{src: prev.Src, dst: prev.Dst, kind: prev.Kind})
	subs := slices.Clone(g.subscribers)
	g.mu.Unlock()

	cp := cloneConn(prev)
	g.notifySubscribers(ctx, subs, nodegraphwire.Event{
		ID:        g.nextEventID(),
		Kind:      nodegraphwire.ConnectionRemoved,
		Seq:       g.seq.Add(1),
		Timestamp: now,
		NodeID:    cp.Src,
		Conn:      &cp,
	})
	return nil
}

// RemoveConnections validates removal constraints and deletes all connections matching filter.
func (g *MemGraph) RemoveConnections(ctx context.Context, filter nodegraphwire.ConnFilter) error {
	now := time.Now().UTC()
	g.mu.Lock()
	lr := &lockedMemReader{g: g}
	var targets []nodegraphwire.Connection
	for _, c := range g.conns {
		if matchesConnFilter(c, filter) {
			if err := g.validateRemoveLocked(ctx, lr, c); err != nil {
				g.mu.Unlock()
				return err
			}
			targets = append(targets, c)
		}
	}
	for _, c := range targets {
		delete(g.conns, c.ID)
		delete(g.connByTriplet, connTriplet{src: c.Src, dst: c.Dst, kind: c.Kind})
	}
	subs := slices.Clone(g.subscribers)
	g.mu.Unlock()

	for _, c := range targets {
		cp := cloneConn(c)
		g.notifySubscribers(ctx, subs, nodegraphwire.Event{
			ID:        g.nextEventID(),
			Kind:      nodegraphwire.ConnectionRemoved,
			Seq:       g.seq.Add(1),
			Timestamp: now,
			NodeID:    cp.Src,
			Conn:      &cp,
		})
	}
	return nil
}

// Emit delivers ev to all registered Subscribers outside MemGraph.mu.
func (g *MemGraph) Emit(ctx context.Context, ev nodegraphwire.Event) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	ev.Seq = g.seq.Add(1)
	if ev.ID == "" {
		ev.ID = nodegraphwire.EventID(fmt.Sprintf("gev_%d", ev.Seq))
	}
	g.mu.RLock()
	subs := slices.Clone(g.subscribers)
	g.mu.RUnlock()
	g.notifySubscribers(ctx, subs, ev)
}

func (g *MemGraph) nextEventID() nodegraphwire.EventID {
	return nodegraphwire.EventID(fmt.Sprintf("gev_%d", g.seq.Load()+1))
}

func (g *MemGraph) validatePutLocked(ctx context.Context, r Reader, next nodegraphwire.Connection) error {
	for _, c := range g.constraints {
		if slices.Contains(c.Kinds(), next.Kind) {
			if err := c.ValidatePut(ctx, r, cloneConn(next)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *MemGraph) validateRemoveLocked(ctx context.Context, r Reader, prev nodegraphwire.Connection) error {
	for _, c := range g.constraints {
		if slices.Contains(c.Kinds(), prev.Kind) {
			if err := c.ValidateRemove(ctx, r, cloneConn(prev)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *MemGraph) validatePutWithReader(ctx context.Context, r Reader, next nodegraphwire.Connection) error {
	g.mu.RLock()
	constraints := slices.Clone(g.constraints)
	g.mu.RUnlock()
	for _, c := range constraints {
		if slices.Contains(c.Kinds(), next.Kind) {
			if err := c.ValidatePut(ctx, r, cloneConn(next)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *MemGraph) validateRemoveWithReader(ctx context.Context, r Reader, prev nodegraphwire.Connection) error {
	g.mu.RLock()
	constraints := slices.Clone(g.constraints)
	g.mu.RUnlock()
	for _, c := range constraints {
		if slices.Contains(c.Kinds(), prev.Kind) {
			if err := c.ValidateRemove(ctx, r, cloneConn(prev)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *MemGraph) snapshotSubscribers() []Subscriber {
	g.mu.RLock()
	subs := slices.Clone(g.subscribers)
	g.mu.RUnlock()
	return subs
}

func (g *MemGraph) snapshotDecorators() []Decorator {
	g.mu.RLock()
	decs := slices.Clone(g.decorators)
	g.mu.RUnlock()
	return decs
}

func (g *MemGraph) snapshotPolicyHooks() []PolicyHook {
	g.mu.RLock()
	hooks := slices.Clone(g.policyHooks)
	g.mu.RUnlock()
	return hooks
}

func (g *MemGraph) notifySubscribers(ctx context.Context, subs []Subscriber, ev nodegraphwire.Event) {
	for _, s := range subs {
		s.OnGraphEvent(ctx, ev)
	}
}

// lockedMemReader serves Reader queries while MemGraph.mu is already held by the caller.
type lockedMemReader struct {
	g *MemGraph
}

func (r *lockedMemReader) GetNode(_ context.Context, id nodegraphwire.NodeID) (*nodegraphwire.Node, error) {
	n, ok := r.g.nodes[id]
	if !ok {
		return nil, nil
	}
	cp := cloneNode(n)
	return &cp, nil
}

func (r *lockedMemReader) ListNodes(_ context.Context, filter nodegraphwire.NodeFilter) ([]nodegraphwire.Node, error) {
	var out []nodegraphwire.Node
	for _, n := range r.g.nodes {
		if matchesNodeFilter(n, filter) {
			out = append(out, cloneNode(n))
		}
	}
	slices.SortFunc(out, func(a, b nodegraphwire.Node) int {
		return cmp.Compare(a.ID.String(), b.ID.String())
	})
	return out, nil
}

func (r *lockedMemReader) ListConnections(_ context.Context, filter nodegraphwire.ConnFilter) ([]nodegraphwire.Connection, error) {
	var out []nodegraphwire.Connection
	for _, c := range r.g.conns {
		if matchesConnFilter(c, filter) {
			out = append(out, cloneConn(c))
		}
	}
	slices.SortFunc(out, func(a, b nodegraphwire.Connection) int {
		return cmp.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (r *lockedMemReader) Can(ctx context.Context, src, dst nodegraphwire.NodeID, action nodegraphwire.Action) (nodegraphwire.Decision, error) {
	return evalPolicyHooks(ctx, r, r.g.policyHooks, src, dst, action)
}

func (r *lockedMemReader) Decorate(ctx context.Context, ids []nodegraphwire.NodeID) (map[nodegraphwire.NodeID][]nodegraphwire.NodeDecoration, error) {
	return runDecorators(ctx, r.g.decorators, ids)
}

func evalPolicyHooks(ctx context.Context, r Reader, hooks []PolicyHook, src, dst nodegraphwire.NodeID, action nodegraphwire.Action) (nodegraphwire.Decision, error) {
	for _, h := range hooks {
		if !slices.Contains(h.Actions(), action) {
			continue
		}
		d, handled, err := h.Evaluate(ctx, r, src, dst, action)
		if err != nil {
			return nodegraphwire.Decision{}, err
		}
		if handled {
			return d, nil
		}
	}
	switch action {
	case nodegraphwire.ActionOutboundWrite:
		return evaluateOutboundWrite(ctx, r, src, dst)
	case nodegraphwire.ActionWorkspaceWrite:
		return evaluateWorkspaceWrite(ctx, r, src, dst)
	}
	return nodegraphwire.Decision{Allowed: true}, nil
}

func runDecorators(ctx context.Context, decs []Decorator, ids []nodegraphwire.NodeID) (map[nodegraphwire.NodeID][]nodegraphwire.NodeDecoration, error) {
	out := make(map[nodegraphwire.NodeID][]nodegraphwire.NodeDecoration)
	if len(ids) == 0 || len(decs) == 0 {
		return out, nil
	}
	for _, d := range decs {
		byID, err := d.DecorateNodes(ctx, ids)
		if err != nil {
			return nil, err
		}
		key := d.Key()
		for id, payload := range byID {
			out[id] = append(out[id], nodegraphwire.NodeDecoration{
				Key:     key,
				Payload: append(json.RawMessage(nil), payload...),
			})
		}
	}
	return out, nil
}

func matchesNodeFilter(n nodegraphwire.Node, filter nodegraphwire.NodeFilter) bool {
	if filter.Kind != "" && n.Kind != filter.Kind {
		return false
	}
	if filter.Scope != "" && n.ID.Scope != filter.Scope {
		return false
	}
	for k, v := range filter.Labels {
		if n.Labels[k] != v {
			return false
		}
	}
	return true
}

func matchesConnFilter(c nodegraphwire.Connection, filter nodegraphwire.ConnFilter) bool {
	if filter.Kind != "" && c.Kind != filter.Kind {
		return false
	}
	if filter.Src != nil && c.Src != *filter.Src {
		return false
	}
	if filter.Dst != nil && c.Dst != *filter.Dst {
		return false
	}
	return true
}

func defaultConnectionID(src nodegraphwire.NodeID, kind nodegraphwire.ConnectionKind, dst nodegraphwire.NodeID) nodegraphwire.ConnectionID {
	return nodegraphwire.ConnectionID(src.String() + "|" + string(kind) + "|" + dst.String())
}

var (
	_ Port     = (*MemGraph)(nil)
	_ HookSink = (*MemGraph)(nil)
)

// CloneLabels returns a shallow copy of labels.
func CloneLabels(labels map[string]string) map[string]string {
	return maps.Clone(labels)
}
