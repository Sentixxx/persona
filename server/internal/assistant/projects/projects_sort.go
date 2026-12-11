package projects

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"hash/maphash"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/project"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

const projectSortBatch = 64
const projectSortRequeueEvery = 10 * time.Minute

type projectSortKey struct{ kind, id string }

type projectSortBook struct {
	mu             sync.Mutex
	pass           sync.Mutex
	running        bool
	todos          bool
	rescan         bool
	pending        map[projectSortKey]proto.Session
	discovery      map[projectSortKey]proto.Session
	sessionLists   map[string]projectSortSessionList // latest list per resolved machine
	requeueStarted bool
	todoText       map[string][2]string // owned by the sorter
	// firstMessages keeps found first user messages across passes for a short while.
	firstMessages firstMessageMemo
}

// projectSortSessionList is a machine's latest pushed rows and the signature each was last queued with.
type projectSortSessionList struct {
	rows       map[projectSortKey]proto.Session
	signatures map[projectSortKey]uint64
	pushedAt   time.Time
}

// projectSortListIdle is how long a machine's kept rows are replayed without a new push. Sorting used to run only on
// pushes, so a machine that stays silent this long (removed, or idle) is left alone, as it was before.
const projectSortListIdle = time.Hour

var projectSortNow = time.Now

var projectSortSeed = maphash.MakeSeed()

// projectSessionSignature hashes the whole row except fields that change on most pushes without bearing on filing
// (status, activity, context use, last text, live work). Anything not cleared here requeues the row when it changes,
// so a field missed here only costs a redundant sort, never a skipped one.
func projectSessionSignature(row proto.Session) uint64 {
	row.Status, row.State, row.StateSince, row.SeenAt, row.UpdatedAt = "", "", time.Time{}, time.Time{}, time.Time{}
	row.Activity, row.ActivityAt, row.LastText, row.Asks, row.AsksRead, row.Rev = "", nil, "", "", false, 0
	row.ContextTokens, row.ContextWindow, row.PendingInteractions, row.Suggestion, row.SuggestionRisky = 0, 0, 0, "", false
	row.Work, row.Background, row.BackgroundWorking, row.BackgroundWaiting, row.BackgroundStalledSince = nil, nil, false, false, 0
	row.Subagents, row.Workflows, row.Loop, row.Goal, row.Plan, row.Ports = nil, nil, nil, nil, nil, nil
	row.Queued, row.QueuedRelayed, row.Undelivered, row.WokeByTask, row.Starting, row.Quiet = nil, 0, nil, false, false, false
	row.ToolLoop, row.Compaction = nil, nil
	raw, err := json.Marshal(row)
	if err != nil {
		return 0 // never equal to a real hash in practice; the row is simply queued
	}
	return maphash.Bytes(projectSortSeed, raw)
}

const (
	// firstMessageMemoTTL bounds how long a remembered first message is used. A rewind to the first turn can
	// replace it under the same session; a stored history's token changing drops it at once, and for a session
	// read from its node this bounds how long the old text can be used.
	firstMessageMemoTTL = 2 * time.Minute
	// firstMessageMemoLimit bounds the memo (entries are clipped to 300 runes); reaching it starts over.
	firstMessageMemoLimit = 8192
)

var firstMessageNow = time.Now

type firstMessageMemo struct {
	mu   sync.Mutex
	byID map[string]firstMessageEntry
}

type firstMessageEntry struct {
	first   string
	history string // the stored history token the message was read under ("" when none)
	at      time.Time
}

func (m *firstMessageMemo) get(id, history string, now time.Time) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.byID[id]
	if !ok || e.history != history || now.Sub(e.at) >= firstMessageMemoTTL || now.Before(e.at) {
		return "", false
	}
	return e.first, true
}

func (m *firstMessageMemo) put(id, history, first string, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if first == "" {
		delete(m.byID, id)
		return
	}
	if m.byID == nil || len(m.byID) >= firstMessageMemoLimit {
		m.byID = make(map[string]firstMessageEntry)
	}
	m.byID[id] = firstMessageEntry{first: first, history: history, at: now}
}

