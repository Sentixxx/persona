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
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/wireids"
)

const projectSortBatch = 64

type projectSortKey struct{ kind, id string }

type projectSortBook struct {
	mu       sync.Mutex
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
	store := s.projectStore()
	for keys := range slices.Chunk(slices.Collect(maps.Keys(pending)), projectSortBatch) {
		if err := s.recordProjectSessions(ctx, store, pending, keys); err != nil {
			return err
		}
	}
	p, err := s.projectRulePass(ctx, store)
	if err != nil || len(p.projects) == 0 {
		return err
	}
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
		err := p.sort(ctx, key)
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
		return nil
	}
	for _, kind := range []string{"session", "todo", "inbox_item"} {
		for _, id := range s.memoryProjectSubjects(store, kind) {
			if err := sort(projectSortKey{kind, id}); err != nil {
				return err
			}
		}
		for after := ""; ctx.Err() == nil; {
			ids, err := store.ProjectSubjectIDs(ctx, kind, after, projectSortBatch)
			if err != nil {
				return err
			}
			for _, id := range ids {
				if err := sort(projectSortKey{kind, id}); err != nil {
					return err
				}
			}
			if len(ids) < projectSortBatch {
				break
			}
			after = ids[len(ids)-1]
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
	service  *Service
	store    projectStore
	set      assistantwire.ProjectRuleset
	projects []assistantwire.ProjectRecord
	homes    map[string][2]string
	changed  bool
}

func (p *projectSortPass) sort(ctx context.Context, key projectSortKey) error {
	subject, err := p.service.projectSubject(key.kind, key.id)
	if err != nil {
		return err
	}
	old, err := projectAssignmentOrEmpty(ctx, p.store, subject)
	if err != nil || old.Locked {
		return err
	}
	attrs, found, err := p.service.projectAttributes(ctx, p.store, subject)
	if err != nil || !found && old.SubjectID == "" {
		return err
	}
	result, err := p.evaluate(ctx, attrs, false)
	if err != nil {
		return err
	}
	proposed := projectadapt.ProposeRuleFiling(result)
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
	preview, err := projectadapt.ApplySort(current, filing.Assignment())
	if err != nil || !preview.Changed {
		return err
	}
	change, err := p.store.AssignProject(ctx, filing, "sorter", projectadapt.ApplySort)
	p.changed = p.changed || change.Changed && (key.kind == "session" || key.kind == "todo")
	return err
}

func (p *projectSortPass) evaluate(ctx context.Context, attrs assistantwire.ProjectRuleAttributes, locked bool) (assistantwire.ProjectRuleTestResult, error) {
	if attrs.Machine != "" {
		attrs.Machine, _ = p.service.resolvePhysicalMachine(attrs.Machine)
	}
	homes := p.homes[attrs.Machine]
	if !locked && attrs.Folder != "" && attrs.Machine != "" {
		if _, found := p.homes[attrs.Machine]; !found && slices.ContainsFunc(p.set.Rules, func(r assistantwire.ProjectRule) bool {
			return r.Enabled && len(r.Conditions.Folders) != 0
		}) {
			homes[0], homes[1] = p.service.resolveMachineHomes(ctx, attrs.Machine, "", "")
			p.homes[attrs.Machine] = homes
		}
	}
	return projectadapt.EvaluateProjectRules(p.set.Rules, p.projects, attrs, homes[0], homes[1], locked)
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
	return projectSortPass{service: s, store: store, set: set, projects: projects, homes: make(map[string][2]string)}, err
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
			Title: live.Title}
		if live.RepoRoot != "" {
			a.Repos = append(a.Repos, live.RepoRoot)
			key := [2]string{live.MachineID, live.RepoRoot}
			remote, found := remotes[key]
			if !found && s.hub != nil {
				var identity proto.RepositoryIdentity
				lookup, cancel := context.WithTimeout(ctx, 2*time.Second)
				err := s.call(lookup, live.MachineID, "git.status", map[string]any{"cwd": live.RepoRoot, "identity_only": true}, &identity)
				cancel()
				if ref, parseErr := repositorywire.ParseReference(identity.Origin); err == nil && parseErr == nil {
					remote = ref.CanonicalURL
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

func (s *Service) projectAttributes(ctx context.Context, store projectStore, subject db.ProjectSubject) (assistantwire.ProjectRuleAttributes, bool, error) {
	kind, id := subject.Canonical()
	a := assistantwire.ProjectRuleAttributes{Kind: kind}
	switch kind {
	case "session":
		ids := append([]string{string(id)}, subject.StorageIDs()...)
		stored, err := store.ProjectSessionAttributes(ctx, ids)
		if err != nil {
			return a, false, err
		}
		var ref [2]string
		if err := json.Unmarshal([]byte(id), &ref); err != nil {
			return a, false, err
		}
		node, err := s.projectSessionNode(ctx, ref[0], ref[1])
		if err != nil {
			return a, false, err
		}
		a.Machine = ref[0]
		if stored.Kind != "" {
			a = stored
		}
		if node != nil {
			a.Folder = cmp.Or(a.Folder, node.Workspace.Path, node.Workspace.BaseCWD, node.MachineDirs()[node.MachineID])
			a.Title = cmp.Or(a.Title, node.Title)
			a.Summary = cmp.Or(node.ArtifactSummary, node.Description)
			a.Repos = append(a.Repos, node.Repo)
		}
		if a.Summary == "" {
			if st, ok := s.store().(interface {
				ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error)
			}); ok {
				history, err := st.ConversationHistory(ctx, ref[0], ref[1])
				if err != nil {
					return a, false, err
				}
				if history != nil && history.SummaryKnown {
					a.Summary = history.Summary
				}
			}
		}
		return a, stored.Kind != "" || node != nil || a.Summary != "", nil
	case "todo":
		if isAskTodo(string(id)) {
			return a, false, nil
		}
		if st := s.todoDB(); st != nil {
			todo, err := st.GetTodo(ctx, string(id))
			if errors.Is(err, db.ErrTodoNotFound) {
				return a, false, nil
			}
			if err != nil {
				return a, false, err
			}
			a.Title, a.Summary = todo.Title, todo.Notes
		} else if todo, ok := s.todoNow(string(id)); ok {
			a.Title, a.Summary = todo.Title, todo.Notes
		} else {
			return a, false, nil
		}
		err := s.projectTodoAttributes(ctx, string(id), &a)
		return a, true, err
	case "inbox_item":
		item, err := s.projectInboxItem(ctx, string(id))
		if err != nil || item == nil {
			return a, false, err
		}
		return inboxRuleAttributes(item), true, nil
	}
	return a, false, nil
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
			if json.Unmarshal([]byte(link.ExternalRef), &ref) == nil && ref.Provider != "" {
				a.Channels = appendProjectChannels(a.Channels, ref)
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
	a := assistantwire.ProjectRuleAttributes{Kind: "inbox_item", Title: item.Title, Summary: item.Summary, Channels: []string{item.Source}}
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
