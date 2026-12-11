package observeddiscovery

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// BackfillMarker is the assistant setting key recording that startup observed-session backfill ran.
const BackfillMarker = "project_tree.observed_sessions_sorted"

const discoveryBatch = 64

// Host is the narrow capability set observeddiscovery takes from the assistant Service.
type Host interface {
	platform.Base

	Graph() nodegraph.Port

	Canonical(machine string) string
	ResolvePhysicalMachine(machine string) (string, []string)
	FleetMachineIDs() []string
	NodeSession(machine, id string) (proto.Session, bool)
	NodeSessions(machine string) []proto.Session
	FleetShownSessions() map[string][]proto.Session
	EnsureSubagentsChecked(ctx context.Context, machine string, sessions []string)
	SubagentParentLinks(keys []sessiontree.NodeKey) map[sessiontree.NodeKey]sessiontree.NodeKey
	ArchiveSessions(ctx context.Context) ([]proto.Session, error)
	DirectionMachines(ctx context.Context) map[string]string
	KnownRecordedSessions(ctx context.Context) ([]proto.Session, error)
	TodoWorkerSupervisors(ctx context.Context, keys []sessiontree.NodeKey) (map[sessiontree.NodeKey]string, error)
	ProjectLiveSessions(sessions []proto.Session, complete bool) []proto.Session
	BroadcastChanged(ctx context.Context)
}

// Component reconciles observed sessions and startup backfills into nodegraph.
type Component struct {
	host Host
}

// New constructs an observeddiscovery Component backed by host. A nil host is a defect.
func New(host Host) *Component {
	if host == nil {
		defect.Raise("observeddiscovery.New", "the host is nil")
	}
	return &Component{host: host}
}

// Module registers observeddiscovery's GraphSubscriber through kernel/seam.
type Module struct {
	comp *Component
}

// NewModule wraps comp as a seam.Module. A nil comp is a defect.
func NewModule(comp *Component) Module {
	if comp == nil {
		defect.Raise("observeddiscovery.NewModule", "the component is nil")
	}
	return Module{comp: comp}
}

// Name is the observeddiscovery module's name in the kernel.
func (Module) Name() seam.ModuleName { return seam.NewModuleName("observeddiscovery") }

// Register adds observeddiscovery's GraphSubscriber through k.
func (m Module) Register(k seam.Kernel) {
	if m.comp == nil {
		defect.Raise("observeddiscovery.Module.Register", "a Module comes from NewModule")
	}
	k.GraphSubscriber(discoverySubscriber{comp: m.comp})
}