func (c *Component) queueProjectSessions(d assistantwire.DeviceSessions) {
	rows := make(map[projectSortKey]proto.Session, len(d.Sessions))
	machine, _ := c.host.ResolvePhysicalMachine(d.MachineID)
	for _, session := range d.Sessions {
		if session.SessionID != "" && !session.IsDeleted() {
			session.MachineID = machine
			rows[projectSortKey{"session", runtimeListID(machine, session.SessionID)}] = session
		}
	}
	b := &c.sorting
	b.mu.Lock()
	defer b.mu.Unlock()
	c.startProjectRequeueLocked()
	previous := b.sessionLists[machine]
	// A full list replaces the last one: rows it no longer has are not sorted or registered from an older queueing.
	for key := range previous.rows {
		if _, still := rows[key]; !still {
			delete(b.pending, key)
			delete(b.discovery, key)
		}
	}
	if len(rows) == 0 {
		delete(b.sessionLists, machine)
		return
	}
	next := projectSortSessionList{rows: rows, signatures: make(map[projectSortKey]uint64, len(rows)), pushedAt: projectSortNow()}
	for key, row := range rows {
		sig := projectSessionSignature(row)
		next.signatures[key] = sig
		old, seen := previous.signatures[key]
		// Refresh rows already waiting so they are ordered by their latest activity.
		if _, waiting := b.pending[key]; !seen || sig != old || waiting {
			if b.pending == nil {
				b.pending = make(map[projectSortKey]proto.Session)
			}
			b.pending[key] = row
		}
	}
	if b.sessionLists == nil {
		b.sessionLists = make(map[string]projectSortSessionList)
	}
	b.sessionLists[machine] = next
	// Discovery retries registration and checks for new parent links even when the row is unchanged. It gets its
	// own map: rows is kept as the machine's snapshot for the requeue timer.
	if b.discovery == nil {
		b.discovery = make(map[projectSortKey]proto.Session, len(rows))
	}
	maps.Copy(b.discovery, rows)
	c.startProjectSorterLocked()
}

// startProjectRequeueLocked starts, once, the timer that queues every machine's latest rows each
// projectSortRequeueEvery. Unchanged rows are otherwise not sorted again, and a machine whose list does not change
// sends no pushes at all: the timer retries model sorting after a budget refill, per-subject failures, and evidence
// that comes from outside the row (a checkout's Git origin, eligibility read from the live inventory).
func (c *Component) startProjectRequeueLocked() {
	b := &c.sorting
	if b.requeueStarted {
		return
	}
	b.requeueStarted = true
	ctx := c.host.RunCtx()
	go func() {
		t := time.NewTicker(projectSortRequeueEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				c.requeueProjectSessions()
			}
		}
	}()
}

// requeueProjectSessions queues every remembered row for sorting and discovery (a push would have given both), and
// drops lists of machines silent for projectSortListIdle or kept under a machine ID that now resolves to another
// (an absorbed alias, whose rows the canonical machine's pushes carry).
func (c *Component) requeueProjectSessions() {
	now := projectSortNow()
	b := &c.sorting
	b.mu.Lock()
	defer b.mu.Unlock()
	for machine, list := range b.sessionLists {
		if canonical, _ := c.host.ResolvePhysicalMachine(machine); canonical != machine || now.Sub(list.pushedAt) >= projectSortListIdle {
			for key := range list.rows {
				delete(b.pending, key)
				delete(b.discovery, key)
			}
			delete(b.sessionLists, machine)
			continue
		}
		if b.pending == nil {
			b.pending = make(map[projectSortKey]proto.Session)
		}
		if b.discovery == nil {
			b.discovery = make(map[projectSortKey]proto.Session)
		}
		maps.Copy(b.pending, list.rows)
		maps.Copy(b.discovery, list.rows)
	}
	if len(b.pending) > 0 {
		c.startProjectSorterLocked()
	}
}

// forgetProjectSignatures makes the next push queue keys whose batch failed, so their evidence is recorded again.
func (c *Component) forgetProjectSignatures(keys map[projectSortKey]proto.Session) {
	b := &c.sorting
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, list := range b.sessionLists {
		for key := range keys {
			delete(list.signatures, key)
		}
	}
}

func (c *Component) queueProjectTodo(id string) {
	c.queueProjectSort(map[projectSortKey]proto.Session{{"todo", id}: {}}, false, false)
}

func (c *Component) queueProjectSort(items map[projectSortKey]proto.Session, todos, rescan bool) {
	if len(items) == 0 && !todos && !rescan {
		return
	}
	b := &c.sorting
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending == nil {
		b.pending = items
	} else {
		for key, session := range items {
			if session.SessionID != "" || b.pending[key].SessionID == "" {
				b.pending[key] = session
			}
		}
	}
	for key, row := range items {
		if row.SessionID != "" {
			if b.discovery == nil {
				b.discovery = make(map[projectSortKey]proto.Session)
			}
			b.discovery[key] = row
		}
	}
	b.todos, b.rescan = b.todos || todos, b.rescan || rescan
	c.startProjectSorterLocked()
}

func (c *Component) startProjectSorterLocked() {
	if !c.sorting.running {
		c.sorting.running = true
		go c.runProjectSorter()
	}
}

