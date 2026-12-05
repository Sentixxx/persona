package treehibernate

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Host is the narrow capability set treehibernate takes from the assistant Service.
type Host interface {
	platform.Base

	Graph() nodegraph.Port

	HasRuntime() bool
	PhysicalAliases(machine string) []string
	ResolvePhysicalMachine(machine string) (string, []string)
	FleetMachineIDs() []string
	DecoratedSessions(machine string) []proto.Session
	DecoratedSession(machine, sid string) (proto.Session, bool)
	FleetShownSessions() map[string][]proto.Session
	LiveSession(ctx context.Context, machine, sid string) (proto.Session, bool)
	DeviceInfo(ctx context.Context, machine string) (assistantwire.Device, bool)
	LifecycleCapable(ctx context.Context, machine string) bool
	RuntimeSessionBusy(sess proto.Session) bool
	RefusedWith(err error, code string) bool
	IsNoTerminalStopError(err error) bool
	RuntimeConfig(ctx context.Context) proto.SessionTreeRuntimeConfig
	ApplyModel(ctx context.Context, op string, params map[string]any) error
	ResumeLauncher(ctx context.Context, machine, handle string) (string, error)
	VerifiedWorktree(ctx context.Context, n proto.SessionTreeNode) (string, error)
	WithLifecycle(fn func() error) error
	PendingLaunchOps(ctx context.Context) ([]assistantwire.SessionTreeLaunchOperation, error)
	ClaimResume(ctx context.Context, node proto.SessionTreeNode, cap int, launch ...assistantwire.SessionTreeLaunchReservation) (proto.SessionTreeNode, error)
	SendStart(ctx context.Context, machine string, op assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error)
	AttachHandle(ctx context.Context, node proto.SessionTreeNode, handle string) (proto.SessionTreeNode, error)
	FinishHandover(ctx context.Context, node proto.SessionTreeNode) (proto.SessionTreeNode, error)
	SyncFoldLink(node proto.SessionTreeNode)
	DeliverEvent(ctx context.Context, child proto.SessionTreeNode, ev proto.SessionTreeEvent)
	BroadcastChanged(ctx context.Context)
}

// Component owns session tree hibernation passes, process reconciliation, and node resume.
type Component struct {
	host           Host
	mu             sync.Mutex
	screenBaseline map[sessiontree.NodeKey]string
	itemsBaseline  map[sessiontree.NodeKey]int64
	sessionStarted map[sessiontree.NodeKey]time.Time
}

// New constructs a treehibernate Component backed by host. A nil host is a defect.
func New(host Host) *Component {
	if host == nil {
		defect.Raise("treehibernate.New", "the host is nil")
	}
	return &Component{host: host}
}

// Module registers the resume HTTP route and GraphSubscriber through kernel/seam.
type Module struct {
	comp *Component
}

// NewModule wraps comp as a seam.Module. A nil comp is a defect.
func NewModule(comp *Component) Module {
	if comp == nil {
		defect.Raise("treehibernate.NewModule", "the component is nil")
	}
	return Module{comp: comp}
}

// Name is the treehibernate module's name in the kernel.
func (Module) Name() seam.ModuleName { return seam.NewModuleName("treehibernate") }

// Register adds the resume route and GraphSubscriber through k.
func (m Module) Register(k seam.Kernel) {
	if m.comp == nil {
		defect.Raise("treehibernate.Module.Register", "a Module comes from NewModule")
	}
	m.comp.registerRoutes(k)
	k.GraphSubscriber(hibernateSubscriber{comp: m.comp})
}

func (c *Component) ensureLocked() {
	if c.screenBaseline == nil {
		c.screenBaseline = make(map[sessiontree.NodeKey]string)
		c.itemsBaseline = make(map[sessiontree.NodeKey]int64)
		c.sessionStarted = make(map[sessiontree.NodeKey]time.Time)
	}
}

// RecordSessionStarted records when a live session started for startup-no-output checks.
func (c *Component) RecordSessionStarted(machine, session string, at time.Time) {
	c.mu.Lock()
	c.ensureLocked()
	c.sessionStarted[sessiontree.NodeKey{MachineID: machine, SessionID: session}] = at
	c.mu.Unlock()
}

