package projects

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

type ProjectStore interface {
	InitializeProjectTree(context.Context, string, string) error
	RegisterObservedSession(context.Context, proto.Session, sessiontree.NodeKey) (bool, error)
	ProjectTreeRoot(context.Context) (sessiontree.NodeKey, error)
	UnsortedProjectManager(context.Context) (string, error)
	SaveProjectRouting(context.Context, string, string, any, bool, bool,
		func([]assistantwire.ProjectRecord, assistantwire.ProjectRuleset) ([]assistantwire.ProjectRecord, []assistantwire.ProjectRule, error),
	) error
	ProjectRules(context.Context) (assistantwire.ProjectRuleset, error)
	ReserveProjectModelCall(context.Context, string, []db.ProjectModelInput, int, time.Time) ([]int, error)
	ProjectOwnerCorrections(context.Context) ([]assistantwire.ProjectAssignment, error)
	ChangeProjectRules(context.Context, func(assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error)) (assistantwire.ProjectRuleset, error)
	RecordProjectSessions(context.Context, map[string]assistantwire.ProjectRuleAttributes) error
	ProjectSessionAttributes(context.Context, []string) (assistantwire.ProjectRuleAttributes, error)
	ProjectCheckoutRemote(context.Context, string, string) (*string, error)
	RecordProjectCheckoutRemote(context.Context, string, string, string) error
	ProjectSubjectIDs(context.Context, string, string, int) ([]string, error)
	ListProjects(context.Context) ([]assistantwire.ProjectRecord, error)
	GetProject(context.Context, assistantwire.ProjectID) (assistantwire.ProjectRecord, error)
	CreateProject(context.Context, assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error)
	UpdateProject(context.Context, assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error)
	GetProjectAssignment(context.Context, db.ProjectSubject) (assistantwire.ProjectAssignment, error)
	GetProjectAssignmentWithGraphChange(context.Context, db.ProjectSubject) (assistantwire.ProjectAssignment, bool, error)
	SessionProjectAssignments(context.Context, []string) (map[string]assistantwire.ProjectAssignment, map[string]time.Time, error)
	TodoProjectAssignments(context.Context, []string) (map[string]assistantwire.ProjectAssignment, error)
	ListProjectAssignments(context.Context, assistantwire.ProjectID, string, string, assistantwire.ProjectSubjectID, int) ([]assistantwire.ProjectAssignment, error)
	AssignProject(context.Context, db.ProjectFiling, string,
		func(*assistantwire.ProjectAssignment, assistantwire.ProjectAssignment) (assistantwire.ProjectAssignmentChange, error),
	) (assistantwire.ProjectAssignmentChange, error)
	ImportProjects(context.Context, string, db.ProjectImportPlan, func([]assistantwire.ProjectRecord) []db.ProjectFiling, ...[]db.ProjectRemoval) error
}

// Store returns the active ProjectStore (Postgres when available, else the in-memory ProjectBook).
func (c *Component) Store() ProjectStore { return c.projectStore() }

func (c *Component) projectStore() ProjectStore {
	if st, ok := c.host.Store().(interface{ Projects() db.ProjectStore }); ok {
		return st.Projects()
	}
	return &c.projects
}

// ProjectBook is the fallback when the assistant runs without Postgres.
// Hard invariant: b.mu is NEVER held across any nodegraph.Port call.
type ProjectBook struct {
	graph           nodegraph.Port
	root            sessiontree.NodeKey
	unsortedManager string
	rules           assistantwire.ProjectRuleset
	sessionAttrs    map[string]assistantwire.ProjectRuleAttributes
	checkoutRemotes map[[2]string]string
	mu              sync.Mutex
	projects        map[assistantwire.ProjectID]assistantwire.ProjectRecord
	assignments     map[[2]string]assistantwire.ProjectAssignment
	events          []projectEvent
	modelAttempts   map[[2]string]projectModelAttempts
	modelCalls      []time.Time
	imports         map[string]map[string]string
	importedAt      map[string]time.Time
	removals        map[string]time.Time
}

func (b *ProjectBook) nodeGraph() nodegraph.Port {
	b.mu.Lock()
	g := b.graph
	if g == nil {
		g = nodegraph.NewMemGraph()
		b.graph = g
	}
	b.mu.Unlock()
	return g
}

