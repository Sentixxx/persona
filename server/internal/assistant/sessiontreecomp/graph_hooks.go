package sessiontreecomp

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// BindGraphHooks registers sessiontreecomp's GraphSubscriber and PolicyHook on sink.
func (c *Component) BindGraphHooks(sink nodegraph.HookSink) {
	if sink == nil {
		return
	}
	sink.RegisterSubscriber(sessionTreeGraphSubscriber{comp: c})
	sink.RegisterPolicyHook(sessionTreePolicyHook{comp: c})
}

type sessionTreeGraphSubscriber struct {
	comp *Component
}

func (s sessionTreeGraphSubscriber) Name() string { return "sessiontree" }

func (s sessionTreeGraphSubscriber) OnGraphEvent(ctx context.Context, ev nodegraphwire.Event) {
	c := s.comp
	switch ev.Kind {
	case nodegraphwire.TreeEventRecorded:
		if treeEv, ok := nodegraph.UnmarshalSessionTreeEventPayload(ev.Payload); ok {
			_ = c.sessionTreeStore().SessionTreeAddEvent(ctx, treeEv)
		}
	case nodegraphwire.UserMentionsSubmitted:
		if sub, ok := nodegraph.UnmarshalSessionMentionsPayload(ev.Payload); ok {
			_ = c.recordUserSessionMentions(ctx, sub)
		}
	case nodegraphwire.ObservedDiscoveryRequested:
		if rows, ok := nodegraph.UnmarshalSessionRowsPayload(ev.Payload); ok && len(rows) > 0 {
			if ev.NodeID.Kind == nodegraphwire.KindSession && len(rows) == 1 {
				if err := c.sessionTreeStore().SessionTreeObserveRegisteredSessions(ctx, string(ev.NodeID.Scope), []string{string(ev.NodeID.Entity)}); err != nil {
					c.host.Logf("observe filed tree session: %v", err)
				}
				return
			}
			if err := c.registerSessionTreeRows(ctx, rows); err != nil {
				c.host.Logf("register observed discovery rows: %v", err)
			}
		}
	case nodegraphwire.FoldLinkSyncRequested:
		if ev.NodeID.Kind == nodegraphwire.KindSession {
			if n, err := c.sessionTreeStore().SessionTreeGet(ctx, string(ev.NodeID.Scope), string(ev.NodeID.Entity)); err == nil && n != nil {
				c.host.SyncFoldLink(*n)
			}
		}
	case nodegraphwire.TreeChanged:
		c.broadcastSessionTreeChanged(ctx)
	case nodegraphwire.LaunchesFailRequested:
		if ev.NodeID.Kind == nodegraphwire.KindSession {
			c.book.failPendingLaunches(string(ev.NodeID.Scope), string(ev.NodeID.Entity))
		}
	}
}

type sessionTreePolicyHook struct {
	comp *Component
}

func (h sessionTreePolicyHook) Name() string { return "sessiontree.report_parent" }

func (h sessionTreePolicyHook) Actions() []nodegraphwire.Action {
	return []nodegraphwire.Action{nodegraphwire.ActionReport}
}

func (h sessionTreePolicyHook) Evaluate(ctx context.Context, _ nodegraph.Reader, src, dst nodegraphwire.NodeID, action nodegraphwire.Action) (nodegraphwire.Decision, bool, error) {
	if action != nodegraphwire.ActionReport || src.Kind != nodegraphwire.KindSession || dst.Kind != nodegraphwire.KindSession {
		return nodegraphwire.Decision{Allowed: true}, false, nil
	}
	from := h.comp.referenceKey(string(src.Scope), string(src.Entity))
	to := h.comp.referenceKey(string(dst.Scope), string(dst.Entity))
	if err := h.comp.checkTreeReportParent(ctx, from, to); err != nil {
		return nodegraphwire.Decision{
			Allowed: false,
			Reason:  err.Error(),
			Code:    codeSessionReferenceDenied,
		}, true, nil
	}
	return nodegraphwire.Decision{Allowed: true}, true, nil
}