// CloseProcess stops a tree node's process (assistant idle-stop for project managers, fenced tree stop otherwise).
func (c *Component) CloseProcess(ctx context.Context, machine, handle, fence string, assistant bool) error {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var result struct {
		Stopped *bool `json:"stopped"`
	}
	var err error
	if assistant {
		err = c.host.Call(cctx, machine, nodeproto.StopIfIdle, map[string]any{
			"session_id": handle, "retire": true, "stop_cause": proto.StopIdle, "assistant": true,
		}, &result)
	} else {
		params := map[string]any{"session_id": handle, "tree_handover_fence": fence}
		if live, ok := c.host.LiveSession(ctx, machine, handle); ok && !sessiontree.StoppedAgent(live) && live.Status != proto.StatusOffline {
			params["expected_pane_id"] = live.PaneID
			params["expected_rev"] = live.Rev
			params["expected_updated_at"] = live.UpdatedAt
		}
		err = c.host.Call(cctx, machine, assistantwire.DeviceSessionTreeStop, params, &result)
	}
	if err != nil {
		return err
	}
	if result.Stopped == nil {
		return sessiontree.ErrInvalidState
	}
	return nil
}

// RunPass runs one per-machine hibernation pass in strict priority order.
func (c *Component) RunPass(ctx context.Context, now time.Time) []proto.SessionTreeHibernateDecision {
	if !c.host.HasRuntime() {
		return nil
	}
	var reclaimed []proto.SessionTreeHibernateDecision
	_ = c.host.WithLifecycle(func() error {
		g := c.host.Graph()
		if g == nil {
			return nil
		}
		if now.IsZero() {
			now = time.Now().UTC()
		}
		all, err := listGraphTreeNodes(ctx, g)
		if err != nil || len(all) == 0 {
			return nil
		}
		cfg := c.host.RuntimeConfig(ctx)
		liveByKey := make(map[sessiontree.NodeKey]proto.Session)
		for _, ls := range c.treeFleetSessions(true) {
			liveByKey[sessiontree.NodeKey{MachineID: ls.MachineID, SessionID: ls.SessionID}] = ls
		}
		launches, err := c.host.PendingLaunchOps(ctx)
		if err != nil {
			return nil
		}
		pending := make(map[sessiontree.NodeKey]bool, len(launches))
		for _, op := range launches {
			pending[sessiontree.NodeKey{MachineID: op.MachineID.String(), SessionID: op.SessionID.String()}] = true
		}
		capable := make(map[string]bool)
		for _, m := range c.host.Devices(ctx) {
			capable[m.ID] = m.Reachable && m.SessionTreeLifecycle
		}
		byMachine := make(map[string][]proto.SessionTreeHibernateCandidate)
		nodeByKey := make(map[sessiontree.NodeKey]proto.SessionTreeNode, len(all))
		for _, n := range all {
			nodeByKey[sessiontree.KeyOf(n)] = n
			if n.Depth <= 0 || n.Hibernated || n.Hibernating || n.HandoverPending || pending[sessiontree.KeyOf(n)] {
				continue
			}
			handle := cmp.Or(n.ResumeHandle, n.SessionID)
			machine := sessiontree.RuntimeMachine(n)
			if !capable[machine] {
				continue
			}
			ls, ok := liveByKey[sessiontree.NodeKey{MachineID: machine, SessionID: handle}]
			if !ok || ls.Status == proto.StatusOffline || sessiontree.StoppedAgent(ls) {
				if n.ResumeHandle != "" && (ok || n.State.Terminal()) {
					if m, reachable := c.host.DeviceInfo(ctx, machine); reachable && m.Reachable {
						claim := n
						claim.Hibernated = true
						claim.Hibernating = true
						claim.HibernatedAt = now
						claim.UpdatedAt = now
						if _, uerr := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(claim, false)); uerr == nil {
							_, _ = c.finishHibernate(ctx, g, claim)
						}
					}
				}
				continue
			}
			c.mu.Lock()
			started := c.sessionStarted[sessiontree.NodeKey{MachineID: machine, SessionID: handle}]
			c.mu.Unlock()
			if started.IsZero() {
				started = n.CreatedAt
			}
			lastAct := ls.UpdatedAt
			if ls.ActivityAt != nil && ls.ActivityAt.After(lastAct) {
				lastAct = *ls.ActivityAt
			}
			if lastAct.IsZero() {
				lastAct = ls.StateSince
			}
			hasOutput := strings.TrimSpace(ls.LastText) != "" || ls.Rev > 0 || ls.ContextTokens > 0
			byMachine[machine] = append(byMachine[machine], proto.SessionTreeHibernateCandidate{
				Node:           n,
				Live:           true,
				Busy:           c.nodeBusy(ls, !hasOutput) || ls.SourceKind == proto.SourceRuntime && ls.PaneID == "" && !ls.Assistant,
				HasOutput:      hasOutput,
				StartedAt:      started,
				LastActivityAt: lastAct,
			})
		}
		machines := make([]string, 0, len(byMachine))
		for m := range byMachine {
			machines = append(machines, m)
		}
		slices.Sort(machines)

		for _, machine := range machines {
			decisions := sessiontree.SelectHibernateCandidates(byMachine[machine], cfg, now)
			for _, dec := range decisions {
				node, ok := nodeByKey[sessiontree.NodeKey{MachineID: dec.Machine, SessionID: dec.Session}]
				if !ok {
					continue
				}
				handle := cmp.Or(node.ResumeHandle, node.SessionID)
				if c.resampleActive(ctx, sessiontree.RuntimeMachine(node), handle, dec.Reason == proto.HibernateReasonStartupNoOutput) {
					continue
				}
				claim := node
				claim.Hibernated = true
				claim.Hibernating = true
				claim.HibernatedAt = now
				claim.ResumeHandle = handle
				claim.UpdatedAt = now
				saved, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(claim, false))
				if err != nil {
					continue
				}
				claimedNode, ok := nodegraph.SessionTreeNodeFromGraphNode(saved)
				if !ok {
					claimedNode = claim
				}
				updated, err := c.finishHibernate(ctx, g, claimedNode)
				if err != nil {
					continue
				}
				c.host.DeliverEvent(ctx, updated, proto.SessionTreeEvent{
					Kind: proto.SessionTreeEventHibernated, RootRef: updated.RootEntityRef(), ParentRef: updated.ParentEntityRef(), NodeRef: updated.EntityRef(),
					Text: fmt.Sprintf("Hibernated (%s) after %s; worktree and transcript preserved.", dec.Reason, dec.IdleFor.Round(time.Minute)), CreatedAt: now.UTC(),
				})
				reclaimed = append(reclaimed, dec)
				c.host.BroadcastChanged(ctx)
			}
		}
		return nil
	})
	return reclaimed
}

