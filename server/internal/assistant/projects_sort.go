package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

const projectSortBatch = 64

type projectSortKey struct{ kind, id string }

type projectSortBook struct {
	mu        sync.Mutex
	running   bool
	todos     bool
	rescan    bool
	pending   map[projectSortKey]proto.Session
	refs      map[assistantwire.ExternalRef]bool
	todoInput map[string]projectTodoInput // owned by the sorter
}

type projectTodoInput struct {
	title, direction, inbox string
	supervisor              string
	closed                  bool
	supervised              bool
	agents                  []projectTodoAgent
}

type projectTodoAgent struct {
	machine, session string
	active           bool
}

func (s *Service) queueProjectSessions(d DeviceSessions) {
	items := make(map[projectSortKey]proto.Session, len(d.Sessions))
	machine, _ := s.resolvePhysicalMachine(d.MachineID)
	for _, session := range d.Sessions {
		if session.SessionID != "" && !session.Assistant && !session.IsDeleted() {
			session.MachineID = machine
			items[projectSortKey{"session", runtimeListID(machine, session.SessionID)}] = session
		}
	}
	s.queueProjectSort(items, false, false)
}

func (s *Service) queueProjectTodo(id string) {
	s.queueProjectSort(map[projectSortKey]proto.Session{{"todo", id}: {}}, false, false)
}

func (s *Service) queueProjectBindings(bindings ...assistantwire.ExternalBindingInput) {
	var refs []assistantwire.ExternalRef
	for _, binding := range bindings {
		if binding.TargetKind == assistantwire.ExternalTargetProject {
			refs = append(refs, binding.ExternalRef)
		}
	}
	s.queueProjectSort(nil, false, false, refs...)
}

func (s *Service) queueProjectSort(items map[projectSortKey]proto.Session, todos, rescan bool, refs ...assistantwire.ExternalRef) {
	if len(items) == 0 && !todos && !rescan && len(refs) == 0 {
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
	b.todos = b.todos || todos
	b.rescan = b.rescan || rescan
	if len(refs) != 0 && b.refs == nil {
		b.refs = make(map[assistantwire.ExternalRef]bool)
	}
	for _, ref := range refs {
		b.refs[ref] = true
	}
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
		pending, todos, rescan, refs := b.pending, b.todos, b.rescan, b.refs
		b.pending, b.todos, b.rescan, b.refs = nil, false, false, nil
		if len(pending) == 0 && !todos && !rescan && len(refs) == 0 {
			b.running = false
			b.mu.Unlock()
			return
		}
		b.mu.Unlock()
		ctx, cancel := context.WithTimeout(db.Background(s.runCtx()), 2*time.Minute)
		if err := s.sortProjectBatch(ctx, pending, todos, rescan, refs); err != nil {
			s.logf("sort projects: %v", err)
		}
		cancel()
	}
}

type projectSortPass struct {
	service   *Service
	store     projectStore
	projects  []assistantwire.ProjectRecord
	bindings  map[assistantwire.ExternalRef][]assistantwire.ProjectID
	published map[projectSortKey]proto.Session
	live      map[sessiontree.NodeKey]proto.Session
	homes     map[string][2]string
	roots     map[sessiontree.NodeKey]sessiontree.NodeKey
	sorting   map[projectSortKey]bool
	changed   bool
}

