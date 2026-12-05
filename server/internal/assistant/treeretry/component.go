package treeretry

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Host is the narrow capability set treeretry takes from the assistant Service.
type Host interface {
	platform.Base

	Graph() nodegraph.Port

	PhysicalAliases(machine string) []string
	IsMainRootSession(ctx context.Context, machine, session string) bool
	LiveSession(ctx context.Context, machine, sid string) (proto.Session, bool)
	LatestTurnError(sess proto.Session) (errText, errKind, errCode string)
	RuntimeConfig(ctx context.Context) proto.SessionTreeRuntimeConfig
	LifecycleCapable(ctx context.Context, machine string) bool
	RefusedWith(err error, code string) bool
	WithLifecycle(fn func() error) error
	PublishReport(ctx context.Context, child proto.SessionTreeNode, ev proto.SessionTreeEvent)
	BroadcastChanged(ctx context.Context)
}

// Component handles error transitions and bounded retry dispatch for session tree nodes.
type Component struct {
	host Host
}

// New constructs a treeretry Component backed by host. A nil host is a defect.
func New(host Host) *Component {
	if host == nil {
		defect.Raise("treeretry.New", "the host is nil")
	}
	return &Component{host: host}
}

// Module registers treeretry's GraphSubscriber through kernel/seam.
type Module struct {
	comp *Component
}

// NewModule wraps comp as a seam.Module. A nil comp is a defect.
func NewModule(comp *Component) Module {
	if comp == nil {
		defect.Raise("treeretry.NewModule", "the component is nil")
	}
	return Module{comp: comp}
}

// Name is the treeretry module's name in the kernel.
func (Module) Name() seam.ModuleName { return seam.NewModuleName("treeretry") }

// Register adds treeretry's GraphSubscriber through k.
func (m Module) Register(k seam.Kernel) {
	if m.comp == nil {
		defect.Raise("treeretry.Module.Register", "a Module comes from NewModule")
	}
	k.GraphSubscriber(retrySubscriber{comp: m.comp})
}

// ObserveTurnSettled inspects a settled turn for structured errors or clean-turn retry recovery.
func (c *Component) ObserveTurnSettled(ctx context.Context, machine, sid string) {
	g := c.host.Graph()
	if g == nil {
		return
	}
	node, isRoot, err := c.findNode(ctx, g, machine, sid)
	if err != nil || node == nil || node.Observed || node.State.Terminal() || node.Hibernated || node.Hibernating {
		return
	}
	if node.Depth == 0 && c.host.IsMainRootSession(ctx, node.MachineID, node.SessionID) {
		return
	}
	sess, ok := c.host.LiveSession(ctx, machine, sid)
	if !ok || sess.Status == proto.StatusWorking || sess.Starting {
		return
	}
	now := time.Now().UTC()
	turnErr, turnKind, turnCode := c.host.LatestTurnError(sess)
	if strings.TrimSpace(turnErr) != "" || strings.TrimSpace(turnKind) != "" || strings.TrimSpace(turnCode) != "" {
		anchor := sessiontree.RetryAnchor(sess, turnErr, turnKind, turnCode)
		cfg := c.host.RuntimeConfig(ctx)
		dec := sessiontree.NextErrorTransition(*node, anchor, turnErr, turnKind, turnCode, cfg, now)
		if dec.NoOp {
			return
		}
		st := dec.NextState
		if sessiontree.IsProjectSessionID(node.SessionID) && st.Terminal() {
			st = proto.SessionTreeStateActive
		}
		lastErr := textfmt.Clip(textfmt.OneLine(turnErr), 300)
		lastKind := cmp.Or(turnKind, string(dec.Class))
		var ev *proto.SessionTreeEvent

		var updated proto.SessionTreeNode
		perr := c.host.WithLifecycle(func() error {
			cur, _, gerr := c.findNode(ctx, g, node.MachineID, node.SessionID)
			if gerr != nil || cur == nil {
				return cmp.Or(gerr, sessiontree.ErrNodeNotFound)
			}
			if err := sessiontree.CheckRuntimeVersion(*cur, node.UpdatedAt); err != nil {
				return err
			}
			next := *cur
			next.State = st
			next.RetryCount = dec.RetryCount
			next.RetryAfter = dec.RetryAfter
			next.RetryAnchor = dec.RetryAnchor
			next.LastError = lastErr
			next.LastErrorKind = lastKind
			if dec.EmitParentEvent {
				next.FinalFailureNotified = true
				if cur.ParentSessionID != "" {
					made := makeTreeEvent(proto.SessionTreeEvent{
						Kind: proto.SessionTreeEventErrorFinal, RootRef: cur.RootEntityRef(), ParentRef: cur.ParentEntityRef(), NodeRef: cur.EntityRef(),
						Text: lastErr, Suggestion: dec.Suggestion, CreatedAt: now,
					})
					ev = &made
				}
			}
			next.UpdatedAt = now
			if _, uerr := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(next, isRoot)); uerr != nil {
				return uerr
			}
			updated = next
			return nil
		})
		if perr != nil {
			c.host.Logf("session_tree error transition %s: %v", node.EntityRef(), perr)
			return
		}
		if ev != nil {
			g.Emit(ctx, nodegraphwire.Event{
				Kind:    nodegraphwire.TreeEventRecorded,
				NodeID:  nodegraphwire.SessionNodeID(updated.MachineID, updated.SessionID),
				Payload: nodegraph.MarshalSessionTreeEventPayload(*ev),
			})
			c.host.PublishReport(ctx, updated, *ev)
		}
		c.host.BroadcastChanged(ctx)
		return
	}

	if node.State == proto.SessionTreeStateRetrying || node.RetryCount > 0 || node.LastError != "" {
		err := c.host.WithLifecycle(func() error {
			cur, _, gerr := c.findNode(ctx, g, node.MachineID, node.SessionID)
			if gerr != nil || cur == nil {
				return gerr
			}
			if err := sessiontree.CheckRuntimeVersion(*cur, node.UpdatedAt); err != nil {
				return err
			}
			next := *cur
			next.RetryCount = 0
			next.RetryAfter = time.Time{}
			next.LastError = ""
			next.LastErrorKind = ""
			if next.State == proto.SessionTreeStateRetrying && (next.Depth <= 0 || next.Workspace.Mode != proto.WorkspaceModeIsolatedWorktree || strings.TrimSpace(next.Workspace.Path) == "") {
				next.State = proto.SessionTreeStateActive
			}
			next.UpdatedAt = now
			_, uerr := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(next, isRoot))
			return uerr
		})
		if err == nil {
			c.host.BroadcastChanged(ctx)
		}
	}
}