func (c *Component) finishHibernate(ctx context.Context, g nodegraph.Port, n proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	handle := cmp.Or(n.ResumeHandle, n.SessionID)
	if err := c.CloseProcess(ctx, sessiontree.RuntimeMachine(n), handle, "", n.Kind == proto.SessionTreeKindProject); err != nil {
		if c.host.RefusedWith(err, "not_retirable") || c.host.IsNoTerminalStopError(err) {
			keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			reverted := n
			reverted.Hibernated = false
			reverted.Hibernating = false
			reverted.HibernatedAt = time.Time{}
			reverted.UpdatedAt = time.Now().UTC()
			_, _ = g.UpsertNode(keep, nodegraph.GraphNodeFromSessionTreeNode(reverted, false))
		}
		return proto.SessionTreeNode{}, err
	}
	done := n
	done.Hibernating = false
	done.UpdatedAt = time.Now().UTC()
	saved, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(done, false))
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if out, ok := nodegraph.SessionTreeNodeFromGraphNode(saved); ok {
		return out, nil
	}
	return done, nil
}

// ReconcileHibernations reconciles in-flight hibernations and handovers across all machines.
func (c *Component) ReconcileHibernations(ctx context.Context) int {
	reconciled := 0
	_ = c.host.WithLifecycle(func() error {
		reconciled = c.ReconcileHibernationsOnMachine(ctx, "")
		return nil
	})
	return reconciled
}