func (s *Service) sortProjectBatch(ctx context.Context, pending map[projectSortKey]proto.Session, todos, rescan bool, changedRefs map[assistantwire.ExternalRef]bool) error {
	store := s.projectStore()
	projects, err := store.ListProjects(ctx)
	if err != nil || len(projects) == 0 {
		return err
	}
	p := projectSortPass{service: s, store: store, projects: projects, published: pending,
		sorting: make(map[projectSortKey]bool), homes: make(map[string][2]string)}
	defer func() {
		if p.changed {
			s.broadcastSessionTreeChanged(ctx)
		}
	}()
	for _, project := range projects {
		for i, folder := range project.Signals.Folders {
			if folder.MachineID != sessionRouteMachineAll {
				machine, _ := s.resolvePhysicalMachine(string(folder.MachineID))
				project.Signals.Folders[i].MachineID = wireids.MachineID(machine)
			}
		}
	}
	if st, ok := s.store().(externalSourceStore); ok {
		rows, err := st.ListExternalBindings(ctx, assistantwire.ExternalTargetProject, "", "", nil)
		if err != nil {
			return err
		}
		p.bindings = make(map[assistantwire.ExternalRef][]assistantwire.ProjectID)
		for _, row := range rows {
			p.bindings[row.ExternalRef] = append(p.bindings[row.ExternalRef], assistantwire.ProjectID(row.TargetID))
		}
	}
	if pending == nil {
		pending = make(map[projectSortKey]proto.Session)
	}
	if todos && s.todosLoaded() {
		s.queueChangedProjectTodos(pending)
	}
	if len(changedRefs) != 0 {
		if err := p.queueExternalProjectSubjects(ctx, pending, changedRefs); err != nil {
			s.logf("sort projects after external binding change: %v", err)
		}
	}
	keys := slices.SortedFunc(maps.Keys(pending), func(a, b projectSortKey) int {
		// Resolve to-do memberships before the subjects that inherit them.
		return cmp.Or(cmp.Compare(b.kind, a.kind), cmp.Compare(a.id, b.id))
	})
	for _, key := range keys {
		switch key.kind {
		case "todo_dependents":
			s.projectTodoDependents(ctx, key.id)
			continue
		case "session_dependents":
			p.projectSessionDependents(ctx, key.id)
			continue
		}
		if err := p.sort(ctx, key, pending[key]); err != nil {
			s.logf("sort project subject (%s): %v", key.kind, err)
		}
	}
	if !rescan {
		return nil
	}
	var kind string
	var id assistantwire.ProjectSubjectID
	for {
		rows, err := store.ListUnlockedProjectAssignments(ctx, kind, id, projectSortBatch)
		if err != nil || len(rows) == 0 {
			return err
		}
		for _, row := range rows {
			if err := p.sort(ctx, projectSortKey{row.SubjectKind, string(row.SubjectID)}, proto.Session{}); err != nil {
				s.logf("resort project subject (%s): %v", row.SubjectKind, err)
			}
			kind, id = row.SubjectKind, row.SubjectID
		}
	}
}

func (s *Service) queueChangedProjectTodos(pending map[projectSortKey]proto.Session) {
	next := make(map[string]projectTodoInput)
	s.todos.mu.RLock()
	for id, todo := range s.todos.todos {
		if isAskTodo(id) {
			continue
		}
		input := projectTodoInput{title: todo.Title, direction: todo.DirectionID, inbox: todo.InboxItem,
			closed: todo.DoneAt != nil, supervised: todo.Supervision != nil}
		if todo.Supervision != nil {
			input.supervisor = todo.Supervision.Supervisor
		}
		for _, agent := range todo.Agents {
			if agent.MachineID != "" && agent.SessionID != "" {
				input.agents = append(input.agents, projectTodoAgent{agent.MachineID, agent.SessionID,
					agent.active()})
			}
		}
		next[id] = input
		old, found := s.projectSorting.todoInput[id]
		if !found || old.title != input.title || old.direction != input.direction || old.inbox != input.inbox {
			key := projectSortKey{"todo", id}
			pending[key] = proto.Session{}
			if old.inbox != "" && old.inbox != todo.InboxItem {
				pending[projectSortKey{"inbox_item", old.inbox}] = proto.Session{}
			}
		}
		if old.closed != input.closed || old.supervised != input.supervised || old.supervisor != input.supervisor ||
			!slices.Equal(old.agents, input.agents) {
			queueProjectTodoAgents(pending, old.agents)
			queueProjectTodoAgents(pending, input.agents)
		}
	}
	s.todos.mu.RUnlock()
	for id, old := range s.projectSorting.todoInput {
		if _, exists := next[id]; !exists {
			queueProjectTodoAgents(pending, old.agents)
		}
	}
	s.projectSorting.todoInput = next
}

func queueProjectTodoAgents(pending map[projectSortKey]proto.Session, agents []projectTodoAgent) {
	for _, agent := range agents {
		key := projectSortKey{"session", runtimeListID(agent.machine, agent.session)}
		if _, exists := pending[key]; !exists {
			pending[key] = proto.Session{}
		}
	}
}