func (b *sessionTreeBook) nodeGraph() nodegraph.Port {
	if b.graph != nil {
		return b.graph
	}
	b.fallbackOnce.Do(func() {
		b.fallback = nodegraph.NewMemGraph()
	})
	return b.fallback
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

func graphTreeNodesMap(ctx context.Context, g nodegraph.Reader) (map[sessiontree.NodeKey]proto.SessionTreeNode, error) {
	nodes, err := listGraphTreeNodes(ctx, g)
	if err != nil {
		return nil, err
	}
	out := make(map[sessiontree.NodeKey]proto.SessionTreeNode, len(nodes))
	for _, n := range nodes {
		out[sessiontree.KeyOf(n)] = n
	}
	return out, nil
}

func sortTreeNodesByDepth(out []proto.SessionTreeNode) {
	slices.SortFunc(out, func(a, b proto.SessionTreeNode) int {
		if c := cmp.Compare(a.Depth, b.Depth); c != 0 {
			return c
		}
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.MachineID, b.MachineID); c != 0 {
			return c
		}
		return cmp.Compare(a.SessionID, b.SessionID)
	})
}

func sortTreeNodesDesc(out []proto.SessionTreeNode) {
	slices.SortFunc(out, func(a, b proto.SessionTreeNode) int {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.MachineID, b.MachineID); c != 0 {
			return c
		}
		return cmp.Compare(a.SessionID, b.SessionID)
	})
}

func filterNodesByRoot(nodes []proto.SessionTreeNode, rootMachine, rootSession string) []proto.SessionTreeNode {
	var out []proto.SessionTreeNode
	for _, n := range nodes {
		if n.RootMachineID == rootMachine && n.RootSessionID == rootSession {
			out = append(out, n)
		}
	}
	sortTreeNodesByDepth(out)
	return out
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

func getGraphTreeNodeByHandle(ctx context.Context, g nodegraph.Reader, machine, handle string) (*proto.SessionTreeNode, error) {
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

func getGraphProjectRoot(ctx context.Context, g nodegraph.Reader) (sessiontree.NodeKey, error) {
	roots, err := g.ListNodes(ctx, nodegraphwire.NodeFilter{Labels: map[string]string{"role": "project_root"}})
	if err != nil {
		return sessiontree.NodeKey{}, err
	}
	for _, r := range roots {
		if n, ok := nodegraph.SessionTreeNodeFromGraphNode(r); ok {
			return sessiontree.KeyOf(n), nil
		}
	}
	return sessiontree.NodeKey{}, nil
}

func machineLiveCountFromNodes(nodes []proto.SessionTreeNode, machine string) int {
	count := 0
	for _, n := range nodes {
		if sessiontree.RuntimeMachine(n) == machine && n.Depth > 0 && n.ResumeHandle != "" && (!n.Hibernated || n.Hibernating) {
			count++
		}
	}
	return count
}

func (c *Component) graphProjectRoot(ctx context.Context) (sessiontree.NodeKey, error) {
	if g := c.host.Graph(); g != nil {
		return getGraphProjectRoot(ctx, g)
	}
	return sessiontree.NodeKey{}, nil
}

func (c *Component) ensureProjectTreeInitialized(ctx context.Context) error {
	g := c.host.Graph()
	if g == nil {
		return nil
	}
	g.Emit(ctx, nodegraphwire.Event{Kind: nodegraphwire.ProjectTreeInitRequested})
	return nil
}

func (c *Component) graphSessionNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	canon, aliases := c.host.ResolvePhysicalMachine(strings.TrimSpace(machine))
	machines := append([]string{canon}, aliases...)
	keys := make([]sessiontree.NodeKey, 0, len(machines))
	for _, m := range machines {
		keys = append(keys, sessiontree.NodeKey{MachineID: strings.TrimSpace(m), SessionID: strings.TrimSpace(session)})
	}
	st := c.sessionTreeStore()
	n, err := sessiontree.ResolveNode(keys, func(key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
		if byHandle {
			return st.SessionTreeGetByHandle(ctx, key.MachineID, key.SessionID)
		}
		return st.SessionTreeGet(ctx, key.MachineID, key.SessionID)
	})
	if err != nil || n != nil {
		return n, err
	}
	trimmed := strings.TrimSpace(session)
	for _, m := range machines {
		m = strings.TrimSpace(m)
		if live, ok := c.sessionTreeLiveSession(ctx, m, trimmed); ok && live.SessionID == trimmed {
			for _, alias := range live.Aliases() {
				if n, err := st.SessionTreeGetByHandle(ctx, m, alias); err != nil || n != nil {
					return n, err
				}
			}
		}
	}
	return nil, nil
}

func (c *Component) projectLiveSessions(sessions []proto.Session, complete bool) []proto.Session {
	machines := make(map[string]bool)
	keys := make(map[sessiontree.NodeKey]bool, len(sessions))
	for _, row := range sessions {
		machine := c.host.Canonical(row.MachineID)
		machines[machine] = complete
		keys[sessiontree.NodeKey{MachineID: machine, SessionID: row.SessionID}] = true
	}
	live := slices.Clone(sessions)
	add := func(machine string, rows []proto.Session) {
		machine = c.host.Canonical(machine)
		if machines[machine] {
			return
		}
		machines[machine] = true
		for _, row := range rows {
			key := sessiontree.NodeKey{MachineID: machine, SessionID: row.SessionID}
			if !keys[key] {
				row.MachineID = machine
				live = append(live, row)
			}
		}
	}
	for machine, rows := range c.host.FleetShownSessions() {
		add(machine, rows)
	}
	for _, mid := range c.host.FleetMachineIDs() {
		if !machines[c.host.Canonical(mid)] {
			add(mid, c.host.NodeSessions(mid))
		}
	}
	return live
}

func (c *Component) knownProjectSessions(ctx context.Context) ([]proto.Session, error) {
	rows, err := c.host.KnownRecordedSessions(ctx)
	if err != nil {
		return nil, err
	}
	seen := make(map[sessiontree.NodeKey]bool, len(rows))
	for _, row := range rows {
		if row.SessionID != "" && !row.IsDeleted() {
			m, _ := c.host.ResolvePhysicalMachine(row.MachineID)
			seen[sessiontree.NodeKey{MachineID: m, SessionID: row.SessionID}] = true
		}
	}
	if g := c.host.Graph(); g != nil {
		conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnBelongsTo})
		if err != nil {
			return nil, err
		}
		for _, conn := range conns {
			if conn.Src.Kind != nodegraphwire.KindSession {
				continue
			}
			key := sessiontree.NodeKey{MachineID: string(conn.Src.Scope), SessionID: string(conn.Src.Entity)}
			if !seen[key] {
				seen[key] = true
				rows = append(rows, proto.Session{MachineID: key.MachineID, SessionID: key.SessionID})
			}
		}
	}
	return rows, nil
}

