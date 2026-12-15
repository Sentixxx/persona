package assistant

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/links/linksstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Register the manager policy before pool-backed or caller-owned task-link writes can run.
func init() { linksstore.Install() }

const personalTodoLinkKind = linksstore.PersonalTodoLinkKind

func (s *Service) taskLinkRoutes() {
	s.handleTask(assistantwire.RouteTaskListLinks, s.getTaskLinks)
	s.handleTask(assistantwire.RouteTaskAddLink, s.writeTaskLink)
	s.handleTask(assistantwire.RouteTaskUpdateLink, s.writeTaskLink)
	s.handleTask(assistantwire.RouteTaskRemoveLink, s.removeTaskLink)
	s.handleTask(assistantwire.RouteTaskConfirmLink, s.writeTaskLink)
	s.handleTask(assistantwire.RouteTaskRejectLink, s.writeTaskLink)
}

func (s *Service) taskLinkStore() (db.TaskLinkStore, bool) {
	if st, ok := s.store().(interface{ TaskLinks() db.TaskLinkStore }); ok {
		return st.TaskLinks(), true
	}
	return db.TaskLinkStore{}, false
}

func (s *Service) taskLinksForRequest(w http.ResponseWriter, r *http.Request) (db.TaskLinkStore, string, bool) {
	return linksstore.RequestStore(w, r, s.ownerTaskID, s.taskLinkStore, errTodosUnavailable)
}

func taskLinkRecord(l db.TaskLinkRow) assistantwire.TaskLinkRecord { return linksstore.LinkRecord(l) }

func listTaskLinkRecords(ctx context.Context, st db.TaskLinkStore, id string) ([]assistantwire.TaskLinkRecord, error) {
	return linksstore.ListForTask(ctx, st, id)
}

func (s *Service) getTaskLinks(w http.ResponseWriter, r *http.Request) {
	st, id, ok := s.taskLinksForRequest(w, r)
	if !ok {
		return
	}
	linksstore.WriteList(w, r, st, id, errTodosUnavailable)
}

func (s *Service) writeTaskLink(w http.ResponseWriter, r *http.Request) {
	st, id, ok := s.taskLinksForRequest(w, r)
	if !ok {
		return
	}
	if r.PathValue("lid") != "" {
		linksstore.WriteGovernance(w, r, func(change func(db.TaskLinkStore) (db.TaskLinkRow, error)) (db.TaskLinkRow, error) {
			return s.changeTaskLink(r.Context(), st, id, change)
		}, id)
		return
	}
	linksstore.WriteCommand(w, r, func(in assistantwire.TaskLinkInput, create bool) (db.TaskLinkRow, error) {
		return s.saveTaskLink(r.Context(), st, id, in, create)
	}, func(err error) { writeBodyErr(w, err, err) })
}

func (s *Service) saveTaskLink(ctx context.Context, st db.TaskLinkStore, id string, in assistantwire.TaskLinkInput, create bool) (db.TaskLinkRow, error) {
	return s.changeTaskLink(ctx, st, id, func(tx db.TaskLinkStore) (db.TaskLinkRow, error) {
		return linksstore.SaveLink(ctx, tx, id, in, create, "link_"+randomHex(8), time.Now().UTC())
	})
}

func (s *Service) removeTaskLink(w http.ResponseWriter, r *http.Request) {
	st, id, ok := s.taskLinksForRequest(w, r)
	if !ok {
		return
	}
	linksstore.WriteRemoval(w, func() error { return s.deleteTaskLink(r.Context(), st, id, r.URL.Query().Get("id")) })
}

func (s *Service) deleteTaskLink(ctx context.Context, st db.TaskLinkStore, taskID, linkID string) error {
	_, err := s.changeTaskLink(ctx, st, taskID, func(tx db.TaskLinkStore) (db.TaskLinkRow, error) {
		row, err := linksstore.ForWrite(ctx, tx, taskID, linkID)
		if err != nil {
			return row, err
		}
		return db.TaskLinkRow{}, tx.DeleteLink(ctx, taskID, row.ID)
	})
	return err
}

// Serialize persistence and the routing projection before publishing any result.
func (s *Service) changeTaskLink(ctx context.Context, st db.TaskLinkStore, taskID string, change func(db.TaskLinkStore) (db.TaskLinkRow, error)) (db.TaskLinkRow, error) {
	row, err := linksstore.ChangeLink(ctx, treeHost{Service: s}, st, taskID, change)
	if err == nil {
		s.todosChanged(ctx)
		s.queueProjectTodo(taskID)
		s.forwardConfirmedInboxLink(ctx, row)
	}
	return row, err
}

func (s *Service) forwardConfirmedInboxLink(ctx context.Context, row db.TaskLinkRow) {
	if row.Kind == "inbox_item" && row.State == "confirmed" && row.ExternalRef != "" && s.inboxTodoForwardOn(ctx) {
		s.forwardInboxSoon(ctx)
	}
}

func (h treeHost) WithTodoMemberships(ctx context.Context, write func() error) error {
	if err := h.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	h.todos.writing.Lock()
	defer h.todos.writing.Unlock()
	return write()
}
func (h treeHost) ApplyTodoMemberships(snapshot map[string][]db.TodoAgentRow) {
	h.todos.mu.Lock()
	h.applyTodoMembershipsLocked(snapshot)
	h.todos.mu.Unlock()
}
func (h treeHost) TodoMembershipsChanged(ctx context.Context, todoID string) {
	h.mcpChanges.Notify()
	h.linksChanged(ctx)
	h.todosChanged(ctx)
	if todoID != "" {
		h.superviseLinkedTodo(ctx, todoID)
	}
}
func (h treeHost) UpdateNodeTodo(ctx context.Context, previous string, write func() (proto.SessionTreeNode, error)) (proto.SessionTreeNode, error) {
	st, persisted := h.taskLinkStore()
	return linksstore.UpdateNodeTodo(ctx, h, st, persisted, previous, write)
}

// applyTodoMembershipsLocked replaces complete projections with todos.mu held.
func (s *Service) applyTodoMembershipsLocked(snapshot map[string][]db.TodoAgentRow) {
	for key, owner := range s.todos.activeBySession {
		if _, affected := snapshot[owner]; affected {
			delete(s.todos.activeBySession, key)
		}
	}
	for taskID, agents := range snapshot {
		if task := s.todos.todos[taskID]; task != nil {
			old := task.Agents
			task.Agents = make([]TodoAgent, 0, len(agents))
			for _, a := range agents {
				agent := TodoAgent{MachineID: a.MachineID, SessionID: a.SessionID, LinkedAt: a.LinkedAt,
					ReleasedAt: a.ReleasedAt, DismissedAt: a.DismissedAt, Title: a.Title, Cwd: a.Cwd,
					Agent: a.Agent, StartError: a.StartError, Source: a.Source, Via: a.Via}
				for _, prior := range old {
					if prior.MachineID == a.MachineID && prior.SessionID == a.SessionID && prior.LinkedAt.Truncate(time.Microsecond).Equal(a.LinkedAt) {
						agent.resumeInvalidatedAt = prior.resumeInvalidatedAt
					}
				}
				task.Agents = append(task.Agents, agent)
				if a.ReleasedAt == nil && a.DismissedAt == nil && task.DoneAt == nil {
					s.todos.activeBySession[[2]string{a.MachineID, a.SessionID}] = taskID
				}
			}
		}
	}
}