func (p *projectSortPass) assignment(ctx context.Context, key projectSortKey) (assistantwire.ProjectAssignment, error) {
	subject, err := p.service.projectSubject(key.kind, key.id)
	if err != nil {
		return assistantwire.ProjectAssignment{}, err
	}
	a, err := p.store.GetProjectAssignment(ctx, subject)
	if errors.Is(err, db.ErrProjectNotFound) {
		err = nil
	}
	return a, err
}

func (p *projectSortPass) sort(ctx context.Context, key projectSortKey, live proto.Session) error {
	if p.sorting[key] {
		return nil
	}
	p.sorting[key] = true
	defer delete(p.sorting, key)
	subject, err := p.service.projectSubject(key.kind, key.id)
	if err != nil {
		return err
	}
	current, err := p.store.GetProjectAssignment(ctx, subject)
	if err != nil && !errors.Is(err, db.ErrProjectNotFound) || current.Locked {
		return err
	}
	in, found, err := p.signals(ctx, key, live, current.Source)
	if err != nil || !found {
		return err
	}
	in.At = time.Now().UTC()
	proposed := projectadapt.ProposeSort(p.projects, in)
	// The transaction makes the same decision again, so a concurrent owner filing wins.
	var old *assistantwire.ProjectAssignment
	if current.SubjectID != "" {
		old = &current
	}
	filing := subject.Filing(proposed)
	if proposed.ProjectID != "" {
		for _, project := range p.projects {
			if project.ID == proposed.ProjectID {
				filing = filing.AtProjectRevision(project.Revision)
				break
			}
		}
	}
	preview, err := projectadapt.ApplySort(old, filing.Assignment())
	if err != nil || !preview.Changed {
		return err
	}
	change, err := p.store.AssignProject(ctx, filing, "sorter", projectadapt.ApplySort)
	if err != nil || !change.Changed {
		return err
	}
	switch key.kind {
	case "session":
		p.changed = true
		p.projectSessionDependents(ctx, key.id)
	case "todo":
		p.service.projectTodoDependents(ctx, key.id)
	}
	return nil
}

func (p *projectSortPass) signals(ctx context.Context, key projectSortKey, live proto.Session, currentSource string) (in assistantwire.ProjectSortInput, found bool, err error) {
	in.Kind = key.kind
	switch key.kind {
	case "session":
		found, err = p.sessionSignals(ctx, key.id, live, currentSource, &in)
	case "todo":
		found, err = p.todoSignals(ctx, key.id, &in)
	case "inbox_item":
		found, err = p.inboxSignals(ctx, key.id, &in)
	}
	return
}

func (p *projectSortPass) loadLive() {
	if p.live != nil {
		return
	}
	live := p.service.liveFleetSessions()
	p.live = make(map[sessiontree.NodeKey]proto.Session, len(live))
	canonical := make(map[string]string)
	add := func(s proto.Session) {
		machine, found := canonical[s.MachineID]
		if !found {
			machine, _ = p.service.resolvePhysicalMachine(s.MachineID)
			canonical[s.MachineID] = machine
		}
		s.MachineID = machine
		p.live[sessiontree.NodeKey{MachineID: machine, SessionID: s.SessionID}] = s
	}
	for _, session := range live {
		add(session)
	}
	for _, session := range p.published {
		if session.SessionID != "" {
			add(session)
		}
	}
	p.roots = sessiontree.LiveRootKeys(slices.Collect(maps.Values(p.live)))
}