func (c *Component) registerObservedSession(ctx context.Context, row proto.Session, parentKey sessiontree.NodeKey) (bool, error) {
	g := c.host.Graph()
	if g == nil {
		return false, nil
	}
	rootKey, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return false, err
	}
	nodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return false, err
	}
	key := sessiontree.NodeKey{MachineID: row.MachineID, SessionID: row.SessionID}
	if existing, found := nodes[key]; found {
		if !existing.Observed || parentKey == rootKey || existing.ParentMachineID != rootKey.MachineID || existing.ParentSessionID != rootKey.SessionID {
			return false, nil
		}
		srcID := nodegraphwire.SessionNodeID(key.MachineID, key.SessionID)
		filings, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &srcID, Kind: nodegraphwire.ConnBelongsTo})
		if err != nil {
			return false, err
		}
		for _, f := range filings {
			if f.Locked {
				return false, nil
			}
			if a, ok := nodegraph.UnmarshalProjectFilingMeta(f.Meta); ok && a.State == "assigned" {
				return false, nil
			}
		}
		var byRoot []proto.SessionTreeNode
		for _, n := range nodes {
			if n.RootMachineID == existing.RootMachineID && n.RootSessionID == existing.RootSessionID {
				byRoot = append(byRoot, n)
			}
		}
		parent, ok := nodes[parentKey]
		if !ok {
			return false, sessiontree.ErrParentNotFound
		}
		updated, err := sessiontree.ReparentSubtree(byRoot, key, &parent, time.Now())
		if err != nil {
			return false, err
		}
		if _, err := g.PutConnection(ctx, nodegraphwire.Connection{
			Src:    srcID,
			Dst:    nodegraphwire.SessionNodeID(parentKey.MachineID, parentKey.SessionID),
			Kind:   nodegraphwire.ConnParent,
			Source: nodegraphwire.SourceRuntime,
		}); err != nil {
			return false, err
		}
		for _, n := range updated {
			nk := sessiontree.KeyOf(n)
			if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, nk == rootKey)); err != nil {
				return false, err
			}
		}
		return true, nil
	}
	parent, found := nodes[parentKey]
	if !found {
		return false, sessiontree.ErrParentNotFound
	}
	node, err := sessiontree.PlanObservedSession(parent, row, time.Now())
	if err != nil {
		return false, err
	}
	if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(node, false)); err != nil {
		return false, err
	}
	if parent.SessionID != "" {
		if _, err := g.PutConnection(ctx, nodegraphwire.Connection{
			Src:    nodegraphwire.SessionNodeID(node.MachineID, node.SessionID),
			Dst:    nodegraphwire.SessionNodeID(parent.MachineID, parent.SessionID),
			Kind:   nodegraphwire.ConnParent,
			Source: nodegraphwire.SourceRuntime,
		}); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (c *Component) projectManagerNodeKeys(ctx context.Context) (map[string]sessiontree.NodeKey, error) {
	out := make(map[string]sessiontree.NodeKey)
	g := c.host.Graph()
	if g == nil {
		return out, nil
	}
	conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnManages})
	if err != nil {
		return nil, err
	}
	for _, conn := range conns {
		if conn.Dst.Kind != nodegraphwire.KindSession {
			continue
		}
		pn := sessiontree.NodeKey{MachineID: string(conn.Dst.Scope), SessionID: string(conn.Dst.Entity)}
		if _, dirID, ok := nodegraph.UnmarshalManagesMeta(conn.Meta); ok && dirID != "" {
			out[dirID] = pn
		}
		if conn.Src.Kind == nodegraphwire.KindSession && conn.Src.Entity != "" {
			out[string(conn.Src.Entity)] = pn
		}
	}
	return out, nil
}