func (c *Component) runProjectSorter() {
	b := &c.sorting
	for {
		b.mu.Lock()
		pending, discovery, todos, rescan := b.pending, b.discovery, b.todos, b.rescan
		b.pending, b.discovery, b.todos, b.rescan = nil, nil, false, false
		if len(pending) == 0 && len(discovery) == 0 && !todos && !rescan {
			b.running = false
			b.mu.Unlock()
			return
		}
		b.mu.Unlock()
		ctx := db.Background(c.host.RunCtx())
		if err := c.runProjectSortBatch(ctx, pending, discovery, todos, rescan); err != nil && ctx.Err() == nil {
			if !errors.Is(err, db.ErrProjectConflict) {
				c.forgetProjectSignatures(pending)
			}
			if errors.Is(err, db.ErrProjectConflict) {
				c.queueProjectSort(nil, false, true)
			} else {
				c.host.Logf("sort projects: %v", err)
			}
		}
	}
}

func (c *Component) runProjectSortBatch(ctx context.Context, pending, discovery map[projectSortKey]proto.Session, todos, rescan bool) error {
	c.sorting.pass.Lock()
	defer c.sorting.pass.Unlock()
	if len(discovery) > 0 {
		c.host.Graph().Emit(ctx, nodegraphwire.Event{
			Kind:    nodegraphwire.ObservedDiscoveryRequested,
			Payload: nodegraph.MarshalSessionRowsPayload(slices.Collect(maps.Values(discovery))),
		})
	}
	if len(pending) == 0 && !todos && !rescan {
		return nil
	}
	return c.sortProjectBatch(ctx, pending, todos, rescan)
}

func (c *Component) sortProjectBatch(ctx context.Context, pending map[projectSortKey]proto.Session, todos, rescan bool) error {
	store := c.projectStore()
	for keys := range slices.Chunk(slices.Collect(maps.Keys(pending)), projectSortBatch) {
		if err := c.recordProjectSessions(ctx, store, pending, keys); err != nil {
			return err
		}
	}
	p, err := c.projectRulePass(ctx, store)
	if err != nil || len(p.projects) == 0 {
		return err
	}
	p.configureModel(ctx)
	if p.model != nil {
		p.model.batchSessions = true
	}
	if pending == nil {
		pending = make(map[projectSortKey]proto.Session)
	}
	if todos && c.host.TodosLoaded() {
		c.queueChangedProjectTodos(pending)
	}
	defer func() {
		if p.changed {
			c.broadcastTreeChanged(ctx)
		}
	}()
	sort := func(key projectSortKey) error {
		subject, err := c.projectSubject(key.kind, key.id)
		if err == nil {
			root, rootErr := p.isRoot(ctx, subject)
			if rootErr != nil || !root {
				return rootErr
			}
			var record *projectAttributeRecord
			record, err = p.projectAttributes(ctx, subject)
			if err == nil && record != nil {
				err = p.sort(ctx, *record)
			}
		}
		if errors.Is(err, db.ErrProjectConflict) || ctx.Err() != nil {
			return err
		}
		if err != nil {
			c.host.Logf("sort project subject (%s): %v", key.kind, err)
		}
		return nil
	}
	if !rescan {
		for _, key := range orderedPendingProjectKeys(pending) {
			if err := sort(key); err != nil {
				return err
			}
		}
		return p.flushModelBatches(ctx)
	}
	if err := c.walkProjectSubjects(ctx, store, sort); err != nil {
		return err
	}
	return p.flushModelBatches(ctx)
}

func sessionSortActivityTime(sess proto.Session) time.Time {
	t := sess.UpdatedAt
	if sess.ActivityAt != nil && sess.ActivityAt.After(t) {
		t = *sess.ActivityAt
	}
	return t
}