func (p *projectSortPass) sessionSignals(ctx context.Context, id string, live proto.Session, currentSource string, in *assistantwire.ProjectSortInput) (bool, error) {
	var ref [2]string
	if err := json.Unmarshal([]byte(id), &ref); err != nil {
		return false, err
	}
	s := p.service
	machine, aliases := s.resolvePhysicalMachine(ref[0])
	in.Machine = machine
	key := sessiontree.NodeKey{MachineID: machine, SessionID: ref[1]}
	p.loadLive()
	if live.SessionID == "" {
		live = p.live[key]
	}
	var node *proto.SessionTreeNode
	for _, alias := range aliases {
		n, err := s.sessionTreeStore().SessionTreeGet(ctx, alias, ref[1])
		if err != nil {
			return false, err
		}
		if n != nil {
			node = n
			break
		}
	}
	root := p.roots[key]
	if node != nil && node.RootSessionID != "" {
		root = sessiontree.NodeKey{MachineID: node.RootMachineID, SessionID: node.RootSessionID}
	}
	if root.SessionID != "" {
		root.MachineID, _ = s.resolvePhysicalMachine(root.MachineID)
		if root != key {
			rootKey := projectSortKey{"session", runtimeListID(root.MachineID, root.SessionID)}
			a, err := p.assignment(ctx, rootKey)
			if err != nil {
				return false, err
			}
			if a.SubjectID == "" && p.live[root].SessionID != "" {
				if err := p.sort(ctx, rootKey, p.live[root]); err != nil {
					return false, err
				}
				a, err = p.assignment(ctx, rootKey)
				if err != nil {
					return false, err
				}
			}
			if a.State == "assigned" {
				in.Root = a.ProjectID
			}
		}
	}
	if _, err := s.loadTodoInventory(ctx); err != nil {
		return false, err
	}
	for _, alias := range aliases {
		if todo, ok := s.todoOfSession(ctx, alias, ref[1]); ok && todo.Supervision != nil {
			switch todo.Supervision.state(todo) {
			case reviewAccepted, reviewCancelled:
			default:
				if err := p.linkedTodo(ctx, todo.ID, in); err != nil {
					return false, err
				}
			}
			break
		}
	}
	var inboxID string
	s.origins.mu.Lock()
	if s.originsLocked(ctx) {
		if origin := s.origins.m[ref[1]]; origin != nil && (origin.MachineID == "" || slices.Contains(aliases, origin.MachineID)) {
			switch origin.Origin {
			case OriginSpawned:
				in.Master = origin.Ref
			case OriginInbox:
				inboxID = origin.Ref
			}
		}
	}
	s.origins.mu.Unlock()
	// Links and origins remain available for standalone sessions when their computer goes offline.
	if live.SessionID == "" && node == nil && inboxID == "" && in.Master == "" && len(in.Todos) == 0 && currentSource != "todo_link" {
		return false, nil
	}
	if inboxID != "" {
		inbox, err := s.inboxProjectEvidence(ctx, inboxID)
		if err != nil {
			return false, err
		}
		p.addBindings(in, inbox.refs)
	}
	in.Repos = []string{live.RepoRoot}
	in.Folder = live.Cwd
	if node != nil {
		in.Folder = cmp.Or(in.Folder, node.Workspace.Path)
		if live.RepoRoot == "" {
			in.Repos = []string{node.Repo}
		}
	}
	if in.Folder != "" && slices.ContainsFunc(p.projects, func(p assistantwire.ProjectRecord) bool {
		return p.Status == "active" && len(p.Signals.Folders) > 0
	}) {
		homes, ok := p.homes[machine]
		if !ok {
			homes[0], homes[1] = s.resolveMachineHomes(ctx, machine, "", "")
			p.homes[machine] = homes
		}
		in.Home, in.HomeReal = homes[0], homes[1]
	}
	return true, nil
}

func (p *projectSortPass) linkedTodo(ctx context.Context, id string, in *assistantwire.ProjectSortInput) error {
	a, err := p.assignment(ctx, projectSortKey{"todo", id})
	if err == nil && a.State == "assigned" {
		in.Todos = append(in.Todos, a.ProjectID)
	}
	return err
}

func (p *projectSortPass) todoSignals(ctx context.Context, id string, in *assistantwire.ProjectSortInput) (bool, error) {
	s := p.service
	if _, err := s.loadTodoInventory(ctx); err != nil {
		return false, err
	}
	todo, ok := s.todoNow(id)
	if !ok {
		return false, nil
	}
	in.Title, in.Master = todo.Title, todo.DirectionID
	var refs []assistantwire.ExternalRef
	if st, ok := s.store().(todoRepositoryStore); ok {
		set, err := st.TodoRepositories(ctx, id)
		if err != nil {
			return false, err
		}
		for _, repo := range set.Repositories {
			identity := repo.SourceSnapshot.Identity
			in.Repos = append(in.Repos, repo.RepoID, identity.CanonicalURL, repo.SourceSnapshot.CloneURL)
			refs = appendRepositoryProjectRefs(refs, repo)
		}
	}
	if todo.InboxItem != "" {
		inbox, err := s.inboxProjectEvidence(ctx, todo.InboxItem)
		if err != nil {
			return false, err
		}
		refs = append(refs, inbox.refs...)
	}
	if len(p.bindings) != 0 {
		if st, ok := s.taskLinkStore(); ok {
			links, err := st.ListForTask(ctx, id, nil)
			if err != nil {
				return false, err
			}
			for _, link := range links {
				if ref, ok := taskLinkProjectRef(link); ok {
					refs = append(refs, ref)
				}
			}
		}
	}
	p.addBindings(in, refs)
	return true, nil
}

