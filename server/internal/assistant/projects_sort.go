package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/project"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

const projectSortBatch = 64

type projectSortKey struct{ kind, id string }

type projectSortBook struct {
	mu       sync.Mutex
	pass     sync.Mutex
	running  bool
	todos    bool
	rescan   bool
	pending  map[projectSortKey]proto.Session
	todoText map[string][2]string // owned by the sorter
}

func (s *Service) queueProjectSessions(d DeviceSessions) {
	items := make(map[projectSortKey]proto.Session, len(d.Sessions))
	machine, _ := s.resolvePhysicalMachine(d.MachineID)
	for _, session := range d.Sessions {
		if session.SessionID != "" && !session.IsDeleted() {
			session.MachineID = machine
			items[projectSortKey{"session", runtimeListID(machine, session.SessionID)}] = session
		}
	}
	s.queueProjectSort(items, false, false)
}

func (s *Service) queueProjectTodo(id string) {
	s.queueProjectSort(map[projectSortKey]proto.Session{{"todo", id}: {}}, false, false)
}

func (s *Service) queueProjectSort(items map[projectSortKey]proto.Session, todos, rescan bool) {
	if len(items) == 0 && !todos && !rescan {
		return
	}
	b := &s.projectSorting
	b.mu.Lock()
	if b.pending == nil {
		b.pending = items
	} else {
		for key, session := range items {
			if session.SessionID != "" || b.pending[key].SessionID == "" {
				b.pending[key] = session
			}
		}
	}
	b.todos, b.rescan = b.todos || todos, b.rescan || rescan
	start := !b.running
	b.running = true
	b.mu.Unlock()
	if start {
		go s.runProjectSorter()
	}
}

func (s *Service) runProjectSorter() {
	b := &s.projectSorting
	for {
		b.mu.Lock()
		pending, todos, rescan := b.pending, b.todos, b.rescan
		b.pending, b.todos, b.rescan = nil, false, false
		if len(pending) == 0 && !todos && !rescan {
			b.running = false
			b.mu.Unlock()
			return
		}
		b.mu.Unlock()
		ctx := db.Background(s.runCtx())
		if err := s.sortProjectBatch(ctx, pending, todos, rescan); err != nil && ctx.Err() == nil {
			if errors.Is(err, db.ErrProjectConflict) {
				s.queueProjectSort(nil, false, true)
			} else {
				s.logf("sort projects: %v", err)
			}
		}
	}
}

func (s *Service) sortProjectBatch(ctx context.Context, pending map[projectSortKey]proto.Session, todos, rescan bool) error {
	s.projectSorting.pass.Lock()
	defer s.projectSorting.pass.Unlock()
	store := s.projectStore()
	if err := s.registerSessionTreeRows(ctx, slices.Collect(maps.Values(pending))); err != nil {
		return err
	}
	for keys := range slices.Chunk(slices.Collect(maps.Keys(pending)), projectSortBatch) {
		if err := s.recordProjectSessions(ctx, store, pending, keys); err != nil {
			return err
		}
	}
	p, err := s.projectRulePass(ctx, store)
	if err != nil || len(p.projects) == 0 {
		return err
	}
	p.configureModel(ctx)
	if pending == nil {
		pending = make(map[projectSortKey]proto.Session)
	}
	if todos && s.todosLoaded() {
		s.queueChangedProjectTodos(pending)
	}
	defer func() {
		if p.changed {
			s.broadcastSessionTreeChanged(ctx)
		}
	}()
	sort := func(key projectSortKey) error {
		subject, err := s.projectSubject(key.kind, key.id)
		if err == nil {
			root, rootErr := p.isRoot(ctx, subject)
			if rootErr != nil || !root {
				return rootErr
			}
			var record *projectAttributeRecord
			record, err = s.projectAttributes(ctx, store, subject)
			if err == nil && record != nil {
				err = p.sort(ctx, *record)
			}
		}
		if errors.Is(err, db.ErrProjectConflict) || ctx.Err() != nil {
			return err
		}
		if err != nil {
			s.logf("sort project subject (%s): %v", key.kind, err)
		}
		return nil
	}
	if !rescan {
		for key := range pending {
			if err := sort(key); err != nil {
				return err
			}
		}
		return p.flushModelInbox(ctx)
	}
	if err := s.walkProjectSubjects(ctx, store, sort); err != nil {
		return err
	}
	return p.flushModelInbox(ctx)
}