// ReconcileHibernationsOnMachine reconciles in-flight hibernations and handovers for machine (or all if empty).
// Callers must hold the hierarchy lifecycle lock.
func (c *Component) ReconcileHibernationsOnMachine(ctx context.Context, machine string) int {
	g := c.host.Graph()
	if g == nil {
		return 0
	}
	all, err := listGraphTreeNodes(ctx, g)
	if err != nil {
		return 0
	}
	ops, err := c.host.PendingLaunchOps(ctx)
	if err != nil {
		return 0
	}
	resumes := make(map[sessiontree.NodeKey]bool)
	for _, op := range ops {
		if op.Resume {
			resumes[sessiontree.NodeKey{MachineID: op.MachineID.String(), SessionID: op.SessionID.String()}] = true
		}
	}
	reconciled := 0
	for _, n := range all {
		if machine != "" && sessiontree.RuntimeMachine(n) != machine {
			continue
		}
		if n.HandoverPending && n.Hibernated && !n.State.Terminal() && n.SuccessorRef == "" {
			device, ok := c.host.DeviceInfo(ctx, n.MachineID)
			if !ok || !device.Reachable {
				continue
			}
			if device.SessionTreeLifecycle {
				if _, err := c.host.FinishHandover(ctx, n); err == nil {
					reconciled++
				}
			} else if c.ReconcileProcess(ctx, n) {
				reconciled++
			}
			continue
		}
		if !n.Hibernating || resumes[sessiontree.KeyOf(n)] {
			continue
		}
		if c.ReconcileProcess(ctx, n) {
			reconciled++
		}
	}
	if reconciled > 0 {
		c.host.BroadcastChanged(ctx)
	}
	return reconciled
}

// ReconcilePublications updates handle/wake state when a node publishes a resumed session.
// Callers must hold the hierarchy lifecycle lock.
func (c *Component) ReconcilePublications(ctx context.Context, d assistantwire.DeviceSessions) {
	g := c.host.Graph()
	if g == nil {
		return
	}
	changed := false
	for _, live := range d.Sessions {
		if live.Status == proto.StatusOffline || sessiontree.StoppedAgent(live) {
			continue
		}
		n, err := c.findNode(ctx, g, d.MachineID, live.SessionID)
		for _, alias := range live.Aliases() {
			if n != nil || err != nil {
				break
			}
			n, err = c.findNodeByHandle(ctx, g, d.MachineID, alias)
		}
		if err != nil || n == nil {
			continue
		}
		if n.ResumeHandle != live.SessionID && slices.Contains(live.Aliases(), n.ResumeHandle) {
			if updated, uerr := c.host.AttachHandle(ctx, *n, live.SessionID); uerr == nil {
				c.host.SyncFoldLink(updated)
				n = &updated
				changed = true
			}
		}
		if n != nil && n.Hibernated && !n.Hibernating && !n.HandoverPending {
			changed = c.ReconcileProcess(ctx, *n) || changed
		}
	}
	if changed {
		c.host.BroadcastChanged(ctx)
	}
}

// ReconcileProcess probes live process state for n and settles Hibernated/Hibernating flags.
func (c *Component) ReconcileProcess(ctx context.Context, n proto.SessionTreeNode) bool {
	runtimeMachine := sessiontree.RuntimeMachine(n)
	device, ok := c.host.DeviceInfo(ctx, runtimeMachine)
	if !ok || !device.Reachable {
		return false
	}
	handle := cmp.Or(n.ResumeHandle, n.SessionID)
	if !device.SessionTreeLifecycle {
		live, found := c.host.LiveSession(ctx, runtimeMachine, handle)
		if !found || live.Status == proto.StatusUnknown || live.Status == "" {
			return false
		}
		return c.settleProcess(ctx, n, live.Status != proto.StatusOffline && !sessiontree.StoppedAgent(live), n.HandoverPending && n.SuccessorRef == "")
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var result struct {
		Live *bool `json:"live"`
	}
	if err := c.host.Call(probe, runtimeMachine, assistantwire.DeviceSessionTreeProcess, map[string]string{"session_id": handle}, &result); err != nil || result.Live == nil {
		return false
	}
	return c.settleProcess(ctx, n, *result.Live, false)
}

func (c *Component) settleProcess(ctx context.Context, n proto.SessionTreeNode, live, abandonHandover bool) bool {
	g := c.host.Graph()
	if g == nil {
		return false
	}
	hibernated := !live
	if !abandonHandover && !n.Hibernating && n.Hibernated == hibernated {
		return false
	}
	next := n
	next.Hibernated = hibernated
	next.Hibernating = false
	if !hibernated {
		next.HibernatedAt = time.Time{}
	}
	if abandonHandover {
		next.HandoverPending = false
	}
	next.UpdatedAt = time.Now().UTC()
	_, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(next, false))
	return err == nil
}