func orderedPendingProjectKeys(pending map[projectSortKey]proto.Session) []projectSortKey {
	keys := slices.Collect(maps.Keys(pending))
	slices.SortFunc(keys, func(a, b projectSortKey) int {
		at := sessionSortActivityTime(pending[a])
		bt := sessionSortActivityTime(pending[b])
		if !at.Equal(bt) {
			if at.After(bt) {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(a.kind, b.kind); c != 0 {
			return c
		}
		return cmp.Compare(a.id, b.id)
	})
	return keys
}

func (c *Component) walkProjectSubjects(ctx context.Context, store ProjectStore, visit func(projectSortKey) error) error {
	seen := make(map[projectSortKey]bool)
	once := func(key projectSortKey) error {
		if seen[key] {
			return nil
		}
		seen[key] = true
		return visit(key)
	}
	for _, kind := range []string{"session", "todo", "inbox_item"} {
		for _, id := range slices.Sorted(slices.Values(c.memoryProjectSubjects(store, kind))) {
			if err := once(projectSortKey{kind, id}); err != nil {
				return err
			}
		}
		for after := ""; ctx.Err() == nil; {
			ids, err := store.ProjectSubjectIDs(ctx, kind, after, projectSortBatch)
			if err != nil {
				return err
			}
			for _, id := range ids {
				if err := once(projectSortKey{kind, id}); err != nil {
					return err
				}
			}
			if len(ids) < projectSortBatch {
				break
			}
			after = ids[len(ids)-1]
		}
	}
	if tree, ok := store.(interface {
		ProjectTreeSubjects(context.Context, [2]string, int) ([][2]string, error)
	}); ok {
		for after := [2]string{}; ctx.Err() == nil; {
			keys, err := tree.ProjectTreeSubjects(ctx, after, projectSortBatch)
			if err != nil {
				return err
			}
			for _, key := range keys {
				if err := once(projectSortKey{"session", db.ProjectSessionKey(key[0], key[1])}); err != nil {
					return err
				}
			}
			if len(keys) < projectSortBatch {
				break
			}
			after = keys[len(keys)-1]
		}
	}
	return ctx.Err()
}

func (c *Component) memoryProjectSubjects(store ProjectStore, kind string) []string {
	if _, memory := store.(*ProjectBook); !memory {
		return nil
	}
	var ids []string
	switch kind {
	case "session":
		if nodes, err := listGraphTreeNodes(context.Background(), c.host.Graph()); err == nil {
			for _, node := range nodes {
				ids = append(ids, runtimeListID(node.MachineID, node.SessionID))
			}
		}
	case "todo":
		ids = slices.Collect(maps.Keys(c.host.MemoryTodoTexts()))
	case "inbox_item":
		ids = c.host.ProjectInboxIDs()
	}
	return ids
}

func (c *Component) queueChangedProjectTodos(pending map[projectSortKey]proto.Session) {
	next := make(map[string][2]string)
	for id, text := range c.host.MemoryTodoTexts() {
		if isAskTodo(id) {
			continue
		}
		next[id] = text
		if old, found := c.sorting.todoText[id]; !found || old != text {
			pending[projectSortKey{"todo", id}] = proto.Session{}
		}
	}
	c.sorting.todoText = next
}

type projectSortPass struct {
	service    *Component
	store      ProjectStore
	snapshot   graphSessionSnapshot
	set        assistantwire.ProjectRuleset
	projects   []assistantwire.ProjectRecord
	homes      map[string][2]string
	hasFolders bool
	root       sessiontree.NodeKey
	compiled   project.Ruleset
	changed    bool
	movesOnly  bool
	nodes      map[sessiontree.NodeKey]proto.SessionTreeNode
	trees      map[sessiontree.NodeKey][]proto.SessionTreeNode
	model      *projectModelPass
}

func (p *projectSortPass) projectSessionNode(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	return p.service.resolveGraphSessionNodeWithLookup(ctx, machine, session, func(key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
		return p.snapshot.lookup(ctx, key, byHandle)
	})
}

func (p *projectSortPass) projectAttributes(ctx context.Context, subject db.ProjectSubject) (*projectAttributeRecord, error) {
	return p.service.projectAttributesWithLookup(ctx, p.store, subject, p.projectSessionNode)
}

// projectAttributeRecord is the evidence loaded from the subject's own saved record.
// Its zero value has no subject or evidence and cannot enter a filing decision.
// When complete is false (such as a session with only a saved conversation summary and
// no saved session attributes or tree node), the summary is keyword evidence only and
// cannot replace an existing filing.
type projectAttributeRecord struct {
	subject  db.ProjectSubject
	attrs    assistantwire.ProjectRuleAttributes
	complete bool
	sender   string
	preview  string
}

func (r projectAttributeRecord) hasEvidence() bool {
	return r.complete || r.attrs.Summary != ""
}

func (r projectAttributeRecord) canEvaluate(existing assistantwire.ProjectAssignment) bool {
	return r.hasEvidence() && (r.complete || existing.SubjectID == "")
}

func (r projectAttributeRecord) evaluableAttributes() assistantwire.ProjectRuleAttributes {
	if r.complete {
		return r.attrs
	}
	return assistantwire.ProjectRuleAttributes{Kind: r.attrs.Kind, Summary: r.attrs.Summary}
}

func (p *projectSortPass) sort(ctx context.Context, record projectAttributeRecord) error {
	_, err := p.sortSubject(ctx, record, false)
	return err
}

func (p *projectSortPass) sortSubject(ctx context.Context, record projectAttributeRecord, dryRun bool) (*assistantwire.ProjectSortMove, error) {
	subject := record.subject
	kind, id := subject.Canonical()
	if id == "" || record.attrs.Kind != kind || !record.hasEvidence() {
		return nil, db.ErrProjectSubject
	}
	old, err := p.projectAssignmentOrEmpty(ctx, subject)
	if err != nil || old.Locked || old.State == "held_out" || !record.canEvaluate(old) {
		return nil, err
	}
	result, err := p.evaluate(ctx, record.evaluableAttributes(), false)
	if err != nil {
		return nil, err
	}
	if result.MatchedRule != nil {
		return p.apply(ctx, record, old, projectadapt.ProposeRuleFiling(result), false, dryRun, result.MatchedRule)
	}
	staleModel := old.Source == "model" && old.ProjectID != "" && p.activeModelProject(old.ProjectID) == nil
	previousRule := old.SubjectID != "" && old.Source != "model" &&
		(old.ProjectID != "" || old.State != "unassigned" || old.Source != "rule" || old.Reason != "" || len(old.Candidates) != 0)
	var move *assistantwire.ProjectSortMove
	if staleModel || previousRule {
		move, err = p.apply(ctx, record, old, projectadapt.ProposeRuleFiling(result), false, dryRun, nil)
		if err != nil || dryRun {
			return move, err
		}
		old, err = p.projectAssignmentOrEmpty(ctx, subject)
		if err != nil {
			return nil, err
		}
	}
	if !dryRun && p.model != nil && modelMayReplace(old) {
		return move, p.queueModel(ctx, record, old)
	}
	return move, nil
}

// apply files the subject under proposed and reports the move it makes (or, in a dry run, would make).
// rule is the rule that matched, nil for a no-match filing; a model filing (model) never reports a move.
func (p *projectSortPass) apply(ctx context.Context, record projectAttributeRecord, old, proposed assistantwire.ProjectAssignment,
	model, dryRun bool, rule *assistantwire.ProjectRule) (*assistantwire.ProjectSortMove, error) {
	subject := record.subject
	kind, id := subject.Canonical()
	proposed.UpdatedAt = time.Now().UTC()
	filing := subject.Filing(proposed).AtRulesetRevision(p.set.Revision)
	for _, project := range p.projects {
		if project.ID == proposed.ProjectID {
			filing = filing.AtProjectRevision(project.Revision)
			break
		}
	}
	var current *assistantwire.ProjectAssignment
	if old.SubjectID != "" {
		current = &old
	}
	apply := projectadapt.ApplySort
	if model {
		filing = filing.AtProjectCatalogRevision(p.model.catalog).RespectProjectHoldOut()
		apply = func(existing *assistantwire.ProjectAssignment, next assistantwire.ProjectAssignment) (assistantwire.ProjectAssignmentChange, error) {
			if existing != nil && (!modelMayReplace(*existing) || !sameProjectDecision(*existing, old)) ||
				existing == nil && old.SubjectID != "" {
				return assistantwire.ProjectAssignmentChange{}, nil
			}
			return projectadapt.Apply(existing, next)
		}
	} else if !record.complete {
		apply = func(existing *assistantwire.ProjectAssignment, next assistantwire.ProjectAssignment) (assistantwire.ProjectAssignmentChange, error) {
			if existing != nil {
				return assistantwire.ProjectAssignmentChange{}, nil
			}
			return projectadapt.ApplySort(nil, next)
		}
	}
	proposal := filing.Assignment()
	if current != nil {
		proposal.SubjectID = current.SubjectID
	}
	preview, err := apply(current, proposal)
	if err != nil || !preview.Changed {
		return nil, err
	}
	var from assistantwire.ProjectID
	if old.State == "assigned" {
		from = old.ProjectID
	}
	if p.movesOnly && from == proposed.ProjectID {
		return nil, nil
	}
	if kind == "session" && (p.movesOnly || !dryRun) {
		ok, err := p.canFileSession(ctx, subject, proposed.ProjectID, dryRun)
		if err != nil || !ok {
			return nil, err
		}
		if model && !dryRun {
			if ok, err := p.modelEligible(ctx, record, old); err != nil || !ok {
				return nil, err
			}
		}
	}
	if !dryRun {
		change, err := p.store.AssignProject(ctx, filing, "sorter", apply)
		// Filing can create nodes or reparent existing ones, including when reconciling aliases.
		p.snapshot.invalidate()
		if err != nil || !change.Changed {
			return nil, err
		}
		if kind == "session" {
			p.service.syncProjectFiling(ctx, change.Assignment)
		}
		p.changed = p.changed || kind == "session" || kind == "todo" || model
	}
	if model || from == proposed.ProjectID {
		return nil, nil
	}
	move := &assistantwire.ProjectSortMove{SubjectKind: kind, SubjectID: id, Title: record.attrs.Title,
		From: from, To: proposed.ProjectID, Reason: "no_match"}
	if rule != nil {
		move.RuleID, move.Reason = rule.ID, "matched_rule"
	}
	return move, nil
}

func (p *projectSortPass) evaluate(ctx context.Context, attrs assistantwire.ProjectRuleAttributes, locked bool) (assistantwire.ProjectRuleTestResult, error) {
	if attrs.Machine != "" {
		attrs.Machine, _ = p.service.host.ResolvePhysicalMachine(attrs.Machine)
	}
	homes := p.homes[attrs.Machine]
	if !locked && p.hasFolders && attrs.Folder != "" && attrs.Machine != "" {
		if _, found := p.homes[attrs.Machine]; !found {
			homes[0], homes[1] = p.service.resolveMachineHomes(ctx, attrs.Machine, "", "")
			p.homes[attrs.Machine] = homes
		}
	}
	return projectadapt.EvaluateCompiledProjectRules(p.compiled, p.set.Rules, attrs, homes[0], homes[1], locked)
}

func (c *Component) projectRulePass(ctx context.Context, store ProjectStore) (projectSortPass, error) {
	set, err := store.ProjectRules(ctx)
	if err != nil {
		return projectSortPass{}, err
	}
	for i := range set.Rules {
		for j := range set.Rules[i].Conditions.Folders {
			folder := &set.Rules[i].Conditions.Folders[j]
			if folder.MachineID != "*" {
				machine, _ := c.host.ResolvePhysicalMachine(string(folder.MachineID))
				folder.MachineID = wireids.MachineID(machine)
			}
		}
	}
	projects, err := store.ListProjects(ctx)
	if err != nil {
		return projectSortPass{}, err
	}
	compiled, err := projectadapt.CompileProjectRules(set.Rules, projects)
	hasFolders := slices.ContainsFunc(set.Rules, func(r assistantwire.ProjectRule) bool {
		return r.Enabled && len(r.Conditions.Folders) != 0
	})
	if err != nil {
		return projectSortPass{}, err
	}
	root, err := store.ProjectTreeRoot(ctx)
	return projectSortPass{service: c, store: store, snapshot: graphSessionSnapshot{graph: c.host.Graph()},
		set: set, projects: projects, homes: make(map[string][2]string),
		hasFolders: hasFolders, root: root, compiled: compiled}, err
}

func projectAssignmentOrEmpty(ctx context.Context, store ProjectStore, subject db.ProjectSubject) (assistantwire.ProjectAssignment, error) {
	a, err := store.GetProjectAssignment(ctx, subject)
	if errors.Is(err, db.ErrProjectNotFound) {
		err = nil
	}
	return a, err
}

func (p *projectSortPass) projectAssignmentOrEmpty(ctx context.Context, subject db.ProjectSubject) (assistantwire.ProjectAssignment, error) {
	a, graphChanged, err := p.store.GetProjectAssignmentWithGraphChange(ctx, subject)
	if graphChanged {
		p.snapshot.invalidate()
	}
	if errors.Is(err, db.ErrProjectNotFound) {
		err = nil
	}
	return a, err
}

func (c *Component) recordProjectSessions(ctx context.Context, store ProjectStore, pending map[projectSortKey]proto.Session, keys []projectSortKey) error {
	attrs := make(map[string]assistantwire.ProjectRuleAttributes)
	remotes := make(map[[2]string]string)
	for _, k := range keys {
		live := pending[k]
		if k.kind != "session" || live.SessionID == "" {
			continue
		}
		a := assistantwire.ProjectRuleAttributes{Kind: k.kind, Machine: live.MachineID, Folder: cmp.Or(live.Cwd, live.WorkspaceCwd),
			Title: live.Title, Branch: live.Branch}
		if live.RepoRoot != "" {
			a.Repos = append(a.Repos, live.RepoRoot)
			key := [2]string{live.MachineID, live.RepoRoot}
			remote, found := remotes[key]
			if !found {
				var err error
				remote, err = c.projectCheckoutRemote(ctx, store, live.MachineID, live.RepoRoot, k.id)
				if err != nil {
					return err
				}
				remotes[key] = remote
			}
			if remote != "" {
				a.Repos = append(a.Repos, remote)
			}
		}
		attrs[k.id] = a
	}
	return store.RecordProjectSessions(ctx, attrs)
}

func (c *Component) projectCheckoutRemote(ctx context.Context, store ProjectStore, machine, checkout, subjectID string) (string, error) {
	if c.host.HasHub() {
		var identity proto.RepositoryIdentity
		lookup, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := c.host.Call(lookup, machine, "git.status", map[string]any{"cwd": checkout, "identity_only": true}, &identity)
		cancel()
		if err == nil {
			if canonical := repositorywire.CanonicalGitOrigin(identity.Origin); canonical != "" {
				return canonical, store.RecordProjectCheckoutRemote(ctx, machine, checkout, canonical)
			}
			if identity.OriginAbsent && identity.Origin == "" {
				return "", store.RecordProjectCheckoutRemote(ctx, machine, checkout, "")
			}
		}
	}
	remote, err := store.ProjectCheckoutRemote(ctx, machine, checkout)
	if remote != nil {
		return *remote, err
	}
	if err != nil {
		return "", err
	}
	// Earlier session records may contain a remote from before the checkout cache existed.
	subject, err := c.projectSubject("session", subjectID)
	if err != nil {
		return "", err
	}
	previous, err := store.ProjectSessionAttributes(ctx, append([]string{subjectID}, subject.StorageIDs()...))
	if err != nil || len(previous.Repos) < 2 || previous.Repos[0] != checkout {
		return "", err
	}
	cached := previous.Repos[1]
	if canonical := repositorywire.CanonicalGitOrigin(cached); canonical != "" {
		cached = canonical
	}
	return cached, store.RecordProjectCheckoutRemote(ctx, machine, checkout, cached)
}

func (c *Component) projectAttributes(ctx context.Context, store ProjectStore, subject db.ProjectSubject) (*projectAttributeRecord, error) {
	return c.projectAttributesWithLookup(ctx, store, subject, c.projectSessionNode)
}

func (c *Component) projectAttributesWithLookup(ctx context.Context, store ProjectStore, subject db.ProjectSubject,
	lookup func(context.Context, string, string) (*proto.SessionTreeNode, error),
) (*projectAttributeRecord, error) {
	kind, id := subject.Canonical()
	a := assistantwire.ProjectRuleAttributes{Kind: kind}
	complete := true
	var sender, preview string
	switch kind {
	case "session":
		ids := append([]string{string(id)}, subject.StorageIDs()...)
		stored, err := store.ProjectSessionAttributes(ctx, ids)
		if err != nil {
			return nil, err
		}
		var ref [2]string
		if err := json.Unmarshal([]byte(id), &ref); err != nil {
			return nil, err
		}
		node, err := lookup(ctx, ref[0], ref[1])
		if err != nil {
			return nil, err
		}
		a.Machine = ref[0]
		if stored.Kind != "" {
			a = stored
		}
		if node != nil && sessiontree.IsProjectSessionID(node.SessionID) {
			return nil, nil
		}
		if node != nil {
			a.Folder = cmp.Or(a.Folder, node.Workspace.Path, node.Workspace.BaseCWD, node.MachineDirs()[node.MachineID])
			a.Title = cmp.Or(a.Title, node.Title)
			a.Summary = cmp.Or(node.ArtifactSummary, node.Description)
			a.Repos = append(a.Repos, node.Repo)
		}
		// A registration can exist solely to hold an offline session’s parent edge.
		complete = stored.Kind != "" || node != nil && (a.Folder != "" || a.Title != "" || node.Repo != "" || a.Summary != "")
		hasSummary := false
		if a.Summary == "" {
			if st, ok := c.host.Store().(interface {
				ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error)
			}); ok {
				history, err := st.ConversationHistory(ctx, ref[0], ref[1])
				if err != nil {
					return nil, err
				}
				if history != nil && history.SummaryKnown {
					a.Summary = history.Summary
					hasSummary = history.Summary != ""
				}
			}
		}
		if !complete && !hasSummary {
			return nil, nil
		}
		if complete {
			inboxID, err := c.projectSessionInboxID(ctx, ref[0], ref[1])
			if err != nil {
				return nil, err
			}
			if err := c.addProjectInboxChannels(ctx, inboxID, &a); err != nil {
				return nil, err
			}
		}
	case "todo":
		if isAskTodo(string(id)) {
			return nil, nil
		}
		todo, ok, err := c.host.TodoSummary(ctx, string(id), true)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, nil
		}
		a.Title, a.Summary = todo.title, todo.notes
		inboxID := todo.inboxItem
		if err := c.projectTodoAttributes(ctx, string(id), &a); err != nil {
			return nil, err
		}
		if err := c.addProjectInboxChannels(ctx, inboxID, &a); err != nil {
			return nil, err
		}
	case "inbox_item":
		item, err := c.host.ProjectInboxItem(ctx, string(id))
		if err != nil || item == nil {
			return nil, err
		}
		a = inboxRuleAttributes(item)
		sender, preview = item.sender, item.preview
	default:
		return nil, db.ErrProjectSubject
	}
	return &projectAttributeRecord{subject: subject, attrs: a, complete: complete, sender: sender, preview: preview}, nil
}

