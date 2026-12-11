package projects

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type projectOwnerLockConstraint struct {
	comp *Component
}

func (c projectOwnerLockConstraint) Kinds() []nodegraphwire.ConnectionKind {
	return []nodegraphwire.ConnectionKind{nodegraphwire.ConnParent, nodegraphwire.ConnBelongsTo}
}

func (c projectOwnerLockConstraint) ValidatePut(ctx context.Context, g nodegraph.Reader, next nodegraphwire.Connection) error {
	if next.Kind == nodegraphwire.ConnParent {
		if isOwnerFiling(ctx) || next.Source == nodegraphwire.SourceOwnerLock ||
			next.Source == nodegraphwire.SourceExplicitBinding || next.Source == nodegraphwire.SourceImport ||
			next.Source == nodegraphwire.SourceRule {
			return nil
		}
		if gn, err := g.GetNode(ctx, next.Src); err == nil && gn != nil && gn.Labels["role"] == "project_root" {
			return sessiontree.ErrInvalidState
		}
		if sessiontree.IsProjectSessionID(string(next.Src.Entity)) {
			return sessiontree.ErrInvalidState
		}
		filings, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &next.Src, Kind: nodegraphwire.ConnBelongsTo})
		if err != nil {
			return err
		}
		for _, f := range filings {
			if f.Locked {
				return sessiontree.ErrInvalidState
			}
		}
		// Reject moving into an archived or merged project.
		if status, ok := c.comp.projectStatusAtAncestor(ctx, g, next.Dst); ok && status != "active" {
			return db.ErrProjectConflict
		}
		return nil
	}
	if next.Kind == nodegraphwire.ConnBelongsTo && !isOwnerFiling(ctx) {
		filings, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &next.Src, Kind: nodegraphwire.ConnBelongsTo})
		if err != nil {
			return err
		}
		for _, f := range filings {
			if f.Locked && next.Source != nodegraphwire.SourceUser && next.Source != nodegraphwire.SourceOwnerLock {
				return sessiontree.ErrInvalidState
			}
		}
	}
	return nil
}

func (c projectOwnerLockConstraint) ValidateRemove(ctx context.Context, g nodegraph.Reader, prev nodegraphwire.Connection) error {
	if prev.Kind == nodegraphwire.ConnBelongsTo && prev.Locked && !isOwnerFiling(ctx) {
		return sessiontree.ErrInvalidState
	}
	if prev.Kind == nodegraphwire.ConnParent && !isOwnerFiling(ctx) {
		filings, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &prev.Src, Kind: nodegraphwire.ConnBelongsTo})
		if err != nil {
			return err
		}
		for _, f := range filings {
			if f.Locked {
				return sessiontree.ErrInvalidState
			}
		}
	}
	return nil
}

func (c *Component) projectStatusAtAncestor(ctx context.Context, g nodegraph.Reader, start nodegraphwire.NodeID) (string, bool) {
	statusByRef := c.projectStatusMap()
	cur := start
	for i := 0; i < sessiontree.HardMaxDepth+2 && !cur.IsZero(); i++ {
		if cur.Kind == nodegraphwire.KindSession {
			ref := string(proto.SessionEntityRef(string(cur.Scope), string(cur.Entity)))
			if status, ok := statusByRef[ref]; ok {
				return status, true
			}
		}
		parents, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &cur, Kind: nodegraphwire.ConnParent})
		if err != nil || len(parents) == 0 {
			break
		}
		cur = parents[0].Dst
	}
	return "", false
}

func (c *Component) projectStatusMap() map[string]string {
	b := &c.projects
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]string, len(b.projects))
	for _, p := range b.projects {
		out[p.NodeKey] = p.Status
	}
	return out
}

type projectNodeDecorator struct {
	comp *Component
}

func (d projectNodeDecorator) Key() string { return "project" }

type decoratedProjectBadge struct {
	proto.SessionTreeProject
	RoutedReport    bool `json:"routed_report,omitempty"`
	HasReportTarget bool `json:"has_report_target,omitempty"`
}