// Resume relaunches a hibernated session tree node with its runtime resume handle.
func (c *Component) Resume(ctx context.Context, req proto.SessionTreeResumeRequest) (proto.SessionTreeNode, error) {
	g := c.host.Graph()
	if g == nil {
		return proto.SessionTreeNode{}, sessiontree.ErrNodeNotFound
	}
	node, err := c.requestNode(ctx, g, req.Machine, req.Session)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	return c.ResumeNode(ctx, sessiontree.KeyOf(*node))
}

// ResumeNode relaunches the hibernated node identified by key.
func (c *Component) ResumeNode(ctx context.Context, key sessiontree.NodeKey) (proto.SessionTreeNode, error) {
	var out proto.SessionTreeNode
	err := c.host.WithLifecycle(func() error {
		g := c.host.Graph()
		if g == nil {
			return sessiontree.ErrNodeNotFound
		}
		mid, sid := key.MachineID, key.SessionID
		node, err := getGraphTreeNode(ctx, g, mid, sid)
		if err != nil || node == nil {
			return cmp.Or(err, sessiontree.ErrNodeNotFound)
		}
		if node.Observed {
			return sessiontree.ErrInvalidState
		}
		if node.Kind == proto.SessionTreeKindProject {
			return fmt.Errorf("%w: %w", sessiontree.ErrInvalidState, i18n.Err("project.use_project_route"))
		}
		runtimeMachine := sessiontree.RuntimeMachine(*node)
		if node.Hibernating && !node.HandoverPending && !c.host.LifecycleCapable(ctx, runtimeMachine) &&
			c.ReconcileHibernationsOnMachine(ctx, runtimeMachine) > 0 {
			node, err = getGraphTreeNode(ctx, g, mid, sid)
			if err != nil || node == nil {
				return cmp.Or(err, sessiontree.ErrNodeNotFound)
			}
		}
		if node.Hibernating || node.HandoverPending || node.State.Terminal() {
			return sessiontree.ErrInvalidState
		}
		if !node.Hibernated {
			out = *node
			return nil
		}
		m, reachable := c.host.DeviceInfo(ctx, runtimeMachine)
		if !reachable || !m.Reachable {
			return fmt.Errorf("machine %s is offline; cannot resume %s", node.MachineID, node.EntityRef())
		}

		resumeHandle := cmp.Or(strings.TrimSpace(node.ResumeHandle), node.SessionID)
		cwd := cmp.Or(strings.TrimSpace(node.Workspace.Path), strings.TrimSpace(node.Workspace.BaseCWD))
		if node.Depth > 0 && node.Policy.AllowWrite {
			cwd, err = c.host.VerifiedWorktree(ctx, *node)
			if err != nil {
				return err
			}
		}
		params := map[string]any{
			"cwd":                   cwd,
			"resume_session_id":     resumeHandle,
			"tree_session_id":       node.SessionID,
			"tree_handover_release": sessiontree.HandoverFence(*node),
			"tab_name":              cmp.Or(node.Title, node.SessionID),
		}
		if err := c.host.ApplyModel(ctx, "agent.new", params); err != nil {
			c.host.Logf("session_tree resume %s: applyModel fallback: %v", node.EntityRef(), err)
		}
		sessiontree.ApplyPermission(params, node.Policy.AllowWrite || node.Depth == 0)
		if node.Depth > 0 && node.Policy.AllowWrite {
			params["tree_writer"] = true
			params["prompt_language"] = c.host.Lang(ctx)
			params["worktree_engine"] = node.Workspace.EngineKind
			delete(params, "launcher")
			launcher, err := c.host.ResumeLauncher(ctx, runtimeMachine, resumeHandle)
			if err != nil {
				return err
			}
			if launcher != "" {
				params["launcher"] = launcher
			}
			delete(params, "model")
			delete(params, "effort")
		}
		op := assistantwire.SessionTreeLaunchOperation{
			OperationID: assistantwire.SessionTreeOperationID(sessiontree.OperationID("resume", mid, sid, node.UpdatedAt.Format(time.RFC3339Nano))),
			MachineID:   wireids.MachineID(mid), SessionID: wireids.SessionID(sid),
			Target: wireids.SessionID(resumeHandle), Resume: true, Phase: assistantwire.SessionTreeLaunchDispatched,
		}
		params["op_id"] = sessiontree.NodeOperation(string(op.OperationID), node.Depth > 0 && node.Policy.AllowWrite)
		op.StartParams, err = json.Marshal(params)
		if err != nil {
			return err
		}
		if !m.SessionTreeLifecycle {
			out, err = c.resumeOnOlderNode(ctx, g, *node, params)
			return err
		}
		res := assistantwire.SessionTreeLaunchReservation{
			OperationID: op.OperationID, Target: op.Target, StartParams: op.StartParams, Resume: true,
		}
		if _, err := c.host.ClaimResume(ctx, *node, c.host.RuntimeConfig(ctx).MaxLiveChildrenPerMachine, res); err != nil {
			return err
		}
		out, err = c.host.SendStart(ctx, m.ID, op)
		if err == nil {
			c.host.BroadcastChanged(ctx)
		}
		return err
	})
	return out, err
}