type projectEvent struct {
	assignment assistantwire.ProjectAssignment
	from       assistantwire.ProjectID
	actor      string
	superseded *assistantwire.ProjectAssignment
}

func (b *ProjectBook) ListProjects(_ context.Context) ([]assistantwire.ProjectRecord, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]assistantwire.ProjectRecord, 0, len(b.projects))
	for _, id := range slices.Sorted(maps.Keys(b.projects)) {
		out = append(out, cloneProject(b.projects[id]))
	}
	return out, nil
}

func (b *ProjectBook) GetProject(_ context.Context, id assistantwire.ProjectID) (assistantwire.ProjectRecord, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p, ok := b.projects[id]
	if !ok {
		return p, db.ErrProjectNotFound
	}
	return cloneProject(p), nil
}

func (b *ProjectBook) CreateProject(ctx context.Context, p assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	g := b.nodeGraph()
	rootKey, nodes, err := b.ensureGraphRoot(ctx, g)
	if err != nil {
		return assistantwire.ProjectRecord{}, err
	}
	b.mu.Lock()
	saved, node, parentKey, err := b.planCreateLocked(p, rootKey, nodes)
	if err != nil {
		b.mu.Unlock()
		return assistantwire.ProjectRecord{}, err
	}
	b.mu.Unlock()

	if err := commitProjectNode(ctx, g, node, parentKey); err != nil {
		b.mu.Lock()
		delete(b.projects, saved.ID)
		b.mu.Unlock()
		return assistantwire.ProjectRecord{}, err
	}
	return cloneProject(saved), nil
}

func (b *ProjectBook) planCreateLocked(p assistantwire.ProjectRecord, rootKey sessiontree.NodeKey, nodes map[sessiontree.NodeKey]proto.SessionTreeNode) (assistantwire.ProjectRecord, proto.SessionTreeNode, sessiontree.NodeKey, error) {
	if _, exists := b.projects[p.ID]; exists {
		return assistantwire.ProjectRecord{}, proto.SessionTreeNode{}, sessiontree.NodeKey{}, db.ErrProjectConflict
	}
	if len(b.projects) >= assistantwire.ProjectLimit {
		return assistantwire.ProjectRecord{}, proto.SessionTreeNode{}, sessiontree.NodeKey{}, db.ErrProjectLimit
	}
	if err := db.ValidateProjectLinks(p, b.projects); err != nil {
		return assistantwire.ProjectRecord{}, proto.SessionTreeNode{}, sessiontree.NodeKey{}, err
	}
	if b.projects == nil {
		b.projects = make(map[assistantwire.ProjectID]assistantwire.ProjectRecord)
	}
	for _, existing := range b.projects {
		if p.MasterDirectionID != "" && p.MasterDirectionID == existing.MasterDirectionID {
			return assistantwire.ProjectRecord{}, proto.SessionTreeNode{}, sessiontree.NodeKey{}, db.ErrProjectManagerBound
		}
	}
	parentKey := b.projectParentWithRootLocked(p.ParentID, rootKey)
	parent, ok := nodes[parentKey]
	if !ok {
		return assistantwire.ProjectRecord{}, proto.SessionTreeNode{}, sessiontree.NodeKey{}, sessiontree.ErrParentNotFound
	}
	n, err := sessiontree.PlanDormantProject(parent, proto.SessionTreeSpawnRequest{
		ParentMachineID: parent.MachineID, ParentSessionID: parent.SessionID,
		MachineID: rootKey.MachineID, SessionID: "pn_" + randomHex(16),
		Title: p.Name, Description: p.Description, DefaultPool: p.DefaultPool, Instructions: p.Scope,
	}, p.CreatedAt)
	if err != nil {
		return assistantwire.ProjectRecord{}, proto.SessionTreeNode{}, sessiontree.NodeKey{}, err
	}
	if p.MasterDirectionID != "" {
		n.ResumeHandle = p.MasterDirectionID.String()
	}
	if _, exists := nodes[sessiontree.KeyOf(n)]; exists {
		return assistantwire.ProjectRecord{}, proto.SessionTreeNode{}, sessiontree.NodeKey{}, sessiontree.ErrDuplicateNode
	}
	nodes[sessiontree.KeyOf(n)] = n
	p.NodeKey = string(n.EntityRef())
	p.MasterDirectionID = cmp.Or(p.MasterDirectionID, wireids.ConversationID(n.SessionID))
	p.Revision, p.UpdatedAt = 1, p.CreatedAt
	b.projects[p.ID] = cloneProject(p)
	return p, n, parentKey, nil
}