func (p *projectSortPass) addBindings(in *assistantwire.ProjectSortInput, refs []assistantwire.ExternalRef) {
	for _, ref := range refs {
		in.Bindings = append(in.Bindings, p.bindings[ref]...)
	}
}

func appendRepositoryProjectRefs(refs []assistantwire.ExternalRef, repo repository.TaskRepository) []assistantwire.ExternalRef {
	for _, link := range repo.Links {
		if ref, err := externalbindingadapt.RepositoryLinkRef(repo.SourceSnapshot.Identity, link); err == nil {
			refs = append(refs, ref)
		}
	}
	return refs
}

func taskLinkProjectRef(link db.TaskLinkRow) (assistantwire.ExternalRef, bool) {
	var ref assistantwire.ExternalRef
	if json.Unmarshal([]byte(link.ExternalRef), &ref) == nil {
		if path, err := externalbindingadapt.Path(ref); err == nil {
			return path[0], true
		}
	}
	return assistantwire.ExternalRef{}, false
}

func (p *projectSortPass) queueExternalProjectSubjects(ctx context.Context, pending map[projectSortKey]proto.Session, refs map[assistantwire.ExternalRef]bool) error {
	s := p.service
	inboxIDs, err := s.inboxProjectIDsForRefs(ctx, refs)
	if err != nil {
		s.logf("sort retained Inbox items after external binding change: %v", err)
	}
	matches := func(ref assistantwire.ExternalRef) bool { return refs[ref] }
	for id := range inboxIDs {
		pending[projectSortKey{"inbox_item", id}] = proto.Session{}
	}
	if len(inboxIDs) != 0 {
		p.queueInboxProjectSessions(ctx, pending, inboxIDs)
	}
	if _, err := s.loadTodoInventory(ctx); err != nil {
		return err
	}
	var todoIDs []string
	s.todos.mu.RLock()
	for id, todo := range s.todos.todos {
		if isAskTodo(id) {
			continue
		}
		todoIDs = append(todoIDs, id)
		if inboxIDs[todo.InboxItem] {
			pending[projectSortKey{"todo", id}] = proto.Session{}
		}
	}
	s.todos.mu.RUnlock()
	for ids := range slices.Chunk(todoIDs, projectSortBatch) {
		if st, ok := s.store().(todoRepositoryBatchStore); ok {
			repos, err := st.ListTodoRepositories(ctx, ids)
			if err != nil {
				return err
			}
			for id, rows := range repos {
				for _, repo := range rows {
					if slices.ContainsFunc(appendRepositoryProjectRefs(nil, repo), matches) {
						pending[projectSortKey{"todo", id}] = proto.Session{}
						break
					}
				}
			}
		}
		if st, ok := s.taskLinkStore(); ok {
			links, err := st.ProjectTaskLinks(ctx, ids)
			if err != nil {
				return err
			}
			for _, link := range links {
				if ref, ok := taskLinkProjectRef(link); ok && refs[ref] {
					pending[projectSortKey{"todo", link.TaskID}] = proto.Session{}
				}
			}
		}
	}
	return nil
}

