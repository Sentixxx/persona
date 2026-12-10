package assistant

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxterminal"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/links/linksstore"
	"github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	inboxTaskURL = lazyre.New(`https?://[^\s<>"\x60]+`)
)

// Reference parsing lives with the other pure task read projections.
func githubRef(repo string, n uint64) string          { return projection.GitHubRef(repo, n) }
func inboxLinkRef(raw string) (string, string)        { return projection.InboxLinkRef(raw) }
func inboxRefs(text string, issuesOnly bool) []string { return projection.InboxRefs(text, issuesOnly) }
func inboxBareRefs(text string) []uint64              { return projection.InboxBareRefs(text) }

// inboxItemNumber is the number of a GitHub item's own issue or pull request (its thread owner/repo#N); 0 for none.
func inboxItemNumber(it *InboxItem) uint64 {
	if it.Source != "github" || it.Connector == nil {
		return 0
	}
	return projection.InboxThreadNumber(it.Connector.Thread)
}

// taskText is what a task's refs are read from: its PR links (the current one and the earlier ones its Agents named),
// title and notes.
func taskText(t Todo) string {
	return t.PRURL + "\n" + strings.Join(t.PRs, "\n") + "\n" + t.Title + "\n" + t.Notes
}

// inboxTaskIndex finds the open tasks an item's refs name (#5578, #6507).
type inboxTaskIndex struct {
	bound      map[string][]string        // canonical ref → open tasks with an authoritative link
	stagePRs   map[string][]string        // PR ref → open tasks with a persisted stage PR
	byRef      map[string][]string        // issue ref → open tasks naming it in legacy title/notes
	bare       map[uint64][]Todo          // #N → open tasks naming it bare
	references map[string]map[string]bool // task ID → refs excluded from routing to it
}

func (x *inboxTaskIndex) addReferences(id string, rows []repository.TaskRepository) {
	for _, row := range rows {
		for _, link := range row.Links {
			if role, _ := repository.NormalizeLinkRole(link.Role); role != repository.LinkRoleDelivery {
				if ref, _ := inboxLinkRef(link.CanonicalURL); ref != "" {
					if x.references[id] == nil {
						x.references[id] = map[string]bool{}
					}
					x.references[id][ref] = true
				}
			}
		}
	}
}

func (x *inboxTaskIndex) add(t Todo, rows []repository.TaskRepository) {
	x.addReferences(t.ID, rows)
	hasBinding := false
	for _, row := range rows {
		for _, link := range row.Links {
			if role, _ := repository.NormalizeLinkRole(link.Role); role != repository.LinkRoleDelivery || link.Kind != "pull_request" && link.Kind != "issue" {
				continue
			}
			if ref, _ := inboxLinkRef(link.CanonicalURL); ref != "" {
				hasBinding = true
				if !x.references[t.ID][ref] && !slices.Contains(x.bound[ref], t.ID) {
					x.bound[ref] = append(x.bound[ref], t.ID)
				}
			}
		}
	}
	if hasBinding {
		return
	}
	for _, raw := range append([]string{t.PRURL}, t.PRs...) {
		if ref, kind := inboxLinkRef(raw); kind == "pull_request" && !x.references[t.ID][ref] && !slices.Contains(x.stagePRs[ref], t.ID) {
			x.stagePRs[ref] = append(x.stagePRs[ref], t.ID)
		}
	}
	for _, ref := range inboxRefs(t.Title+"\n"+t.Notes, true) {
		if !x.references[t.ID][ref] && !slices.Contains(x.byRef[ref], t.ID) {
			x.byRef[ref] = append(x.byRef[ref], t.ID)
		}
	}
	for _, n := range inboxBareRefs(t.Title + "\n" + t.Notes) {
		x.bare[n] = append(x.bare[n], t)
	}
}

// legacyTasksOf includes a bare #N only within its task's repository and only if the ref is eligible for routing.
func (x *inboxTaskIndex) legacyTasksOf(ref, repo string, n uint64) []string {
	ids := slices.Concat(x.stagePRs[ref], x.byRef[ref])
	if repo != "" && n != 0 {
		for _, t := range x.bare[n] {
			if !x.references[t.ID][ref] && !slices.Contains(ids, t.ID) && taskOfRepo(t, repo) {
				ids = append(ids, t.ID)
			}
		}
	}
	return ids
}

func inboxItemRefs(it *InboxItem, repo string, n uint64) (link, thread string) {
	raw := ""
	if it.Connector != nil {
		raw = it.Connector.URL
	}
	return projection.InboxItemRefs(raw, repo, n)
}

func inboxItemPR(it *InboxItem) string {
	if it.Connector == nil {
		return ""
	}
	return projection.InboxPRRef(it.Connector.URL)
}

func (s *Service) inboxTaskDeliversPR(ctx context.Context, id, ref string) bool {
	todo, ok := s.todoNow(id)
	if !ok {
		return false
	}
	delivery, err := s.todoDeliveryPRs(ctx, todo)
	return err == nil && slices.ContainsFunc(delivery, func(raw string) bool {
		link, _ := inboxLinkRef(raw)
		return link == ref
	})
}

func (x *inboxTaskIndex) itemIsReference(id, link, thread string) bool {
	refs := x.references[id]
	return refs[link] || refs[thread]
}

// match finds the one open task the item names. Saved links take precedence over legacy fields. When an issue
// has no direct match, its repository's closing PRs can link it too.
func (x *inboxTaskIndex) match(it *InboxItem, closes map[string][]uint64) string {
	text := it.Title + " " + it.Preview + " " + it.Context
	if it.Connector != nil {
		text += " " + it.Connector.URL
	}
	repo, own := "", inboxItemNumber(it)
	if own != 0 {
		repo = inboxScopeOf(it).repo
	}
	link, thread := inboxItemRefs(it, repo, own)
	bound, legacy := map[string]bool{}, map[string]bool{}
	note := func(ref, repo string, n uint64, deliveryOnly bool) {
		for _, id := range x.bound[ref] {
			if !x.itemIsReference(id, link, thread) {
				bound[id] = true
			}
		}
		stage := x.stagePRs[ref]
		if !deliveryOnly {
			stage = x.legacyTasksOf(ref, repo, n)
		}
		for _, id := range stage {
			if !x.itemIsReference(id, link, thread) {
				legacy[id] = true
			}
		}
	}
	if pr := inboxItemPR(it); pr != "" {
		note(pr, "", 0, true)
	} else {
		for _, ref := range inboxRefs(text, false) {
			note(ref, "", 0, false)
		}
		if thread != "" {
			note(thread, repo, own, false)
			if len(bound) == 0 && len(legacy) == 0 {
				for _, pr := range closes[thread] {
					note(githubRef(repo, pr), "", 0, true)
				}
			}
		}
	}
	found := bound
	if len(found) == 0 {
		found = legacy
	}
	if len(found) != 1 {
		return ""
	}
	for id := range found {
		return id
	}
	return ""
}

// inboxClosesIndex reads, off the GitHub pull request items the Inbox holds (open or done), which issues of their
// repository each says it closes: issue ref → pull request numbers. Under b.mu.
func inboxClosesIndex(items map[string]*InboxItem, excluded func(*InboxItem) bool) map[string][]uint64 {
	return projection.InboxClosingPRIndex(items, func(it *InboxItem) (string, string, uint64, bool) {
		if excluded != nil && excluded(it) || it.Connector == nil || !strings.Contains(it.Connector.URL, "/pull/") {
			return "", "", 0, false
		}
		return it.Title + "\n" + it.Preview + "\n" + it.Context, inboxScopeOf(it).repo, inboxItemNumber(it), true
	})
}

// linkInboxTaskURLs runs before the AI twin's switch: URL matches need neither triage nor a model, but remain
// governed suggestions until explicitly confirmed. Existing repository references keep their confirmed authority. An
// existing automatic link to an open task is cleared when the item is a reference or no longer fits the task's
// repository scope (inbox_task_scope.go, #6424).
func (s *Service) linkInboxTaskURLs(ctx context.Context) {
	fullCfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return
	}
	if s.ensureTodosLoaded(ctx) != nil {
		return
	}
	visCfg := fullCfg.Visibility
	var providerAllowed map[string]bool
	if visCfg != nil && (visCfg.DirectChats || len(visCfg.Chats) > 0) {
		b := &s.inbox
		b.mu.Lock()
		sources := map[string]struct{}{}
		for _, it := range b.items {
			sources[it.Source] = struct{}{}
		}
		b.mu.Unlock()
		providerAllowed = make(map[string]bool, len(sources))
		for src := range sources {
			providerAllowed[src] = s.inboxVisibilityProviderAllowed(visCfg, src)
		}
	}
	idx := &inboxTaskIndex{
		bound: map[string][]string{}, stagePRs: map[string][]string{}, byRef: map[string][]string{}, bare: map[uint64][]Todo{},
		references: map[string]map[string]bool{},
	}
	taskURLs := map[string][]string{}
	acceptedPRs := map[string]Todo{}
	followAcceptedPRs := s.inboxSignalsOn(ctx)
	var tasks []Todo
	var ids []string
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t.Cancelled() || isAskTodo(t.ID) || t.DoneAt != nil && (!followAcceptedPRs || !taskAcceptedForFeedback(*t)) {
			continue
		}
		tasks = append(tasks, copyTodoLocked(t))
		ids = append(ids, t.ID)
	}
	s.todos.mu.RUnlock()
	if _, ok := s.store().(todoRepositoryStore); ok {
		for _, todo := range tasks {
			if todo.DoneAt != nil {
				continue
			}
			for _, agent := range todo.Agents {
				if agent.ReleasedAt != nil || agent.DismissedAt != nil {
					continue
				}
				if e, found := s.workEntry([2]string{agent.MachineID, agent.SessionID}); found {
					// A failed report import remains retryable on the next Inbox pass.
					if err := s.importTaskRepositoryArtifacts(ctx, e); err != nil {
						s.logf("task %s: artifact repository links not saved: %v", todo.ID, err)
					}
				}
			}
		}
	}
	var repositories map[string][]repository.TaskRepository
	if st, ok := s.store().(todoRepositoryBatchStore); ok {
		repositories, err = st.ListTodoRepositories(ctx, ids)
		if err != nil {
			s.logf("inbox: task repository bindings could not be read: %v", err)
			return
		}
	} else {
		repositories = s.loadOpenTodoRepositories(ctx, ids)
	}
	indexed := make(map[string]Todo, len(tasks))
	for _, t := range tasks {
		indexed[t.ID] = t
		rows := repositories[t.ID]
		if t.DoneAt != nil {
			idx.addReferences(t.ID, rows)
			for _, raw := range append(slices.Clone(t.PRs), t.PRURL) {
				ref, _ := inboxLinkRef(raw)
				if u := triageNormalizePRURL(raw); u != "" && !idx.references[t.ID][ref] {
					if other, ok := acceptedPRs[u]; !ok || t.DoneAt.After(*other.DoneAt) {
						acceptedPRs[u] = t
					}
				}
			}
			continue
		}
		taskURLs[t.ID] = projection.RecordedTaskURLs(taskText(t), rows)
		idx.add(t, rows)
	}
	b := &s.inbox
	linked := map[*InboxItem]bool{}
	var writes []*inboxWrite
	var items []*InboxItem
	var unlinked []string
	var done []*InboxItem
	itemVisibilityExcludedLocked := func(it *InboxItem) bool {
		if providerAllowed != nil && !providerAllowed[it.Source] {
			return true
		}
		return inboxVisibilityWithMembersExcludedLocked(b, it, visCfg)
	}
	itemURLs := map[string][]string{}
	legacyRefs := map[string]string{}
	b.mu.Lock()
	closes := inboxClosesIndex(b.items, itemVisibilityExcludedLocked)
	for _, it := range b.items {
		if it.open() && !itemVisibilityExcludedLocked(it) && !it.externallyRouted() && inboxTaskLinkEligible(it) {
			legacyRefs[it.ID] = idx.match(it, closes)
			itemURLs[it.ID] = []string{it.Title, it.Preview, it.Context}
			if it.Connector != nil {
				itemURLs[it.ID] = append(itemURLs[it.ID], it.Connector.URL)
			}
		}
	}
	b.mu.Unlock()
	approved := linksstore.LegacyReferences(legacyRefs)
	if st, ok := s.taskLinkStore(); ok {
		approved, err = linksstore.SuggestURLs(ctx, s.store(), st, taskURLs, itemURLs, legacyRefs)
		if err != nil {
			s.logf("inbox: URL suggestions: %v", err)
			return // a failed governance read never authorizes a wake
		}
	}
	b.mu.Lock()
	for _, it := range b.items {
		if itemVisibilityExcludedLocked(it) || it.externallyRouted() || !inboxTaskLinkEligible(it) {
			continue
		}
		if !it.open() {
			if it.Agent != nil && it.Agent.TodoID != "" {
				done = append(done, it) // its detail still names a task: the one doing the work now (#6546)
			}
			continue
		}
		if a := it.Agent; a != nil && a.TodoID != "" {
			if approved.Blocks(a.TodoID, it.ID) {
				w := beginWrite(it)
				a.TodoID = ""
				b.settle(w)
				writes = append(writes, w)
				continue
			}
			if t, ok := indexed[a.TodoID]; ok && approved.ForItem(it.ID) != a.TodoID && t.InboxItem != it.ID && (it.TodoForward == nil || it.TodoForward.TodoID != a.TodoID) {
				repo := inboxScopeOf(it).repo
				link, thread := inboxItemRefs(it, repo, inboxItemNumber(it))
				inRepo := t.DoneAt != nil || repo == "" || slices.Contains(idx.bound[link], t.ID) ||
					taskOfRepo(t, repo) || projection.InboxBoundToRepo(repositories[t.ID], repo)
				if pr := inboxItemPR(it); pr != "" && t.DoneAt == nil {
					inRepo = slices.Contains(idx.bound[pr], t.ID) || slices.Contains(idx.stagePRs[pr], t.ID)
				}
				if idx.itemIsReference(t.ID, link, thread) || !inRepo {
					w := beginWrite(it)
					unlinked = append(unlinked, it.ID+" from "+a.TodoID)
					a.TodoID = ""
					b.settle(w)
					writes = append(writes, w)
					continue // one write per item a pass: a URL of it can link it on the next one
				}
			}
		}
		if it.Agent == nil || it.Agent.TodoID == "" {
			id := approved.ForItem(it.ID)
			if id == "" {
				if u := inboxOpenPR(it); u != "" {
					repo, n := inboxScopeOf(it).repo, inboxItemNumber(it)
					ref := githubRef(repo, n)
					if n != 0 && len(idx.bound[ref]) == 0 && len(idx.stagePRs[ref]) == 0 {
						id = acceptedPRs[u].ID
					}
				}
				if st, ok := s.taskLinkStore(); ok && id != "" && !linksstore.InboxAutomation(ctx, st, id, it.ID) {
					id = ""
				}
			}
			if id != "" {
				w := beginWrite(it)
				if it.Agent == nil {
					it.Agent = &InboxAgent{State: AgentSkipped}
				}
				it.Agent.TodoID = id
				b.settle(w)
				writes = append(writes, w)
				linked[it] = true
			}
		}
		if it.Agent != nil && it.Agent.TodoID != "" {
			items = append(items, it)
		}
	}
	b.mu.Unlock()
	for _, u := range unlinked {
		s.logf("inbox: unlinked %s: the item's repository link is outside the task's routing scope", u)
	}
	failed := s.saveWrites(ctx, writes, "its task URL link")
	kept := items[:0]
	for _, it := range items {
		if !failed[it.ID] {
			kept = append(kept, it)
		}
	}
	s.superviseInbox(ctx, kept, linked)
	s.fileTaskDone(ctx, kept)
	s.followContinuations(ctx, done) // a handled item gets no signal, but its link follows the work as an open one's does
}

// fileTaskDone replays governed terminal links after the normal Inbox pass. The
// component also runs at startup and retries deferred/missed transitions.
// Legacy Agent.TodoID pointers count as confirmed only where no governed pair exists; failed saves retain no receipt.
func (s *Service) fileTaskDone(ctx context.Context, _ []*InboxItem) {
	if err := inboxterminal.Replay(ctx, s); err != nil {
		s.logf("inbox terminal: %v", err)
	}
}

func (s *Service) LogTerminalError(err error) { s.logf("inbox terminal: %v", err) }

// ConfirmedTerminalLinks supplies the governed input to terminal replay.
func (s *Service) ConfirmedTerminalLinks(ctx context.Context) ([]db.TaskLinkRow, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, err
	}
	if err := s.inboxReady(ctx); err != nil {
		return nil, err
	}
	var rows []db.TaskLinkRow
	var err error
	if st, ok := s.store().(interface {
		ConfirmedInboxTaskLinks(context.Context) ([]db.TaskLinkRow, error)
	}); ok {
		rows, err = st.ConfirmedInboxTaskLinks(ctx)
		if err != nil {
			return nil, err
		}
	}
	legacy := map[string]string{}
	s.inbox.mu.Lock()
	for id, it := range s.inbox.items {
		if it.Agent != nil && it.Agent.TodoID != "" {
			legacy[id] = it.Agent.TodoID
		}
	}
	s.inbox.mu.Unlock()
	var lookup func(context.Context, string, string) (db.TaskLinkRow, error)
	if st, ok := s.taskLinkStore(); ok {
		lookup = func(ctx context.Context, task, item string) (db.TaskLinkRow, error) {
			return st.Lookup(ctx, task, "inbox_item", item)
		}
	}
	return inboxterminal.IncludeLegacy(ctx, rows, legacy, lookup)
}

// ArchiveTerminalItem rechecks owner intent and commits through Inbox filing.
func (s *Service) ArchiveTerminalItem(ctx context.Context, id, item string) error {
	if allowed, err := s.inboxVisibilityModelAllowed(ctx, &InboxItem{ID: item}); err != nil || !allowed {
		return err
	}
	// Freeze obligations before the task writer, as outward-promise creation does.
	// Neither a new promise nor an owner reopen may pass this filing commit.
	if t, ok := s.todoNow(id); !ok || t.DoneAt == nil {
		return nil
	}
	s.commitments.mu.Lock()
	defer s.commitments.mu.Unlock()
	owes := s.outboundCompletionErrorLocked(ctx, id) != nil
	followPRs := s.inboxSignalsOn(ctx)
	s.todos.writing.Lock()
	defer s.todos.writing.Unlock()
	rows, err := s.ConfirmedTerminalLinks(ctx)
	if err != nil {
		return err
	}
	confirmed, otherOpen := false, false
	for _, row := range rows {
		if row.Kind != "inbox_item" || row.State != "confirmed" || row.ExternalRef != item {
			continue
		}
		if row.TaskID == id {
			confirmed = true
		} else if other, ok := s.todoNow(row.TaskID); ok && taskOpen(other) {
			otherOpen = true
		}
	}
	t, ok := s.todoNow(id)
	if !ok {
		return nil
	}
	b := &s.inbox
	b.mu.Lock()
	it := b.items[item]
	if it == nil {
		b.mu.Unlock()
		return nil
	}
	unarchived := it.TaskTerminal != nil && it.TaskTerminal.OwnerUnarchived
	settled := inboxterminal.Settled(it.TaskTerminal, id) || it.SettledOf == taskDoneEvidence(id)
	pending := it.VisibilityExcluded || it.handled() || currentSuggestion(it) != nil || it.Agent != nil && it.Agent.SessionID != "" || b.filing[item] != nil
	owes = owes || it.Agent != nil && it.Agent.Draft != "" || it.ReplyInstruction != nil || it.Follow != nil && it.Follow.Next != ""
	pending = pending || followPRs && acceptedPRFeedback(t, inboxOpenPR(it))
	facts := projection.TerminalTask(t.DoneAt != nil, t.Cancelled(), t.StartError != "", t.ReopenedAt != nil).WithItem(confirmed, it.open(), unarchived, settled).WithPending(owes, pending, otherOpen)
	if !projection.DecideInboxTerminal(facts).Archives() {
		b.mu.Unlock()
		return nil
	}
	now := time.Now()
	w := b.beginFiling(it, now, doneByManager)
	it.done(now, doneByManager)
	b.chainAdd(it, InboxChainEntry{Kind: ChainDone, At: now.UTC(), By: doneByManager, Text: i18n.T(b.userLang(), "assistant-inbox_chain.done_task"), Detail: clipRunesTo(t.Title, 60), Link: &InboxChainLink{Type: LinkTodo, ID: id}})
	it.SettledOf = taskDoneEvidence(id)
	it.TaskTerminal = inboxterminal.Archived(it.TaskTerminal, id)
	w.close = true
	b.settleFiling(w)
	b.mu.Unlock()
	if s.saveInboxFilings(ctx, []*inboxFiling{w})[item] {
		return errInboxNotPersisted
	}
	return nil
}

// taskDoneEvidence is SettledOf for an item filed because its to-do finished.
func taskDoneEvidence(todoID string) string { return "todo:" + todoID }