func (d projectNodeDecorator) DecorateNodes(ctx context.Context, ids []nodegraphwire.NodeID) (map[nodegraphwire.NodeID]json.RawMessage, error) {
	if nodegraph.ProjectsHidden(ctx) || ctx.Value(hideSessionTreeProjects{}) != nil {
		return nil, nil
	}
	c := d.comp
	// A read that is only shown answers exact lookups from its listing; any other caller (report routing acts on
	// the badge) keeps point reads.
	live := c.projectLiveSessions(nil, false)
	var memberships map[sessiontree.NodeKey]proto.SessionTreeProject
	if nodegraph.DisplayRead(ctx) && !nodegraph.ReportRouteChecked(ctx) {
		var err error
		if memberships, err = c.displaySessionTreeProjects(ctx, live); err != nil {
			return nil, err
		}
	} else {
		listing, err := listGraphTreeListing(ctx, c.host.Graph(), false)
		if err != nil {
			return nil, err
		}
		memberships = c.sessionTreeProjectsOf(ctx, listing, true, live)
	}
	out := make(map[nodegraphwire.NodeID]json.RawMessage, len(ids))
	for _, id := range ids {
		if id.Kind != nodegraphwire.KindSession {
			continue
		}
		key := sessiontree.NodeKey{MachineID: string(id.Scope), SessionID: string(id.Entity)}
		badge := decoratedProjectBadge{}
		hasBadge := false
		if proj, ok := memberships[key]; ok {
			badge.SessionTreeProject = proj
			hasBadge = true
		}
		if nodegraph.ReportRouteChecked(ctx) && len(ids) == 1 && badge.ID == "" {
			if n, err := getGraphTreeNode(ctx, c.host.Graph(), key.MachineID, key.SessionID); err == nil && n != nil {
				if target, err := c.host.ResolveReportTarget(ctx, *n, false); err == nil && target.sessionID != "" && n.TodoID == "" {
					badge.RoutedReport = target.routed
					badge.HasReportTarget = true
					hasBadge = true
				}
			}
		}
		if hasBadge {
			raw, _ := json.Marshal(badge)
			out[id] = raw
		}
	}
	return out, nil
}

type projectGraphSubscriber struct {
	comp *Component
}

func (s projectGraphSubscriber) Name() string { return "projects" }

func (s projectGraphSubscriber) OnGraphEvent(ctx context.Context, ev nodegraphwire.Event) {
	c := s.comp
	switch ev.Kind {
	case nodegraphwire.ProjectTreeInitRequested:
		_ = c.initializeProjectTree(ctx)
	case nodegraphwire.ReportSubmitted:
		if child, treeEv, detail, ok := nodegraph.UnmarshalReportEventPayload(ev.Payload); ok {
			_ = c.deliverProjectReport(ctx, child, treeEv, detail)
		}
	case nodegraphwire.ConnectionPut, nodegraphwire.ConnectionRemoved:
		if ev.Conn == nil || ev.Conn.Kind != nodegraphwire.ConnParent || isOwnerFiling(ctx) {
			return
		}
		if ev.Conn.Source == nodegraphwire.SourceOwnerLock || ev.Conn.Source == nodegraphwire.SourceImport {
			return
		}
		c.onNonOwnerParentChanged(ctx, ev.Conn)
	}
}

func (c *Component) onNonOwnerParentChanged(ctx context.Context, conn *nodegraphwire.Connection) {
	if _, durable := c.projectStore().(db.ProjectStore); durable {
		return
	}
	if conn.Src.Kind != nodegraphwire.KindSession {
		return
	}
	key := sessiontree.NodeKey{MachineID: string(conn.Src.Scope), SessionID: string(conn.Src.Entity)}
	var parent sessiontree.NodeKey
	if conn.Dst.Kind == nodegraphwire.KindSession {
		parent = sessiontree.NodeKey{MachineID: string(conn.Dst.Scope), SessionID: string(conn.Dst.Entity)}
	}
	g := c.host.Graph()
	nodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return
	}
	subject, err := db.ResolveProjectSubject("session", db.ProjectSessionKey(key.MachineID, key.SessionID), nil)
	if err != nil {
		return
	}
	b := &c.projects
	b.mu.Lock()
	defer b.mu.Unlock()
	if key == b.root || sessiontree.IsProjectSessionID(key.SessionID) {
		return
	}
	current, _ := b.projectSubjectRows(subject)
	before := b.filingProjectMapLocked(nodes, key)
	target := b.filingProjectMapLocked(nodes, parent)
	next, changed, err := db.FilingAfterReparent(current, before, target, time.Now().UTC())
	if err != nil || !changed {
		return
	}
	if n, ok := nodes[key]; ok {
		next.NodeKey = string(n.EntityRef())
	} else {
		next.NodeKey = string(proto.SessionEntityRef(key.MachineID, key.SessionID))
	}
	b.recordLocked(subject, next, current.ProjectID, "reparent")
}

func (b *ProjectBook) filingProjectMapLocked(nodes map[sessiontree.NodeKey]proto.SessionTreeNode, key sessiontree.NodeKey) assistantwire.ProjectID {
	for key.SessionID != "" {
		node, ok := nodes[key]
		if !ok {
			break
		}
		ref := string(node.EntityRef())
		for _, a := range b.assignments {
			if a.SubjectKind == "session" && a.NodeKey == ref && a.Locked && a.State == "held_out" {
				return ""
			}
		}
		for id, p := range b.projects {
			if p.NodeKey == ref {
				return id
			}
		}
		key = sessiontree.NodeKey{MachineID: node.ParentMachineID, SessionID: node.ParentSessionID}
	}
	return ""
}