// BackfillOnStartup retries startup backfill until it succeeds or ctx is canceled.
func (c *Component) BackfillOnStartup(ctx context.Context) {
	for ctx.Err() == nil {
		if err := c.Backfill(ctx); err != nil && ctx.Err() == nil {
			c.host.Logf("assistant: backfill session tree: %v", err)
		} else {
			return
		}
		timer := time.NewTimer(time.Minute)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// Backfill runs one idempotent observed-session backfill pass gated by BackfillMarker.
func (c *Component) Backfill(ctx context.Context) error {
	if st := c.host.Store(); st != nil {
		var done bool
		if _, err := st.Setting(ctx, BackfillMarker, &done); err != nil || done {
			return err
		}
	}
	known := make(map[sessiontree.NodeKey]proto.Session)
	add := func(row proto.Session) {
		row.MachineID, _ = c.host.ResolvePhysicalMachine(row.MachineID)
		if row.SessionID != "" && !row.IsDeleted() {
			key := sessiontree.NodeKey{MachineID: row.MachineID, SessionID: row.SessionID}
			old := known[key]
			row.Cwd = cmp.Or(row.Cwd, old.Cwd)
			row.Title = cmp.Or(row.Title, old.Title)
			if row.UpdatedAt.Before(old.UpdatedAt) {
				row.UpdatedAt = old.UpdatedAt
			}
			if row.ParentSessionID == "" && old.ParentSessionID != "" {
				row.ParentSessionID = old.ParentSessionID
				row.SetSubagentProvenance(old.ParentMachineID(), old.A2ATaskID(), old.SubagentOrigin())
			}
			known[key] = row
		}
	}
	projectSessions, err := c.knownProjectSessions(ctx)
	if err != nil {
		return err
	}
	for _, row := range projectSessions {
		add(row)
	}
	archived, err := c.host.ArchiveSessions(ctx)
	if err != nil {
		return err
	}
	for _, row := range archived {
		add(row)
	}
	for _, mid := range c.host.FleetMachineIDs() {
		for _, row := range c.host.NodeSessions(mid) {
			row.MachineID = mid
			add(row)
		}
	}
	for _, row := range c.host.ProjectLiveSessions(nil, false) {
		add(row)
	}
	if err := c.RegisterRows(ctx, slices.Collect(maps.Values(known))); err != nil {
		return err
	}
	if st := c.host.Store(); st != nil {
		return st.PutSetting(ctx, BackfillMarker, true)
	}
	return nil
}

// RegisterRows registers observed session rows into nodegraph, parents before children.
// graphSnapshotMaxAge bounds how long RegisterRows trusts one graph listing before reloading it.
const graphSnapshotMaxAge = 2 * time.Second

func (c *Component) RegisterRows(ctx context.Context, rows []proto.Session) error {
	if len(rows) == 0 {
		return nil
	}
	g := c.host.Graph()
	if g == nil {
		return nil
	}
	g.Emit(ctx, nodegraphwire.Event{Kind: nodegraphwire.ProjectTreeInitRequested})
	root, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return err
	}
	inventory := make(map[sessiontree.NodeKey]proto.Session, len(rows))
	ids := make(map[string][]string)
	for _, row := range rows {
		row.MachineID, _ = c.host.ResolvePhysicalMachine(row.MachineID)
		key := sessiontree.NodeKey{MachineID: row.MachineID, SessionID: row.SessionID}
		if !sessiontree.ValidFilingNodeKey(key) || row.IsDeleted() || key == root {
			continue
		}
		inventory[key] = row
		ids[key.MachineID] = append(ids[key.MachineID], key.SessionID)
	}
	for machine, sessions := range ids {
		for batch := range slices.Chunk(sessions, discoveryBatch) {
			c.host.EnsureSubagentsChecked(ctx, machine, batch)
		}
	}
	supervisors, err := c.registrationSupervisors(ctx, inventory, root)
	if err != nil {
		return err
	}
	links := c.host.SubagentParentLinks(slices.Collect(maps.Keys(inventory)))

	visiting := make(map[sessiontree.NodeKey]bool)
	resolved := make(map[sessiontree.NodeKey]*proto.SessionTreeNode)
	var nodes *graphNodes
	var nodesAt time.Time
	find := func(key sessiontree.NodeKey) (*proto.SessionTreeNode, error) {
		// Reload past the age bound so a parent published by another writer during a long batch is seen.
		if nodes == nil || time.Since(nodesAt) >= graphSnapshotMaxAge {
			var err error
			started := time.Now() // age the listing from when it started
			nodes, err = graphTreeNodesMap(ctx, g)
			if err != nil {
				return nil, err
			}
			nodesAt = started
		}
		return c.findNodeInMap(ctx, nodes, key.MachineID, key.SessionID)
	}
	changed := false
	defer func() {
		if changed {
			c.host.BroadcastChanged(ctx)
		}
	}()
	var register func(sessiontree.NodeKey) (*proto.SessionTreeNode, error)
	register = func(key sessiontree.NodeKey) (*proto.SessionTreeNode, error) {
		if visiting[key] {
			return nil, nil
		}
		if node, known := resolved[key]; known {
			return node, nil
		}
		node, err := find(key)
		if err != nil {
			return nil, err
		}
		row, seen := inventory[key]
		if !seen || node != nil && (!node.Observed || sessiontree.KeyOf(*node) != key ||
			node.ParentMachineID != root.MachineID || node.ParentSessionID != root.SessionID) {
			resolved[key] = node
			return node, nil
		}
		visiting[key] = true
		defer delete(visiting, key)
		parent := root
		for _, candidate := range sessionRegistrationParents(row, links[key], supervisors[key]) {
			candidate.MachineID, _ = c.host.ResolvePhysicalMachine(candidate.MachineID)
			if candidate == key {
				continue
			}
			n, err := register(candidate)
			if err != nil {
				return nil, err
			}
			if n != nil && sessiontree.KeyOf(*n) != key && n.Depth < sessiontree.HardMaxDepth {
				parent = sessiontree.KeyOf(*n)
				break
			}
		}
		if node == nil || parent != root {
			wrote, err := c.registerObservedSession(ctx, g, row, parent)
			if errors.Is(err, sessiontree.ErrCycleDetected) || errors.Is(err, sessiontree.ErrMaxDepthExceeded) {
				wrote, err = c.registerObservedSession(ctx, g, row, root)
			}
			if err != nil {
				return nil, err
			}
			// The registration read may have found a node published since the last listing.
			nodes = nil
			changed = changed || wrote
			node, err = find(key)
			if err != nil {
				return nil, err
			}
		}
		resolved[key] = node
		return node, nil
	}
	keys := slices.Collect(maps.Keys(inventory))
	slices.SortFunc(keys, func(a, b sessiontree.NodeKey) int {
		return cmp.Or(cmp.Compare(a.MachineID, b.MachineID), cmp.Compare(a.SessionID, b.SessionID))
	})
	for _, key := range keys {
		if _, err := register(key); err != nil {
			return err
		}
	}
	return nil
}

func sessionRegistrationParents(row proto.Session, parentLink, supervisor sessiontree.NodeKey) []sessiontree.NodeKey {
	direct := row
	direct.Hierarchy = nil
	direct.SetParentAgentID(row.ParentAgentID())
	direct.SetSubagentProvenance(row.ParentMachineID(), row.A2ATaskID(), row.SubagentOrigin())
	parents := sessiontree.LiveParentCandidates(direct)
	if parentLink.SessionID != "" {
		parents = append(parents, sessiontree.NodeKey{
			MachineID: cmp.Or(parentLink.MachineID, row.MachineID), SessionID: parentLink.SessionID,
		})
	}
	if id := row.AskingParentSessionID(); id != "" {
		parents = append(parents, sessiontree.NodeKey{MachineID: cmp.Or(row.ParentMachineID(), row.MachineID), SessionID: id})
	}
	if id := row.FoldedUnder(); id != "" {
		parents = append(parents, sessiontree.NodeKey{MachineID: cmp.Or(row.FoldedUnderMachineID(), row.MachineID), SessionID: id})
	}
	if row.RootSessionID != "" {
		parents = append(parents, sessiontree.NodeKey{MachineID: cmp.Or(row.ParentMachineID(), row.MachineID), SessionID: row.RootSessionID})
	}
	if supervisor.SessionID != "" {
		parents = append(parents, supervisor)
	}
	return parents
}

func (c *Component) registerObservedSession(ctx context.Context, g nodegraph.Port, row proto.Session, parentKey sessiontree.NodeKey) (bool, error) {
	rootKey, err := getGraphProjectRoot(ctx, g)
	if err != nil {
		return false, err
	}
	nodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return false, err
	}
	key := sessiontree.NodeKey{MachineID: row.MachineID, SessionID: row.SessionID}
	if existing, found := nodes.byKey[key]; found {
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
		byRoot := sessiontree.FilterNodesByRoot(slices.Collect(maps.Values(nodes.byKey)), existing.RootMachineID, existing.RootSessionID)
		parent, ok := nodes.byKey[parentKey]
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
	parent, found := nodes.byKey[parentKey]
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

func (c *Component) registrationSupervisors(ctx context.Context, rows map[sessiontree.NodeKey]proto.Session, root sessiontree.NodeKey) (map[sessiontree.NodeKey]sessiontree.NodeKey, error) {
	workers, err := c.host.TodoWorkerSupervisors(ctx, slices.Collect(maps.Keys(rows)))
	if err != nil {
		return nil, err
	}
	out := make(map[sessiontree.NodeKey]sessiontree.NodeKey, len(workers))
	if len(workers) == 0 {
		return out, nil
	}
	projectManagers, err := c.projectManagerNodeKeys(ctx)
	if err != nil {
		return nil, err
	}
	directionMachines := c.host.DirectionMachines(ctx)
	for key, id := range workers {
		switch {
		case id == root.SessionID:
			out[key] = root
		case projectManagers[id].SessionID != "":
			out[key] = projectManagers[id]
		case directionMachines[id] != "":
			out[key] = sessiontree.NodeKey{MachineID: directionMachines[id], SessionID: id}
		default:
			var parent sessiontree.NodeKey
			for candidate := range rows {
				if candidate.SessionID == id {
					if parent.SessionID != "" {
						parent = sessiontree.NodeKey{}
						break
					}
					parent = candidate
				}
			}
			if parent.SessionID != "" {
				out[key] = parent
			}
		}
	}
	return out, nil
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

func (c *Component) findNode(ctx context.Context, g nodegraph.Reader, machine, session string) (*proto.SessionTreeNode, error) {
	allNodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return nil, err
	}
	return c.findNodeInMap(ctx, allNodes, machine, session)
}

func (c *Component) findNodeInMap(ctx context.Context, allNodes *graphNodes, machine, session string) (*proto.SessionTreeNode, error) {
	canon, aliases := c.host.ResolvePhysicalMachine(strings.TrimSpace(machine))
	machines := append([]string{canon}, aliases...)
	keys := make([]sessiontree.NodeKey, 0, len(machines))
	for _, m := range machines {
		keys = append(keys, sessiontree.NodeKey{MachineID: strings.TrimSpace(m), SessionID: strings.TrimSpace(session)})
	}
	n, err := sessiontree.ResolveNode(keys, func(key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
		if !byHandle {
			if row, ok := allNodes.byKey[key]; ok {
				cp := row
				return &cp, nil
			}
			return nil, nil
		}
		return findByHandleInMap(allNodes, key.MachineID, key.SessionID), nil
	})
	if err != nil || n != nil {
		return n, err
	}
	trimmed := strings.TrimSpace(session)
	for _, m := range machines {
		m = strings.TrimSpace(m)
		if live, ok := c.host.NodeSession(m, trimmed); ok && live.SessionID == trimmed {
			for _, alias := range live.Aliases() {
				if found := findByHandleInMap(allNodes, m, alias); found != nil {
					return found, nil
				}
			}
		}
	}
	return nil, nil
}

// graphNodes is one listing of the graph's tree nodes by key, with a resume-handle index built on first use: a
// discovery batch looks up handles for every pushed row, and scanning the whole listing per lookup made it
// O(rows x nodes). The listing is never changed in place; a new listing gets a new graphNodes.
type graphNodes struct {
	byKey    map[sessiontree.NodeKey]proto.SessionTreeNode
	byHandle map[string][]proto.SessionTreeNode
}

func newGraphNodes(byKey map[sessiontree.NodeKey]proto.SessionTreeNode) *graphNodes {
	return &graphNodes{byKey: byKey}
}

func findByHandleInMap(all *graphNodes, machine, handle string) *proto.SessionTreeNode {
	if handle == "" {
		return nil
	}
	if all.byHandle == nil {
		all.byHandle = make(map[string][]proto.SessionTreeNode)
		for _, n := range all.byKey {
			if n.ResumeHandle != "" {
				all.byHandle[n.ResumeHandle] = append(all.byHandle[n.ResumeHandle], n)
			}
		}
	}
	var latest *proto.SessionTreeNode
	for _, n := range all.byHandle[handle] {
		if (machine == "" || n.MachineID == machine || sessiontree.RuntimeMachine(n) == machine) && n.ResumeHandle == handle &&
			(latest == nil || n.UpdatedAt.After(latest.UpdatedAt) || n.UpdatedAt.Equal(latest.UpdatedAt) && n.SessionID < latest.SessionID) {
			cp := n
			latest = &cp
		}
	}
	return latest
}

func graphTreeNodesMap(ctx context.Context, g nodegraph.Reader) (*graphNodes, error) {
	gnodes, err := g.ListNodes(ctx, nodegraphwire.NodeFilter{})
	if err != nil {
		return nil, err
	}
	out := make(map[sessiontree.NodeKey]proto.SessionTreeNode, len(gnodes))
	for _, gn := range gnodes {
		if n, ok := nodegraph.SessionTreeNodeFromGraphNode(gn); ok {
			out[sessiontree.KeyOf(n)] = n
		}
	}
	return newGraphNodes(out), nil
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

type discoverySubscriber struct {
	comp *Component
}

func (discoverySubscriber) Name() string { return "observeddiscovery" }

func (s discoverySubscriber) OnGraphEvent(ctx context.Context, ev nodegraphwire.Event) {
	if ev.Kind != nodegraphwire.ObservedDiscoveryRequested {
		return
	}
	if rows, ok := nodegraph.UnmarshalSessionRowsPayload(ev.Payload); ok && len(rows) > 0 {
		if ev.NodeID.Kind == nodegraphwire.KindSession && len(rows) == 1 {
			g := s.comp.host.Graph()
			if g == nil {
				return
			}
			cur, err := s.comp.findNode(ctx, g, string(ev.NodeID.Scope), string(ev.NodeID.Entity))
			if err != nil || cur == nil {
				return
			}
			n := *cur
			if !n.Observed && n.Hibernated && !n.Hibernating && n.ResumeHandle == "" && !n.State.Terminal() && !sessiontree.IsProjectSessionID(n.SessionID) {
				n.Hibernated, n.ResumeHandle, n.UpdatedAt = false, string(ev.NodeID.Entity), time.Now().UTC()
				_, _ = g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, false))
			}
			return
		}
		if err := s.comp.RegisterRows(ctx, rows); err != nil {
			s.comp.host.Logf("register observed discovery rows: %v", err)
		}
	}
}