func (c *Component) routedPoolForWork(ctx context.Context, machine, cwd string) string {
	g := c.host.Graph()
	if g == nil || strings.TrimSpace(cwd) == "" {
		return ""
	}
	conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnRunsOn})
	if err != nil || len(conns) == 0 {
		return ""
	}
	type candidate struct {
		machine  string
		pattern  string
		poolID   string
		priority int64
	}
	var rules []candidate
	for _, conn := range conns {
		if conn.Dst.Kind != nodegraphwire.KindPool || conn.Dst.Entity == "" {
			continue
		}
		rm, pat, _, _, prio, ok := nodegraph.UnmarshalRunsOnMeta(conn.Meta)
		if !ok {
			pat = string(conn.Src.Entity)
			rm = string(conn.Src.Scope)
		}
		if pat == "" {
			continue
		}
		rules = append(rules, candidate{machine: rm, pattern: pat, poolID: string(conn.Dst.Entity), priority: prio})
	}
	slices.SortFunc(rules, func(a, b candidate) int {
		if c := cmp.Compare(b.priority, a.priority); c != 0 {
			return c
		}
		return cmp.Compare(len(b.pattern), len(a.pattern))
	})
	canon := c.host.Canonical(strings.TrimSpace(machine))
	home, homeReal := "", ""
	if canon != "" {
		if d, ok := c.sessionTreeDevice(ctx, canon); ok {
			home, homeReal = d.Home, d.HomeReal
		}
	}
	for _, r := range rules {
		if canon != "" && r.machine != "" && r.machine != "all" && c.host.Canonical(r.machine) != canon {
			continue
		}
		if proto.DirPatternMatchedOn(strings.TrimSpace(cwd), home, homeReal, []string{r.pattern}) != "" {
			if ep, ok := c.host.LookupEffectivePool(ctx, r.poolID); ok && ep.Kind == proto.ExecutionPoolNode {
				return ep.ID.String()
			}
		}
	}
	return ""
}

type decodedProjectBadge struct {
	proto.SessionTreeProject
	RoutedReport    bool `json:"routed_report,omitempty"`
	HasReportTarget bool `json:"has_report_target,omitempty"`
}