func (c *Component) resumeOnOlderNode(ctx context.Context, g nodegraph.Port, n proto.SessionTreeNode, params map[string]any) (proto.SessionTreeNode, error) {
	all, err := listGraphTreeNodes(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	nodes := sessiontree.FilterNodesByRoot(all, n.RootMachineID, n.RootSessionID)
	if err := sessiontree.CheckResumeBudget(nodes, n); err != nil {
		return proto.SessionTreeNode{}, err
	}
	runtimeMachine := sessiontree.RuntimeMachine(n)
	count := sessiontree.MachineLiveCount(all, runtimeMachine)
	if err := sessiontree.CheckMachineLiveCap(runtimeMachine, count, c.host.RuntimeConfig(ctx)); err != nil {
		return proto.SessionTreeNode{}, err
	}
	method := assistantwire.DeviceSessionStart
	if n.Depth > 0 && n.Policy.AllowWrite {
		method = assistantwire.DeviceSessionTreeWriterStart
	}
	var receipt struct {
		Session proto.Session `json:"session"`
	}
	if err := c.host.Call(ctx, runtimeMachine, method, params, &receipt); err != nil {
		return proto.SessionTreeNode{}, err
	}
	handle := receipt.Session.SessionID
	if handle == "" {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	next := n
	next.Hibernated = false
	next.Hibernating = false
	next.HibernatedAt = time.Time{}
	next.ResumeHandle = handle
	next.State = proto.SessionTreeStateActive
	next.UpdatedAt = time.Now().UTC()
	saved, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(next, false))
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if out, ok := nodegraph.SessionTreeNodeFromGraphNode(saved); ok {
		next = out
	}
	c.host.SyncFoldLink(next)
	c.host.BroadcastChanged(ctx)
	return next, nil
}

func (c *Component) resampleActive(ctx context.Context, machine, handle string, allowStarting bool) bool {
	if sess, ok := c.host.DecoratedSession(machine, handle); ok {
		if c.nodeBusy(sess, allowStarting) {
			return true
		}
	} else if sess, ok := c.host.Session(ctx, machine, handle); ok {
		if c.nodeBusy(sess, allowStarting) {
			return true
		}
	}
	key := sessiontree.NodeKey{MachineID: machine, SessionID: handle}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	var screenRes struct {
		Text   string `json:"text"`
		Status string `json:"status"`
	}
	if err := c.host.Call(rctx, machine, "session.screen", map[string]any{"session_id": handle, "lines": 20}, &screenRes); err == nil {
		if screenRes.Status == proto.StatusWorking || screenRes.Status == proto.StatusBlocked {
			return true
		}
		trimmed := strings.TrimSpace(screenRes.Text)
		c.mu.Lock()
		c.ensureLocked()
		prev, hadPrev := c.screenBaseline[key]
		c.screenBaseline[key] = trimmed
		c.mu.Unlock()
		if hadPrev && trimmed != prev {
			return true
		}
	}

	var itemsRes struct {
		ToSeq int64 `json:"to_seq"`
	}
	if err := c.host.Call(rctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": handle, "limit": 5}, &itemsRes); err == nil {
		count := itemsRes.ToSeq
		c.mu.Lock()
		c.ensureLocked()
		prev, hadPrev := c.itemsBaseline[key]
		c.itemsBaseline[key] = count
		c.mu.Unlock()
		if hadPrev && count > prev {
			return true
		}
	}
	return false
}

func (c *Component) nodeBusy(sess proto.Session, allowStarting bool) bool {
	if allowStarting {
		sess.Starting = false
	}
	return c.host.RuntimeSessionBusy(sess) || sess.PendingInteractions != 0
}

func (c *Component) treeFleetSessions(includeAssistant bool) []proto.Session {
	var out []proto.Session
	seen := map[sessiontree.NodeKey]bool{}
	add := func(machine string, list []proto.Session) {
		for _, item := range list {
			if item.IsDeleted() || item.Assistant && !includeAssistant || item.SessionID == "" {
				continue
			}
			if item.MachineID == "" {
				item.MachineID = machine
			}
			k := sessiontree.NodeKey{MachineID: item.MachineID, SessionID: item.SessionID}
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, item)
		}
	}
	for _, mid := range c.host.FleetMachineIDs() {
		add(mid, c.host.DecoratedSessions(mid))
	}
	if len(out) == 0 {
		for machine, list := range c.host.FleetShownSessions() {
			add(machine, list)
		}
	}
	return out
}