func commitProjectNode(ctx context.Context, g nodegraph.Port, n proto.SessionTreeNode, parentKey sessiontree.NodeKey) error {
	if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, false)); err != nil {
		return err
	}
	if parentKey.SessionID != "" {
		if _, err := g.PutConnection(withOwnerFiling(ctx), nodegraphwire.Connection{
			Src:    nodegraphwire.SessionNodeID(n.MachineID, n.SessionID),
			Dst:    nodegraphwire.SessionNodeID(parentKey.MachineID, parentKey.SessionID),
			Kind:   nodegraphwire.ConnParent,
			Source: nodegraphwire.SourceExplicitBinding,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (b *ProjectBook) UpdateProject(ctx context.Context, p assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	g := b.nodeGraph()
	rootKey, _, err := b.ensureGraphRoot(ctx, g)
	if err != nil {
		return assistantwire.ProjectRecord{}, err
	}
	b.mu.Lock()
	old, ok := b.projects[p.ID]
	if !ok {
		b.mu.Unlock()
		return assistantwire.ProjectRecord{}, db.ErrProjectNotFound
	}
	if p.Revision != old.Revision {
		b.mu.Unlock()
		return assistantwire.ProjectRecord{}, db.ErrProjectConflict
	}
	if err := db.ValidateProjectLinks(p, b.projects); err != nil {
		b.mu.Unlock()
		return assistantwire.ProjectRecord{}, err
	}
	if p.MasterDirectionID != "" && p.MasterDirectionID != old.MasterDirectionID {
		b.mu.Unlock()
		return assistantwire.ProjectRecord{}, db.ErrProjectManagerBound
	}
	p.MasterDirectionID = old.MasterDirectionID
	if p.ManagerSettings == nil {
		p.ManagerSettings = old.ManagerSettings
	}
	p.NodeKey = old.NodeKey
	parentKey := b.projectParentWithRootLocked(p.ParentID, rootKey)
	b.mu.Unlock()

	key := projectNodeKey(p.NodeKey)
	moved, err := reparentGraphSubtree(withOwnerFiling(ctx), g, key, parentKey, rootKey, nodegraphwire.SourceExplicitBinding)
	if err != nil {
		return assistantwire.ProjectRecord{}, err
	}
	moved.Title, moved.Description, moved.DefaultPool, moved.Instructions = p.Name, p.Description, p.DefaultPool, p.Scope
	if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(moved, false)); err != nil {
		return assistantwire.ProjectRecord{}, err
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	cur, ok := b.projects[p.ID]
	if !ok || cur.Revision != old.Revision {
		return assistantwire.ProjectRecord{}, db.ErrProjectConflict
	}
	p.Revision++
	p.CreatedAt = old.CreatedAt
	if p.UpdatedAt.Before(old.UpdatedAt) {
		p.UpdatedAt = old.UpdatedAt
	}
	b.projects[p.ID] = cloneProject(p)
	return cloneProject(p), nil
}

func cloneProject(p assistantwire.ProjectRecord) assistantwire.ProjectRecord {
	if p.ManagerSettings != nil {
		settings := *p.ManagerSettings
		p.ManagerSettings = &settings
	}
	p.Aliases = slices.Clone(p.Aliases)
	p.EscalationTargets = slices.Clone(p.EscalationTargets)
	p.ReportTo = slices.Clone(p.ReportTo)
	p.Signals.Folders = slices.Clone(p.Signals.Folders)
	p.Signals.Repos = slices.Clone(p.Signals.Repos)
	p.Signals.ExternalRefs = slices.Clone(p.Signals.ExternalRefs)
	p.Signals.Keywords = slices.Clone(p.Signals.Keywords)
	return p
}

func (b *ProjectBook) GetProjectAssignment(ctx context.Context, subject db.ProjectSubject) (assistantwire.ProjectAssignment, error) {
	a, _, err := b.GetProjectAssignmentWithGraphChange(ctx, subject)
	return a, err
}

// GetProjectAssignmentWithGraphChange also reports whether alias repair could have changed the session tree.
func (b *ProjectBook) GetProjectAssignmentWithGraphChange(ctx context.Context, subject db.ProjectSubject) (assistantwire.ProjectAssignment, bool, error) {
	if _, id := subject.Canonical(); id == "" {
		return assistantwire.ProjectAssignment{}, false, db.ErrProjectSubject
	}
	g := b.nodeGraph()
	nodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return assistantwire.ProjectAssignment{}, false, err
	}
	subject, err = resolveGraphFilingSubject(nodes, subject)
	if err != nil {
		return assistantwire.ProjectAssignment{}, false, err
	}
	b.mu.Lock()
	winner, losers := b.projectSubjectRows(subject)
	current := b.reconcileProjectSubjectLocked(subject, winner, losers)
	unfileTargets := collectLoserUnfileKeys(losers, winner.NodeKey)
	rootKey := b.root
	b.mu.Unlock()

	graphChanged := b.unfileAliasesInGraph(ctx, g, unfileTargets, rootKey)
	if current.SubjectID == "" {
		return current, graphChanged, db.ErrProjectNotFound
	}
	return current, graphChanged, nil
}

func (b *ProjectBook) ListProjectAssignments(_ context.Context, projectID assistantwire.ProjectID, kind, afterKind string, afterID assistantwire.ProjectSubjectID, limit int) ([]assistantwire.ProjectAssignment, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rows := make([]assistantwire.ProjectAssignment, 0)
	for key, a := range b.assignments {
		if db.IsDerivedProjectSource(a.Source) || kind != "" && key[0] != kind || key[0] < afterKind || key[0] == afterKind && key[1] <= string(afterID) {
			continue
		}
		if projectID == "" {
			if a.State != "suggested" && a.State != "unassigned" {
				continue
			}
		} else if a.ProjectID != projectID || a.State != "assigned" {
			continue
		}
		rows = append(rows, a)
	}
	slices.SortFunc(rows, func(a, b assistantwire.ProjectAssignment) int {
		return cmp.Or(cmp.Compare(a.SubjectKind, b.SubjectKind), cmp.Compare(a.SubjectID, b.SubjectID))
	})
	return rows[:min(len(rows), limit)], nil
}

func (b *ProjectBook) AssignProject(ctx context.Context, filing db.ProjectFiling, actor string,
	decide func(*assistantwire.ProjectAssignment, assistantwire.ProjectAssignment) (assistantwire.ProjectAssignmentChange, error),
) (assistantwire.ProjectAssignmentChange, error) {
	subject, proposed := filing.Subject(), filing.Assignment()
	if _, id := subject.Canonical(); id == "" || db.IsDerivedProjectSource(proposed.Source) {
		return assistantwire.ProjectAssignmentChange{}, db.ErrProjectSubject
	}
	g := b.nodeGraph()
	rootKey, nodes, err := b.ensureGraphRoot(ctx, g)
	if err != nil {
		return assistantwire.ProjectAssignmentChange{}, err
	}
	subject, err = resolveGraphFilingSubject(nodes, subject)
	if err != nil {
		return assistantwire.ProjectAssignmentChange{}, err
	}
	proposed = subject.Bind(proposed)

	b.mu.Lock()
	winner, losers := b.projectSubjectRows(subject)
	var old *assistantwire.ProjectAssignment
	if winner.SubjectID != "" {
		current := subject.Bind(winner)
		if current.Locked && proposed.Source != "user" {
			reconciled := b.reconcileProjectSubjectLocked(subject, winner, losers)
			unfileTargets := collectLoserUnfileKeys(losers, winner.NodeKey)
			b.mu.Unlock()
			b.unfileAliasesInGraph(ctx, g, unfileTargets, rootKey)
			return assistantwire.ProjectAssignmentChange{Assignment: reconciled}, nil
		}
		old = &current
	}
	if err := filing.ValidateRulesetRevision(max(1, b.rules.Revision)); err != nil {
		b.mu.Unlock()
		return assistantwire.ProjectAssignmentChange{}, err
	}
	if err := filing.ValidateProjectCatalogRevision(func() (string, error) {
		revisions := make(map[assistantwire.ProjectID]int64, len(b.projects))
		for id, p := range b.projects {
			revisions[id] = p.Revision
		}
		return db.ProjectCatalogRevision(revisions), nil
	}); err != nil {
		b.mu.Unlock()
		return assistantwire.ProjectAssignmentChange{}, err
	}
	if subject.SessionNode().SessionID != "" {
		heldOut := b.graphSessionHeldOutLocked(nodes, subject.SessionNode())
		if err := filing.ValidateProjectHoldOut(func() (bool, error) {
			return heldOut, nil
		}); err != nil {
			b.mu.Unlock()
			return assistantwire.ProjectAssignmentChange{}, err
		}
	}
	next, err := decide(old, proposed)
	if err != nil {
		b.mu.Unlock()
		return next, err
	}
	if winner.PendingMove && proposed.Source == "user" {
		next.Changed = true
		next.Assignment.PendingMove = false
	}
	var targetProjectNode string
	if next.Changed && next.Assignment.ProjectID != "" {
		p, exists := b.projects[next.Assignment.ProjectID]
		if !exists {
			b.mu.Unlock()
			return assistantwire.ProjectAssignmentChange{}, db.ErrProjectNotFound
		}
		if err := filing.ValidateTarget(p.Status, p.Revision); err != nil {
			b.mu.Unlock()
			return assistantwire.ProjectAssignmentChange{}, err
		}
		targetProjectNode = p.NodeKey
	}
	var targetParent sessiontree.NodeKey
	if next.Changed {
		targetParent = rootKey
		if next.Assignment.State == "assigned" && targetProjectNode != "" {
			targetParent = projectNodeKey(targetProjectNode)
		}
	}
	b.reconcileProjectSubjectLocked(subject, winner, losers)
	unfileTargets := collectLoserUnfileKeys(losers, winner.NodeKey)
	b.mu.Unlock()

	b.unfileAliasesInGraph(ctx, g, unfileTargets, rootKey)

	if next.Changed {
		nodeKey, err := attachGraphFilingSubject(ctx, g, subject, next.Assignment, db.AssignedProjectID(winner), targetParent, rootKey)
		if err != nil {
			return assistantwire.ProjectAssignmentChange{}, err
		}
		next.Assignment.NodeKey = nodeKey

		b.mu.Lock()
		next.Assignment = b.recordLocked(subject, next.Assignment, winner.ProjectID, actor)
		b.mu.Unlock()
	}
	return next, nil
}

func (b *ProjectBook) projectSubjectRows(subject db.ProjectSubject) (assistantwire.ProjectAssignment, []assistantwire.ProjectAssignment) {
	kind, _ := subject.Canonical()
	ids := subject.StorageIDs()
	rows := make([]assistantwire.ProjectAssignment, 0, len(ids))
	var removal time.Time
	if kind == "session" {
		for _, id := range ids {
			if at := b.removals[id]; at.After(removal) {
				removal = at
			}
		}
	}
	var suppressed []assistantwire.ProjectAssignment
	for _, id := range ids {
		if a, ok := b.assignments[[2]string{kind, id}]; ok {
			if db.SuppressedImport(a, removal) {
				suppressed = append(suppressed, a)
			} else {
				rows = append(rows, a)
			}
		}
	}
	if key := subject.SessionNode(); kind == "session" && key.SessionID != "" {
		ref := string(proto.SessionEntityRef(key.MachineID, key.SessionID))
		for index, a := range b.assignments {
			if index[0] != kind || a.NodeKey != ref || slices.Contains(ids, index[1]) {
				continue
			}
			if db.SuppressedImport(a, removal) {
				suppressed = append(suppressed, a)
			} else {
				rows = append(rows, a)
			}
		}
	}
	winner, losers := subject.Reconcile(rows)
	return winner, append(losers, suppressed...)
}

func collectLoserUnfileKeys(losers []assistantwire.ProjectAssignment, keep string) []sessiontree.NodeKey {
	var out []sessiontree.NodeKey
	for _, loser := range losers {
		if loser.State == "assigned" && !loser.PendingMove && loser.NodeKey != "" && loser.NodeKey != keep {
			out = append(out, projectNodeKey(loser.NodeKey))
		}
	}
	return out
}

func (b *ProjectBook) unfileAliasesInGraph(ctx context.Context, g nodegraph.Port, keys []sessiontree.NodeKey, rootKey sessiontree.NodeKey) bool {
	if len(keys) == 0 || rootKey.SessionID == "" {
		return false
	}
	fctx := withOwnerFiling(ctx)
	for _, k := range keys {
		_, _ = reparentGraphSubtree(fctx, g, k, rootKey, rootKey, nodegraphwire.SourceOwnerLock)
	}
	return true
}

func (b *ProjectBook) reconcileProjectSubjectLocked(subject db.ProjectSubject, winner assistantwire.ProjectAssignment, losers []assistantwire.ProjectAssignment) assistantwire.ProjectAssignment {
	canonical := subject.Bind(winner)
	if winner.SubjectID == "" {
		canonical = subject.Bind(assistantwire.ProjectAssignment{State: "unassigned", Source: "import", Reason: "newer legacy removal"})
	}
	for _, loser := range losers {
		delete(b.assignments, [2]string{loser.SubjectKind, string(loser.SubjectID)})
		b.events = append(b.events, projectEvent{
			assignment: canonical, from: loser.ProjectID, actor: db.ProjectAliasReconciliationActor, superseded: &loser,
		})
	}
	if winner.SubjectID == "" {
		return winner
	}
	if winner.SubjectID != canonical.SubjectID {
		delete(b.assignments, [2]string{winner.SubjectKind, string(winner.SubjectID)})
		b.assignments[[2]string{canonical.SubjectKind, string(canonical.SubjectID)}] = canonical
	}
	return canonical
}

func (b *ProjectBook) recordLocked(subject db.ProjectSubject, a assistantwire.ProjectAssignment, from assistantwire.ProjectID, actor string) assistantwire.ProjectAssignment {
	a = subject.Bind(a)
	if b.assignments == nil {
		b.assignments = make(map[[2]string]assistantwire.ProjectAssignment)
	}
	b.assignments[[2]string{a.SubjectKind, string(a.SubjectID)}] = a
	b.events = append(b.events, projectEvent{assignment: a, from: from, actor: actor})
	return a
}

type stagedGraphNode struct {
	node      proto.SessionTreeNode
	parentKey sessiontree.NodeKey
	isRoot    bool
}

type stagedGraphFiling struct {
	key        sessiontree.NodeKey
	parentKey  sessiontree.NodeKey
	assignment assistantwire.ProjectAssignment
	createNode *proto.SessionTreeNode
}

func (b *ProjectBook) ImportProjects(ctx context.Context, marker string, plan db.ProjectImportPlan, filings func([]assistantwire.ProjectRecord) []db.ProjectFiling, removals ...[]db.ProjectRemoval) error {
	g := b.nodeGraph()
	rootKey, nodes, err := b.ensureGraphRoot(ctx, g)
	if err != nil {
		return err
	}

	b.mu.Lock()
	storedRemovals := maps.Clone(b.removals)
	cutoff := b.importedAt[marker]
	_, removalsDone := b.imports[marker+".removals"]
	if len(removals) > 0 && !removalsDone {
		if storedRemovals == nil {
			storedRemovals = make(map[string]time.Time)
		}
		for _, removal := range removals[0] {
			if cutoff.IsZero() || !removal.At.After(cutoff) {
				storedRemovals[removal.SessionKey] = removal.At
			}
		}
	}
	if _, done := b.imports[marker]; done {
		b.removals = storedRemovals
		if len(removals) > 0 && !removalsDone {
			b.imports[marker+".removals"] = nil
		}
		b.mu.Unlock()
		return nil
	}
	projects, failures := plan(slices.Collect(maps.Keys(b.projects)))
	stagedNodes := maps.Clone(nodes)
	staged := ProjectBook{
		root:        rootKey,
		projects:    maps.Clone(b.projects),
		assignments: maps.Clone(b.assignments),
		removals:    storedRemovals,
	}
	var createdNodes []stagedGraphNode
	var stagedFilings []stagedGraphFiling
	var unfileKeys []sessiontree.NodeKey

	inserted := make([]assistantwire.ProjectRecord, 0, len(projects))
	bound := make(map[wireids.ConversationID]bool, len(staged.projects))
	for _, p := range staged.projects {
		bound[p.MasterDirectionID] = true
	}
	for _, p := range projects {
		legacyMaster := p.MasterDirectionID
		if bound[legacyMaster] {
			p.MasterDirectionID = ""
		}
		saved, node, parentKey, err := staged.planCreateLocked(p, rootKey, stagedNodes)
		if err != nil {
			b.mu.Unlock()
			return err
		}
		createdNodes = append(createdNodes, stagedGraphNode{node: node, parentKey: parentKey})
		bound[saved.MasterDirectionID] = true
		saved.MasterDirectionID = legacyMaster
		inserted = append(inserted, saved)
	}
	for _, filing := range filings(inserted) {
		subject, a := filing.Subject(), filing.Assignment()
		if err := db.ValidateProjectImportAssignment(a); err != nil {
			b.mu.Unlock()
			return err
		}
		subject, err := resolveGraphFilingSubject(stagedNodes, subject)
		if err != nil {
			b.mu.Unlock()
			return err
		}
		winner, losers := staged.projectSubjectRows(subject)
		staged.reconcileProjectSubjectLocked(subject, winner, losers)
		unfileKeys = append(unfileKeys, collectLoserUnfileKeys(losers, winner.NodeKey)...)
		if winner.SubjectID != "" {
			continue
		}
		if _, exists := staged.projects[a.ProjectID]; a.ProjectID != "" && !exists {
			b.mu.Unlock()
			return db.ErrProjectNotFound
		}
		key, parentKey, createdNode, err := stageAttachSubject(stagedNodes, &staged, subject, a, rootKey)
		if err != nil {
			kind, _ := subject.Canonical()
			if kind != "session" || !errors.Is(err, sessiontree.ErrMaxDepthExceeded) && !errors.Is(err, db.ErrProjectSubject) {
				b.mu.Unlock()
				return err
			}
			a.PendingMove = true
			nodeKey := subject.SessionNode()
			if n, ok := stagedNodes[nodeKey]; ok && !sessiontree.IsProjectSessionID(n.SessionID) && nodeKey != staged.root {
				key = string(n.EntityRef())
			}
		} else if kind, _ := subject.Canonical(); kind == "session" {
			stagedFilings = append(stagedFilings, stagedGraphFiling{
				key:        subject.SessionNode(),
				parentKey:  parentKey,
				assignment: a,
				createNode: createdNode,
			})
		}
		a.NodeKey = key
		staged.recordLocked(subject, a, "", "import")
	}
	b.projects, b.assignments, b.removals = staged.projects, staged.assignments, staged.removals
	b.rules = db.AppendImportedProjectRules(db.CloneProjectRuleset(b.rules), inserted)
	b.events = append(b.events, staged.events...)
	if b.imports == nil {
		b.imports = make(map[string]map[string]string)
		b.importedAt = make(map[string]time.Time)
	}
	b.imports[marker] = maps.Clone(failures)
	b.importedAt[marker] = time.Now().UTC()
	if len(removals) > 0 {
		b.imports[marker+".removals"] = nil
	}
	b.mu.Unlock()

	fctx := withOwnerFiling(ctx)
	for _, cn := range createdNodes {
		if err := commitProjectNode(fctx, g, cn.node, cn.parentKey); err != nil {
			return err
		}
	}
	b.unfileAliasesInGraph(ctx, g, unfileKeys, rootKey)
	for _, sf := range stagedFilings {
		if sf.createNode != nil {
			if _, err := g.UpsertNode(fctx, nodegraph.GraphNodeFromSessionTreeNode(*sf.createNode, false)); err != nil {
				return err
			}
		}
		if _, err := reparentGraphSubtree(fctx, g, sf.key, sf.parentKey, rootKey, nodegraphwire.SourceImport); err != nil {
			return err
		}
		if err := putGraphBelongsTo(fctx, g, sf.key, sf.parentKey, sf.assignment); err != nil {
			return err
		}
	}
	return nil
}

func stageAttachSubject(nodes map[sessiontree.NodeKey]proto.SessionTreeNode, b *ProjectBook, subject db.ProjectSubject, a assistantwire.ProjectAssignment, rootKey sessiontree.NodeKey) (string, sessiontree.NodeKey, *proto.SessionTreeNode, error) {
	var target assistantwire.ProjectID
	if a.State == "assigned" {
		target = a.ProjectID
	}
	parentKey := b.projectParentWithRootLocked(target, rootKey)
	kind, _ := subject.Canonical()
	if kind != "session" {
		return string(proto.SessionEntityRef(parentKey.MachineID, parentKey.SessionID)), parentKey, nil, nil
	}
	key := subject.SessionNode()
	if !db.ValidFilingNodeKey(key) {
		return "", sessiontree.NodeKey{}, nil, db.ErrProjectSubject
	}
	var created *proto.SessionTreeNode
	n, exists := nodes[key]
	if !exists {
		pol := sessiontree.DefaultRootPolicy()
		pol.AllowWrite = false
		node, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{
			MachineID: key.MachineID, SessionID: key.SessionID, Policy: &pol,
		}, time.Now())
		node.Observed = true
		node.State = proto.SessionTreeStateArchived
		node.Hibernated = true
		n = node
		nodes[key] = n
		cp := n
		created = &cp
	}
	if a.State == "assigned" || a.State == "held_out" {
		if key == rootKey || n.Kind == proto.SessionTreeKindProject && n.Depth != 0 {
			if !exists {
				delete(nodes, key)
			}
			return "", sessiontree.NodeKey{}, nil, db.ErrProjectSubject
		}
		p, ok := nodes[parentKey]
		if !ok {
			if !exists {
				delete(nodes, key)
			}
			return "", sessiontree.NodeKey{}, nil, sessiontree.ErrParentNotFound
		}
		var byRoot []proto.SessionTreeNode
		for _, cur := range nodes {
			if cur.RootMachineID == n.RootMachineID && cur.RootSessionID == n.RootSessionID {
				byRoot = append(byRoot, cur)
			}
		}
		updated, err := sessiontree.ReparentSubtree(byRoot, key, &p, time.Now())
		if err != nil {
			if !exists {
				delete(nodes, key)
			}
			return "", sessiontree.NodeKey{}, nil, err
		}
		for _, u := range updated {
			nodes[sessiontree.KeyOf(u)] = u
		}
	}
	return string(n.EntityRef()), parentKey, created, nil
}

func (b *ProjectBook) SessionProjectAssignments(ctx context.Context, ids []string) (map[string]assistantwire.ProjectAssignment, map[string]time.Time, error) {
	g := b.nodeGraph()
	nodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return nil, nil, err
	}
	return b.sessionProjectAssignments(ids, nodes)
}