// RunPass dispatches due bounded retries for nodes in state='retrying'.
func (c *Component) RunPass(ctx context.Context, now time.Time) int {
	g := c.host.Graph()
	if g == nil {
		return 0
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	gnodes, err := g.ListNodes(ctx, nodegraphwire.NodeFilter{})
	if err != nil {
		return 0
	}
	cfg := c.host.RuntimeConfig(ctx)
	retried := 0
	for _, gn := range gnodes {
		n, ok := nodegraph.SessionTreeNodeFromGraphNode(gn)
		if !ok {
			continue
		}
		if n.State != proto.SessionTreeStateRetrying || n.Hibernated || n.Hibernating || now.Before(n.RetryAfter) {
			continue
		}
		if n.RetryAfter.IsZero() && now.Sub(n.UpdatedAt) <= 30*time.Second {
			continue
		}
		if c.DispatchRetry(ctx, n, cfg.MaxRetries) {
			retried++
		}
	}
	return retried
}

// DispatchRetry claims and sends one retry attempt for n, respecting MaxRetries and agent_busy backoff.
func (c *Component) DispatchRetry(ctx context.Context, n proto.SessionTreeNode, limit int) bool {
	g := c.host.Graph()
	if g == nil {
		return false
	}
	var publish func()
	ok := false
	_ = c.host.WithLifecycle(func() error {
		gn, gerr := g.GetNode(ctx, nodegraphwire.SessionNodeID(n.MachineID, n.SessionID))
		if gerr != nil || gn == nil {
			return gerr
		}
		cur, valid := nodegraph.SessionTreeNodeFromGraphNode(*gn)
		if !valid || sessiontree.CheckRuntimeVersion(cur, n.UpdatedAt) != nil {
			return sessiontree.ErrInvalidState
		}
		isRoot := gn.Labels["role"] == "project_root"
		runtimeMachine := sessiontree.RuntimeMachine(n)
		terminal := n.RetryAfter.IsZero() || n.RetryCount < 1 || n.RetryCount > limit
		if !terminal && !c.host.LifecycleCapable(ctx, runtimeMachine) {
			return nil
		}
		claim := cur
		claim.RetryAfter = time.Time{}
		claim.UpdatedAt = time.Now().UTC()
		if _, uerr := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(claim, isRoot)); uerr != nil {
			return uerr
		}

		nextState := proto.SessionTreeStateActive
		var failure string
		var deferUntil *time.Time
		if terminal {
			failure = claim.LastError
			if failure == "" {
				failure = string(proto.SessionTreeStateError)
			}
		} else {
			sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			opID := sessiontree.OperationID("retry", n.MachineID, n.SessionID, n.RetryAnchor, strconv.Itoa(n.RetryCount))
			err := c.host.Call(sctx, runtimeMachine, assistantwire.DeviceSessionTreeIdleSend, map[string]any{
				"session_id":    cmp.Or(n.ResumeHandle, n.SessionID),
				"text":          "Previous turn hit a transient error. Please retry and continue from where you left off.",
				"client_msg_id": opID,
			}, nil)
			cancel()
			if err != nil {
				if c.host.RefusedWith(err, "agent_busy") {
					delay := 15 * time.Second
					if cfg := c.host.RuntimeConfig(ctx); len(cfg.RetryBackoffSeconds) > 0 && cfg.RetryBackoffSeconds[0] > 0 {
						delay = time.Duration(cfg.RetryBackoffSeconds[0]) * time.Second
					}
					retryAt := time.Now().UTC().Add(delay)
					nextState = proto.SessionTreeStateRetrying
					deferUntil = &retryAt
				} else {
					failure = textfmt.Clip(textfmt.OneLine(err.Error()), 300)
				}
			}
		}

		updated := claim
		updated.State = nextState
		if deferUntil != nil {
			updated.RetryAfter = *deferUntil
		} else {
			updated.RetryAfter = time.Time{}
		}
		var ev *proto.SessionTreeEvent
		if failure != "" {
			nextState = proto.SessionTreeStateError
			if sessiontree.IsProjectSessionID(n.SessionID) {
				nextState = proto.SessionTreeStateActive
			}
			updated.State = nextState
			updated.LastError = failure
			updated.FinalFailureNotified = true
			if !n.FinalFailureNotified && n.ParentSessionID != "" {
				made := makeTreeEvent(proto.SessionTreeEvent{
					Kind: proto.SessionTreeEventErrorFinal, RootRef: n.RootEntityRef(), ParentRef: n.ParentEntityRef(), NodeRef: n.EntityRef(), Text: failure,
				})
				ev = &made
			}
		}
		updated.UpdatedAt = time.Now().UTC()
		keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, uerr := g.UpsertNode(keep, nodegraph.GraphNodeFromSessionTreeNode(updated, isRoot)); uerr != nil {
			return uerr
		}
		publish = func() {
			bctx := context.WithoutCancel(ctx)
			if ev != nil {
				g.Emit(bctx, nodegraphwire.Event{
					Kind:    nodegraphwire.TreeEventRecorded,
					NodeID:  nodegraphwire.SessionNodeID(updated.MachineID, updated.SessionID),
					Payload: nodegraph.MarshalSessionTreeEventPayload(*ev),
				})
				c.host.PublishReport(bctx, updated, *ev)
			}
			c.host.BroadcastChanged(bctx)
		}
		ok = failure == "" && deferUntil == nil
		return nil
	})
	if publish != nil {
		publish()
	}
	return ok
}