// syncRunsOnConnections publishes folder/project -> pool ConnRunsOn edges into nodegraph
// so hierarchy can resolve RoutedPoolForWork without calling into projects.
func (c *Component) syncRunsOnConnections(ctx context.Context) {
	if c.host == nil {
		return
	}
	g := c.host.Graph()
	if g == nil {
		return
	}
	cfg, rules := c.projectRoutingView(ctx, c.sessionRoutingConfig(ctx))
	_ = g.RemoveConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnRunsOn})
	if !cfg.Enabled {
		return
	}
	for _, r := range rules {
		if r.PoolID == "" || r.Pattern == "" {
			continue
		}
		machine := strings.TrimSpace(r.MachineID)
		if machine != "" && machine != sessionRouteMachineAll {
			machine = c.host.Canonical(machine)
		}
		src := nodegraphwire.RepoNodeID(machine, r.Pattern)
		dst := nodegraphwire.PoolNodeID(r.PoolID)
		_, _ = g.PutConnection(ctx, nodegraphwire.Connection{
			Src:    src,
			Dst:    dst,
			Kind:   nodegraphwire.ConnRunsOn,
			Source: nodegraphwire.SourceRule,
			Meta:   nodegraph.MarshalRunsOnMeta(machine, r.Pattern, r.ProjectID, r.DirectionID, int64(r.Priority)),
		})
	}
}

func (c *Component) resolveGraphSessionNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	g := c.host.Graph()
	return c.resolveGraphSessionNodeWithLookup(ctx, machine, session, func(key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
		if byHandle {
			return getGraphTreeNodeByHandle(ctx, g, key.MachineID, key.SessionID)
		}
		return getGraphTreeNode(ctx, g, key.MachineID, key.SessionID)
	})
}

func (c *Component) resolveGraphSessionNodeWithLookup(ctx context.Context, machine, session string,
	lookup func(sessiontree.NodeKey, bool) (*proto.SessionTreeNode, error),
) (*proto.SessionTreeNode, error) {
	canon, aliases := c.host.ResolvePhysicalMachine(strings.TrimSpace(machine))
	machines := append([]string{canon}, aliases...)
	trimmed := strings.TrimSpace(session)
	keys := make([]sessiontree.NodeKey, 0, len(machines))
	for _, m := range machines {
		keys = append(keys, sessiontree.NodeKey{MachineID: strings.TrimSpace(m), SessionID: trimmed})
	}
	n, err := sessiontree.ResolveNode(keys, lookup)
	if err != nil || n != nil {
		return n, err
	}
	for _, m := range machines {
		m = strings.TrimSpace(m)
		if live, ok := c.sessionTreeLiveSession(ctx, m, trimmed); ok && live.SessionID == trimmed {
			for _, alias := range live.Aliases() {
				if n, err := lookup(sessiontree.NodeKey{MachineID: m, SessionID: alias}, true); err != nil || n != nil {
					return n, err
				}
			}
		}
	}
	return nil, nil
}

func (c *Component) syncProjectManagesEdge(ctx context.Context, p assistantwire.ProjectRecord, runtimeMachine, handle string) {
	if c.host == nil || p.NodeKey == "" {
		return
	}
	g := c.host.Graph()
	if g == nil {
		return
	}
	pn := projectNodeKey(p.NodeKey)
	dst := nodegraphwire.SessionNodeID(pn.MachineID, pn.SessionID)
	_ = g.RemoveConnections(ctx, nodegraphwire.ConnFilter{Dst: &dst, Kind: nodegraphwire.ConnManages})
	dirID := p.MasterDirectionID.String()
	sessID := handle
	if sessID == "" {
		sessID = dirID
	}
	if sessID == "" {
		return
	}
	cfg := c.host.Settings(ctx)
	if !slices.Contains(cfg.leaders, dirID) && !slices.Contains(cfg.leaders, sessID) {
		return
	}
	m := runtimeMachine
	if m == "" {
		m = pn.MachineID
	}
	src := nodegraphwire.SessionNodeID(m, sessID)
	_, _ = g.PutConnection(ctx, nodegraphwire.Connection{
		Src:    src,
		Dst:    dst,
		Kind:   nodegraphwire.ConnManages,
		Perms:  []nodegraphwire.Perm{nodegraphwire.PermManage, nodegraphwire.PermRead, nodegraphwire.PermMessage},
		Source: nodegraphwire.SourceExplicitBinding,
		Meta:   nodegraph.MarshalManagesMeta(string(p.ID), dirID),
	})
}

func cloneNodeMap(in map[sessiontree.NodeKey]proto.SessionTreeNode) map[sessiontree.NodeKey]proto.SessionTreeNode {
	return maps.Clone(in)
}