func (b *ProjectBook) sessionProjectAssignments(ids []string, nodes map[sessiontree.NodeKey]proto.SessionTreeNode) (map[string]assistantwire.ProjectAssignment, map[string]time.Time, error) {
	resolved := make(map[string]db.ProjectSubject, len(ids))
	for _, id := range ids {
		subject, err := db.ResolveProjectSubject("session", id, nil)
		if err != nil {
			continue
		}
		subject, err = resolveGraphFilingSubject(nodes, subject)
		if err != nil {
			return nil, nil, err
		}
		resolved[id] = subject
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	assignments := make(map[string]assistantwire.ProjectAssignment)
	removals := make(map[string]time.Time)
	for _, id := range ids {
		subject, ok := resolved[id]
		if !ok {
			continue
		}
		if a, ok := b.assignments[[2]string{"session", id}]; ok {
			assignments[id] = a
		} else if winner, _ := b.projectSubjectRows(subject); winner.SubjectID != "" {
			assignments[id] = winner
		}
		for _, key := range subject.StorageIDs() {
			if at := b.removals[key]; at.After(removals[id]) {
				removals[id] = at
			}
		}
	}
	return assignments, removals, nil
}

func (b *ProjectBook) TodoProjectAssignments(_ context.Context, ids []string) (map[string]assistantwire.ProjectAssignment, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	assignments := make(map[string]assistantwire.ProjectAssignment)
	for _, id := range ids {
		if a, ok := b.assignments[[2]string{"todo", id}]; ok {
			assignments[id] = a
		}
	}
	return assignments, nil
}