func (c *Component) projectSessionInboxID(ctx context.Context, machine, session string) (string, error) {
	_, aliases := c.host.ResolvePhysicalMachine(machine)
	return c.host.SessionInboxOrigin(ctx, machine, session, aliases)
}

func (c *Component) addProjectInboxChannels(ctx context.Context, id string, a *assistantwire.ProjectRuleAttributes) error {
	if id == "" {
		return nil
	}
	item, err := c.host.ProjectInboxItem(ctx, id)
	if item != nil {
		channels := inboxRuleAttributes(item)
		a.Channels = append(a.Channels, channels.Channels...)
		a.ChannelRefs = append(a.ChannelRefs, channels.ChannelRefs...)
	}
	return err
}

func (c *Component) projectTodoAttributes(ctx context.Context, id string, a *assistantwire.ProjectRuleAttributes) error {
	if st, ok := c.host.Store().(interface {
		TodoRepositories(context.Context, string) (repository.TaskSet, error)
	}); ok {
		set, err := st.TodoRepositories(ctx, id)
		if err != nil {
			return err
		}
		for _, repo := range set.Repositories {
			identity := repo.SourceSnapshot.Identity
			a.Repos = append(a.Repos, repo.RepoID, identity.CanonicalURL, repo.SourceSnapshot.CloneURL)
			if identity.Provider == "github" && identity.Path != "" {
				a.Channels = appendProjectChannels(a.Channels, assistantwire.ExternalRef{
					Provider: "github", Container: assistantwire.ExternalRefNode{Kind: "repository", ID: assistantwire.ExternalRefID(identity.Path)},
				})
			}
			for _, link := range repo.Links {
				if ref, err := externalbindingadapt.RepositoryLinkRef(identity, link); err == nil {
					a.Channels = appendProjectChannels(a.Channels, ref)
					a.ChannelRefs = append(a.ChannelRefs, ref)
				}
			}
		}
	}
	if st, ok := c.host.TaskLinkStore(); ok {
		links, err := st.ListForTask(ctx, id, nil)
		if err != nil {
			return err
		}
		for _, link := range links {
			var ref assistantwire.ExternalRef
			if json.Unmarshal([]byte(link.ExternalRef), &ref) == nil {
				if path, err := externalbindingadapt.Path(ref); err == nil {
					a.Channels = appendProjectChannels(a.Channels, path[0])
					a.ChannelRefs = append(a.ChannelRefs, path[0])
				}
			}
		}
	}
	return nil
}