func (p *projectSortPass) queueInboxProjectSessions(ctx context.Context, pending map[projectSortKey]proto.Session, inboxIDs map[string]bool) {
	s := p.service
	var unknownMachine map[string]bool
	s.origins.mu.Lock()
	if s.originsLocked(ctx) {
		for sid, origin := range s.origins.m {
			if origin == nil || origin.Origin != OriginInbox || !inboxIDs[origin.Ref] {
				continue
			}
			if origin.MachineID == "" {
				if unknownMachine == nil {
					unknownMachine = make(map[string]bool)
				}
				unknownMachine[sid] = true
				continue
			}
			key := projectSortKey{"session", runtimeListID(origin.MachineID, sid)}
			if _, exists := pending[key]; !exists {
				pending[key] = proto.Session{}
			}
		}
	}
	s.origins.mu.Unlock()
	if len(unknownMachine) != 0 {
		p.loadLive()
		for key, session := range p.live {
			if unknownMachine[key.SessionID] {
				pending[projectSortKey{"session", runtimeListID(key.MachineID, key.SessionID)}] = session
			}
		}
	}
}

func (p *projectSortPass) inboxSignals(ctx context.Context, id string, in *assistantwire.ProjectSortInput) (bool, error) {
	s := p.service
	inbox, err := s.inboxProjectEvidence(ctx, id)
	if err != nil || !inbox.ready {
		return false, err
	}
	in.Title = inbox.title
	p.addBindings(in, inbox.refs)

	if _, err := s.loadTodoInventory(ctx); err != nil {
		return false, err
	}
	var ids []string
	s.todos.mu.RLock()
	for _, todo := range s.todos.todos {
		if todo.InboxItem == id {
			ids = append(ids, todo.ID)
		}
	}
	s.todos.mu.RUnlock()
	if st, ok := s.taskLinkStore(); ok {
		linked, err := st.InboxProjectTasks(ctx, id, inbox.urls)
		if err != nil {
			return false, err
		}
		ids = append(ids, linked...)
	}
	for _, todo := range ids {
		if err := p.linkedTodo(ctx, todo, in); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (s *Service) projectTodoDependents(ctx context.Context, id string) {
	todo, ok := s.todoNow(id)
	if !ok {
		return
	}
	pending := make(map[projectSortKey]proto.Session)
	if todo.InboxItem != "" {
		pending[projectSortKey{"inbox_item", todo.InboxItem}] = proto.Session{}
	}
	for _, agent := range todo.Agents {
		pending[projectSortKey{"session", runtimeListID(agent.MachineID, agent.SessionID)}] = proto.Session{}
	}
	s.queueProjectSort(pending, false, false)
	if st, ok := s.taskLinkStore(); ok {
		links, err := st.ListForTask(ctx, id, nil)
		if err != nil {
			s.logf("sort linked inbox items: %v", err)
		}
		for _, link := range links {
			s.queueProjectTaskLink(link)
		}
	}
}

func (s *Service) queueProjectTaskLink(link db.TaskLinkRow) {
	pending := make(map[projectSortKey]proto.Session)
	if link.Kind == "inbox_item" {
		pending[projectSortKey{"inbox_item", link.ExternalRef}] = proto.Session{}
	}
	for _, id := range s.inboxProjectIDsForLink(link.URL, link.ExternalRef) {
		pending[projectSortKey{"inbox_item", id}] = proto.Session{}
	}
	s.queueProjectSort(pending, false, false)
}

func (p *projectSortPass) projectSessionDependents(ctx context.Context, id string) {
	var ref [2]string
	if json.Unmarshal([]byte(id), &ref) != nil {
		return
	}
	s := p.service
	machine, aliases := s.resolvePhysicalMachine(ref[0])
	root := sessiontree.NodeKey{MachineID: machine, SessionID: ref[1]}
	p.loadLive()
	pending := make(map[projectSortKey]proto.Session)
	for k, parent := range p.roots {
		if parent == root && k != root {
			pending[projectSortKey{"session", runtimeListID(k.MachineID, k.SessionID)}] = p.live[k]
		}
	}
	for _, alias := range aliases {
		nodes, err := s.sessionTreeStore().SessionTreeListByRoot(ctx, alias, root.SessionID)
		if err != nil {
			s.logf("sort project session descendants: %v", err)
			continue
		}
		for _, n := range nodes {
			if n.Depth > 0 {
				key := projectSortKey{"session", runtimeListID(n.MachineID, n.SessionID)}
				if _, ok := pending[key]; !ok {
					pending[key] = proto.Session{}
				}
			}
		}
	}
	s.queueProjectSort(pending, false, false)
}