func (s *Service) walkProjectSubjects(ctx context.Context, store projectStore, visit func(projectSortKey) error) error {
	seen := make(map[projectSortKey]bool)
	once := func(key projectSortKey) error {
		if seen[key] {
			return nil
		}
		seen[key] = true
		return visit(key)
	}
	for _, kind := range []string{"session", "todo", "inbox_item"} {
		for _, id := range slices.Sorted(slices.Values(s.memoryProjectSubjects(store, kind))) {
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

func (s *Service) memoryProjectSubjects(store projectStore, kind string) []string {
	if _, memory := store.(*projectBook); !memory {
		return nil
	}
	var ids []string
	switch kind {
	case "session":
		if tree, ok := s.sessionTreeStore().(*sessionTreeBook); ok {
			tree.mu.Lock()
			for _, node := range tree.nodes {
				ids = append(ids, runtimeListID(node.MachineID, node.SessionID))
			}
			tree.mu.Unlock()
		}
	case "todo":
		s.todos.mu.RLock()
		ids = slices.Collect(maps.Keys(s.todos.todos))
		s.todos.mu.RUnlock()
	case "inbox_item":
		ids = s.projectInboxIDs()
	}
	return ids
}

func (s *Service) queueChangedProjectTodos(pending map[projectSortKey]proto.Session) {
	next := make(map[string][2]string)
	s.todos.mu.RLock()
	for id, todo := range s.todos.todos {
		if isAskTodo(id) {
			continue
		}
		text := [2]string{todo.Title, todo.Notes}
		next[id] = text
		if old, found := s.projectSorting.todoText[id]; !found || old != text {
			pending[projectSortKey{"todo", id}] = proto.Session{}
		}
	}
	s.todos.mu.RUnlock()
	s.projectSorting.todoText = next
}

type projectSortPass struct {
	service    *Service
	store      projectStore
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
	old, err := projectAssignmentOrEmpty(ctx, p.store, subject)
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
		old, err = projectAssignmentOrEmpty(ctx, p.store, subject)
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
	if p.movesOnly {
		if from == proposed.ProjectID {
			return nil, nil
		}
		if kind == "session" {
			fits, err := p.canMoveSession(ctx, subject, proposed.ProjectID)
			if err != nil || !fits {
				return nil, err
			}
		}
	}
	if !dryRun {
		change, err := p.store.AssignProject(ctx, filing, "sorter", apply)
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
		attrs.Machine, _ = p.service.resolvePhysicalMachine(attrs.Machine)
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

func (s *Service) projectRulePass(ctx context.Context, store projectStore) (projectSortPass, error) {
	set, err := store.ProjectRules(ctx)
	if err != nil {
		return projectSortPass{}, err
	}
	for i := range set.Rules {
		for j := range set.Rules[i].Conditions.Folders {
			folder := &set.Rules[i].Conditions.Folders[j]
			if folder.MachineID != "*" {
				machine, _ := s.resolvePhysicalMachine(string(folder.MachineID))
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
	return projectSortPass{service: s, store: store, set: set, projects: projects, homes: make(map[string][2]string),
		hasFolders: hasFolders, root: root, compiled: compiled}, err
}

func projectAssignmentOrEmpty(ctx context.Context, store projectStore, subject db.ProjectSubject) (assistantwire.ProjectAssignment, error) {
	a, err := store.GetProjectAssignment(ctx, subject)
	if errors.Is(err, db.ErrProjectNotFound) {
		err = nil
	}
	return a, err
}

func (s *Service) recordProjectSessions(ctx context.Context, store projectStore, pending map[projectSortKey]proto.Session, keys []projectSortKey) error {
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
				remote, err = s.projectCheckoutRemote(ctx, store, live.MachineID, live.RepoRoot, k.id)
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

func (s *Service) projectCheckoutRemote(ctx context.Context, store projectStore, machine, checkout, subjectID string) (string, error) {
	if s.hub != nil {
		var identity proto.RepositoryIdentity
		lookup, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := s.call(lookup, machine, "git.status", map[string]any{"cwd": checkout, "identity_only": true}, &identity)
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
	subject, err := s.projectSubject("session", subjectID)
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

func (s *Service) projectAttributes(ctx context.Context, store projectStore, subject db.ProjectSubject) (*projectAttributeRecord, error) {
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
		node, err := s.projectSessionNode(ctx, ref[0], ref[1])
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
			if st, ok := s.store().(interface {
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
			inboxID, err := s.projectSessionInboxID(ctx, ref[0], ref[1])
			if err != nil {
				return nil, err
			}
			if err := s.addProjectInboxChannels(ctx, inboxID, &a); err != nil {
				return nil, err
			}
		}
	case "todo":
		if isAskTodo(string(id)) {
			return nil, nil
		}
		var inboxID string
		if st := s.todoDB(); st != nil {
			todo, err := st.GetTodo(ctx, string(id))
			if errors.Is(err, db.ErrTodoNotFound) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			a.Title, a.Summary, inboxID = todo.Title, todo.Notes, todo.InboxItem
		} else if todo, ok := s.todoNow(string(id)); ok {
			a.Title, a.Summary, inboxID = todo.Title, todo.Notes, todo.InboxItem
		} else {
			return nil, nil
		}
		if err := s.projectTodoAttributes(ctx, string(id), &a); err != nil {
			return nil, err
		}
		if err := s.addProjectInboxChannels(ctx, inboxID, &a); err != nil {
			return nil, err
		}
	case "inbox_item":
		item, err := s.projectInboxItem(ctx, string(id))
		if err != nil || item == nil {
			return nil, err
		}
		a = inboxRuleAttributes(item)
		sender, preview = item.Sender, item.Preview
	default:
		return nil, db.ErrProjectSubject
	}
	return &projectAttributeRecord{subject: subject, attrs: a, complete: complete, sender: sender, preview: preview}, nil
}

func (s *Service) projectSessionInboxID(ctx context.Context, machine, session string) (string, error) {
	_, aliases := s.resolvePhysicalMachine(machine)
	s.origins.mu.Lock()
	defer s.origins.mu.Unlock()
	if !s.originsLocked(ctx) {
		return "", errors.New("conversation origins could not be read")
	}
	if origin := s.origins.m[session]; origin != nil && origin.Origin == OriginInbox &&
		(origin.MachineID == "" || origin.MachineID == machine || slices.Contains(aliases, origin.MachineID)) {
		return origin.Ref, nil
	}
	return "", nil
}

func (s *Service) addProjectInboxChannels(ctx context.Context, id string, a *assistantwire.ProjectRuleAttributes) error {
	if id == "" {
		return nil
	}
	item, err := s.projectInboxItem(ctx, id)
	if item != nil {
		channels := inboxRuleAttributes(item)
		a.Channels = append(a.Channels, channels.Channels...)
		a.ChannelRefs = append(a.ChannelRefs, channels.ChannelRefs...)
	}
	return err
}

func (s *Service) projectTodoAttributes(ctx context.Context, id string, a *assistantwire.ProjectRuleAttributes) error {
	if st, ok := s.store().(todoRepositoryStore); ok {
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
	if st, ok := s.taskLinkStore(); ok {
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

func inboxRuleAttributes(item *InboxItem) assistantwire.ProjectRuleAttributes {
	a := assistantwire.ProjectRuleAttributes{Kind: "inbox_item", Title: item.Title, Summary: item.Summary,
		Channels: []string{item.Source}, ChannelRefs: slices.Clone(item.ExternalPath)}
	for _, ref := range item.ExternalPath {
		a.Channels = appendProjectChannels(a.Channels, ref)
	}
	if item.Mail != nil && item.Mail.From.Email != "" {
		a.Channels = append(a.Channels, "mail:"+item.Mail.From.Email, item.Mail.From.Email)
	}
	if ref := conversationOf(item); ref != nil {
		a.Channels = append(a.Channels, "feishu:"+ref.ID, ref.ID)
	}
	if item.Connector != nil && strings.HasPrefix(item.Connector.Thread, "sub:"+item.Source+":") {
		a.Channels = append(a.Channels, "subscription:"+item.Source)
	}
	return a
}