func appendProjectChannels(channels []string, ref assistantwire.ExternalRef) []string {
	if ref.Provider == "" {
		return channels
	}
	channels = append(channels, string(ref.Provider))
	switch {
	case ref.Provider == "github" && ref.Container.Kind == "repository":
		repo := string(ref.Container.ID)
		channels = append(channels, "github:"+repo, repo)
		if ref.Item.Kind == "pull_request" {
			channels = append(channels, "github:"+repo+"#"+string(ref.Item.ID))
		}
	case ref.Container.Kind == "chat":
		channels = append(channels, "feishu:"+string(ref.Container.ID), string(ref.Container.ID))
	case ref.Provider == "subscription" && ref.Container.ID != "":
		channels = append(channels, "subscription:"+string(ref.Container.ID), string(ref.Container.ID))
	}
	return channels
}

func inboxRuleAttributes(item *InboxItemView) assistantwire.ProjectRuleAttributes {
	a := assistantwire.ProjectRuleAttributes{Kind: "inbox_item", Title: item.title, Summary: item.summary,
		Channels: []string{item.source}, ChannelRefs: slices.Clone(item.externalPath)}
	for _, ref := range item.externalPath {
		a.Channels = appendProjectChannels(a.Channels, ref)
	}
	if item.mailFromEmail != "" {
		a.Channels = append(a.Channels, "mail:"+item.mailFromEmail, item.mailFromEmail)
	}
	if item.conversationID != "" {
		a.Channels = append(a.Channels, "feishu:"+item.conversationID, item.conversationID)
	}
	if strings.HasPrefix(item.connectorThread, "sub:"+item.source+":") {
		a.Channels = append(a.Channels, "subscription:"+item.source)
	}
	return a
}