func (c *Component) requestNode(ctx context.Context, g nodegraph.Reader, machine, session string) (*proto.SessionTreeNode, error) {
	machine, session = strings.TrimSpace(machine), strings.TrimSpace(session)
	if machine == "" || session == "" {
		return nil, sessiontree.ErrInvalidRef
	}
	node, err := c.findNode(ctx, g, machine, session)
	if err != nil || node == nil {
		return nil, cmp.Or(err, sessiontree.ErrNodeNotFound)
	}
	return node, nil
}

func (c *Component) findNode(ctx context.Context, g nodegraph.Reader, machine, session string) (*proto.SessionTreeNode, error) {
	canon, aliases := c.host.ResolvePhysicalMachine(strings.TrimSpace(machine))
	machines := append([]string{canon}, aliases...)
	keys := make([]sessiontree.NodeKey, 0, len(machines))
	for _, m := range machines {
		keys = append(keys, sessiontree.NodeKey{MachineID: strings.TrimSpace(m), SessionID: strings.TrimSpace(session)})
	}
	n, err := sessiontree.ResolveNode(keys, func(key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
		if byHandle {
			return c.findNodeByHandle(ctx, g, key.MachineID, key.SessionID)
		}
		return getGraphTreeNode(ctx, g, key.MachineID, key.SessionID)
	})
	if err != nil || n != nil {
		return n, err
	}
	trimmed := strings.TrimSpace(session)
	for _, m := range machines {
		m = strings.TrimSpace(m)
		if live, ok := c.host.LiveSession(ctx, m, trimmed); ok && live.SessionID == trimmed {
			for _, alias := range live.Aliases() {
				if n, err := c.findNodeByHandle(ctx, g, m, alias); err != nil || n != nil {
					return n, err
				}
			}
		}
	}
	return nil, nil
}

func (c *Component) findNodeByHandle(ctx context.Context, g nodegraph.Reader, machine, handle string) (*proto.SessionTreeNode, error) {
	if handle == "" {
		return nil, nil
	}
	nodes, err := listGraphTreeNodes(ctx, g)
	if err != nil {
		return nil, err
	}
	var latest *proto.SessionTreeNode
	for _, n := range nodes {
		if (machine == "" || n.MachineID == machine || sessiontree.RuntimeMachine(n) == machine) && n.ResumeHandle == handle &&
			(latest == nil || n.UpdatedAt.After(latest.UpdatedAt) || n.UpdatedAt.Equal(latest.UpdatedAt) && n.SessionID < latest.SessionID) {
			cp := n
			latest = &cp
		}
	}
	return latest, nil
}