func (c *Component) findNode(ctx context.Context, g nodegraph.Reader, machine, session string) (*proto.SessionTreeNode, bool, error) {
	aliases := c.host.PhysicalAliases(machine)
	if !slices.Contains(aliases, strings.TrimSpace(machine)) {
		aliases = append([]string{strings.TrimSpace(machine)}, aliases...)
	}
	for _, m := range aliases {
		gn, err := g.GetNode(ctx, nodegraphwire.SessionNodeID(m, strings.TrimSpace(session)))
		if err != nil {
			return nil, false, err
		}
		if gn != nil {
			if n, ok := nodegraph.SessionTreeNodeFromGraphNode(*gn); ok {
				return &n, gn.Labels["role"] == "project_root", nil
			}
		}
	}
	gnodes, err := g.ListNodes(ctx, nodegraphwire.NodeFilter{})
	if err != nil {
		return nil, false, err
	}
	trimmed := strings.TrimSpace(session)
	var latest *proto.SessionTreeNode
	var latestRoot bool
	for _, gn := range gnodes {
		n, ok := nodegraph.SessionTreeNodeFromGraphNode(gn)
		if !ok || n.ResumeHandle != trimmed {
			continue
		}
		if !slices.Contains(aliases, n.MachineID) && !slices.Contains(aliases, sessiontree.RuntimeMachine(n)) {
			continue
		}
		if latest == nil || n.UpdatedAt.After(latest.UpdatedAt) || n.UpdatedAt.Equal(latest.UpdatedAt) && n.SessionID < latest.SessionID {
			cp := n
			latest = &cp
			latestRoot = gn.Labels["role"] == "project_root"
		}
	}
	return latest, latestRoot, nil
}

func makeTreeEvent(ev proto.SessionTreeEvent) proto.SessionTreeEvent {
	if ev.EventKey == "" {
		var b [16]byte
		_, _ = rand.Read(b[:])
		ev.EventKey = "ste_" + hex.EncodeToString(b[:])
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	return ev
}

type retrySubscriber struct {
	comp *Component
}

func (retrySubscriber) Name() string { return "treeretry" }

func (s retrySubscriber) OnGraphEvent(ctx context.Context, ev nodegraphwire.Event) {
	if ev.Kind == nodegraphwire.TurnSettled && ev.NodeID.Kind == nodegraphwire.KindSession {
		s.comp.ObserveTurnSettled(ctx, string(ev.NodeID.Scope), string(ev.NodeID.Entity))
	}
}