func (c *Component) projectDecorations(ctx context.Context, persisted []proto.SessionTreeNode) map[sessiontree.NodeKey]proto.SessionTreeProject {
	g := c.host.Graph()
	if g == nil || len(persisted) == 0 || nodegraph.ProjectsHidden(ctx) {
		return nil
	}
	ids := make([]nodegraphwire.NodeID, 0, len(persisted))
	for _, n := range persisted {
		ids = append(ids, nodegraphwire.SessionNodeID(n.MachineID, n.SessionID))
	}
	decs, err := g.Decorate(ctx, ids)
	if err != nil || len(decs) == 0 {
		return nil
	}
	out := make(map[sessiontree.NodeKey]proto.SessionTreeProject)
	for id, items := range decs {
		for _, item := range items {
			if item.Key != "project" {
				continue
			}
			var badge decodedProjectBadge
			if err := json.Unmarshal(item.Payload, &badge); err == nil && (badge.ID != "" || badge.Path != "") {
				out[sessiontree.NodeKey{MachineID: string(id.Scope), SessionID: string(id.Entity)}] = badge.SessionTreeProject
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (c *Component) projectReportDecoration(ctx context.Context, child proto.SessionTreeNode) decodedProjectBadge {
	g := c.host.Graph()
	if g == nil {
		return decodedProjectBadge{}
	}
	id := nodegraphwire.SessionNodeID(child.MachineID, child.SessionID)
	decs, err := g.Decorate(nodegraph.WithReportRouteCheck(ctx), []nodegraphwire.NodeID{id})
	if err != nil {
		return decodedProjectBadge{}
	}
	for _, item := range decs[id] {
		if item.Key == "project" {
			var badge decodedProjectBadge
			if json.Unmarshal(item.Payload, &badge) == nil {
				return badge
			}
		}
	}
	return decodedProjectBadge{}
}

func (c *Component) leadsProjectNode(ctx context.Context, caller sessiontree.NodeKey, node proto.SessionTreeNode) bool {
	if node.Kind != proto.SessionTreeKindProject || node.ResumeHandle == "" || node.ResumeHandle != caller.SessionID {
		return false
	}
	if caller.MachineID != c.host.ReferenceMachine(node.MachineID) && caller.MachineID != c.host.ReferenceMachine(sessiontree.RuntimeMachine(node)) {
		return false
	}
	g := c.host.Graph()
	if g == nil {
		return false
	}
	dst := nodegraphwire.SessionNodeID(node.MachineID, node.SessionID)
	conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Dst: &dst, Kind: nodegraphwire.ConnManages})
	if err != nil {
		return false
	}
	for _, conn := range conns {
		if conn.Src.Kind == nodegraphwire.KindSession && string(conn.Src.Entity) == caller.SessionID {
			return true
		}
	}
	return false
}

func sessionTreeVisibleAncestors(ancestors []proto.SessionTreeNode, root sessiontree.NodeKey) []proto.SessionTreeNode {
	if len(ancestors) > 0 && sessiontree.KeyOf(ancestors[0]) == root {
		return ancestors[1:]
	}
	return ancestors
}

func sessionTreeVisibleInputs(ctx context.Context, nodes []proto.SessionTreeNode, live []proto.Session) ([]proto.SessionTreeNode, []proto.Session) {
	if !nodegraph.ProjectsHidden(ctx) {
		return nodes, live
	}
	nodes = slices.Clone(nodes)
	managers := make(map[sessiontree.NodeKey]bool)
	for i := range nodes {
		n := &nodes[i]
		if sessiontree.IsProjectSessionID(n.SessionID) {
			managers[sessiontree.NodeKey{MachineID: sessiontree.RuntimeMachine(*n), SessionID: n.ResumeHandle}] = true
			n.Title, n.Description, n.DefaultPool, n.Instructions, n.ArtifactSummary = "", "", "", "", ""
			n.ResumeHandle = ""
		}
	}
	live = slices.DeleteFunc(slices.Clone(live), func(s proto.Session) bool {
		return managers[sessiontree.NodeKey{MachineID: s.MachineID, SessionID: s.SessionID}]
	})
	return nodes, live
}

func cloneStringKeyMap[V any](m map[sessiontree.NodeKey]V) map[sessiontree.NodeKey]V {
	return maps.Clone(m)
}