func (c *Component) registerRoutes(k seam.Kernel) {
	k.Route(seam.NewRoute("POST /api/v1/sessions/tree/resume", func(w http.ResponseWriter, r *http.Request) {
		var req proto.SessionTreeResumeRequest
		var tooLarge *http.MaxBytesError
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			if errors.As(err, &tooLarge) {
				apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit))
				return
			}
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		g := c.host.Graph()
		if g == nil {
			apierr.Write(w, http.StatusNotFound, sessiontree.ErrNodeNotFound)
			return
		}
		existing, err := c.requestNode(r.Context(), g, req.Machine, req.Session)
		if err != nil {
			apierr.Write(w, httpStatus(err), err)
			return
		}
		if sessiontree.IsProjectSessionID(existing.SessionID) && !k.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		node, err := c.ResumeNode(r.Context(), sessiontree.KeyOf(*existing))
		if err != nil {
			apierr.Write(w, httpStatus(err), err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"node": node})
	}))
}

func httpStatus(err error) int {
	switch {
	case errors.Is(err, sessiontree.ErrNodeNotFound), errors.Is(err, sessiontree.ErrParentNotFound):
		return http.StatusNotFound
	case errors.Is(err, sessiontree.ErrDuplicateNode), errors.Is(err, sessiontree.ErrParentTerminal),
		errors.Is(err, sessiontree.ErrConcurrencyExceeded), errors.Is(err, sessiontree.ErrMachineLiveCapExceeded),
		errors.Is(err, sessiontree.ErrCycleDetected), errors.Is(err, sessiontree.ErrInvalidState):
		return http.StatusConflict
	case errors.Is(err, sessiontree.ErrPolicyEscalation), errors.Is(err, sessiontree.ErrMaxDepthExceeded),
		errors.Is(err, sessiontree.ErrWorkspaceViolation), errors.Is(err, sessiontree.ErrAutoCommitForbidden):
		return http.StatusForbidden
	case errors.Is(err, sessiontree.ErrInvalidRef), errors.Is(err, sessiontree.ErrInvalidKind),
		errors.Is(err, sessiontree.ErrInvalidDirectory):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

func listGraphTreeNodes(ctx context.Context, g nodegraph.Reader) ([]proto.SessionTreeNode, error) {
	gnodes, err := g.ListNodes(ctx, nodegraphwire.NodeFilter{})
	if err != nil {
		return nil, err
	}
	out := make([]proto.SessionTreeNode, 0, len(gnodes))
	for _, gn := range gnodes {
		if n, ok := nodegraph.SessionTreeNodeFromGraphNode(gn); ok {
			out = append(out, n)
		}
	}
	return out, nil
}

func getGraphTreeNode(ctx context.Context, g nodegraph.Reader, machine, session string) (*proto.SessionTreeNode, error) {
	gn, err := g.GetNode(ctx, nodegraphwire.SessionNodeID(machine, session))
	if err != nil || gn == nil {
		return nil, err
	}
	n, ok := nodegraph.SessionTreeNodeFromGraphNode(*gn)
	if !ok {
		return nil, nil
	}
	return &n, nil
}

type hibernateSubscriber struct {
	comp *Component
}

func (hibernateSubscriber) Name() string { return "treehibernate" }

func (s hibernateSubscriber) OnGraphEvent(ctx context.Context, ev nodegraphwire.Event) {
	if ev.Kind == nodegraphwire.NodeStateChanged && ev.NodeID.Kind == nodegraphwire.KindSession {
		g := s.comp.host.Graph()
		if g == nil {
			return
		}
		if gn, err := g.GetNode(ctx, ev.NodeID); err == nil && gn != nil && gn.State == nodegraphwire.StateTerminal {
			s.comp.mu.Lock()
			key := sessiontree.NodeKey{MachineID: string(ev.NodeID.Scope), SessionID: string(ev.NodeID.Entity)}
			delete(s.comp.screenBaseline, key)
			delete(s.comp.itemsBaseline, key)
			delete(s.comp.sessionStarted, key)
			s.comp.mu.Unlock()
		}
	}
}
