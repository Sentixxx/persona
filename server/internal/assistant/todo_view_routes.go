package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistant/task/evidence/evidencestore"
	"github.com/nwverse/persona/server/internal/assistant/todo/duegroups/duegroupsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The To-dos view on the wire (#10226, docs/assistant/todo-status-sop.md "The hub's view"): every row of
// GET /api/v1/todos carries its view and the list its counts, GET /api/v1/todos/{id} answers one row the same way, and
// GET /api/v1/todos/places the sidebar's places. Each read works the view out once, over the whole list, through the
// adapter (todo_projection.go). A single item's read uses the same placement and its indexed neighborhood.
// Rank orders rows within a list. Every time in a view is absolute, so the same state gives
// the same bytes and the list's ETag (#9590) holds while nothing changes. The manager names CapabilityTodoView and
// CapabilityTodoPlaces in its hello; the hub adds the counts and places of several managers up.

// todosList is GET /api/v1/todos's answer: the rows, each with its view, the list's counts, optional todos_v2 shared
// blockers and board projection, and the cursor for closed rows beyond the bounded default window. Each row also
// carries its effective project. The project query narrows rows before pagination while counts and board stay global.
type todosList struct {
	NextBoundary *time.Time `json:"next_boundary,omitempty"`
	assistantwire.TodoReadMetadata
	assistantwire.TodoBoardRead
	assistantwire.TodoClosedWindow
	Todos  []listedTodo             `json:"todos"`
	Counts assistantwire.TodoCounts `json:"counts"`
	// Partial: an extension's list left out a to-do it cannot be told about yet (todoUntold), which is not one that
	// was deleted: read the list again later (#12216). Never on a device's list.
	Partial bool `json:"partial,omitempty"`
}

// listedTodos are the to-dos as GET /api/v1/todos lists them, newest created first: each formatted, with its decision
// review, its ask while one waits (todo_ask.go) and, while open and nobody works on it, why (tasks_orphan.go); with
// briefs also what was asked and who carried it (task_brief.go), which the view does not read. Without views: viewed
// adds them. An error when the to-dos or their decision reviews cannot be read. Optional effective-project reads
// degrade to stored attachments, with a counter and log, so they never make the base list unavailable.
func (s *Service) listedTodos(ctx context.Context, briefs bool) ([]listedTodo, error) {
	return s.listedTodosOf(ctx, briefs, nil)
}

// listedTodosOf is listedTodos of the to-dos whose ids are in ids alone; nil is every to-do.
func (s *Service) listedTodosOf(ctx context.Context, briefs bool, ids map[string]bool) ([]listedTodo, error) {
	return s.collectTodoRows(ctx, briefs, ids, s.location(ctx))
}

func (s *Service) collectTodoRows(ctx context.Context, briefs bool, ids map[string]bool, loc *time.Location) ([]listedTodo, error) {
	return s.collectTodoReadRows(ctx, briefs, true, ids, loc)
}

func (s *Service) collectTodoReadRows(ctx context.Context, briefs, resultReports bool, ids map[string]bool, loc *time.Location) ([]listedTodo, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, err
	}
	s.todos.mu.RLock()
	var list []listedTodo
	if ids == nil {
		list = make([]listedTodo, 0, len(s.todos.todos))
		for _, t := range s.todos.todos {
			list = append(list, listedTodo{Todo: formatTodo(copyTodoLocked(t))})
		}
	} else {
		list = make([]listedTodo, 0, len(ids))
		for id := range ids {
			if t := s.todos.todos[id]; t != nil {
				list = append(list, listedTodo{Todo: formatTodo(copyTodoLocked(t))})
			}
		}
	}
	s.todos.mu.RUnlock()
	proofIDs := make([]string, 0, len(list))
	for _, t := range list {
		proofIDs = append(proofIDs, t.ID)
	}
	observations, err := evidencestore.Observations(ctx, s.store(), proofIDs)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Supervision != nil {
			list[i].Supervision.Criteria = evidencestore.ProjectTask(list[i].ID, list[i].Supervision.Criteria, observations)
		}
	}
	effective := projects.ReadTodoProjects(ctx, s.projects(), list, func(t listedTodo) (string, string, string) { return t.ID, t.Project, t.DirectionID })
	now := s.todoViewNow()
	for i := range list {
		due := duegroupsadapt.Read(duegroupsadapt.Record{DueAt: list[i].DueAt, DueDate: list[i].DueDate, Now: now, Zone: loc})
		list[i].DueGroup, list[i].dueBoundary = due.Group, due.NextBoundary
		list[i].EffectiveProjectID = effective[list[i].ID]
	}
	if err := s.listDecisionReviews(ctx, list); err != nil {
		return nil, err
	}
	asks := s.todoAsksInZone(ctx, loc, ids) // once the todos are let go: it reads them itself
	var links briefLinks
	if briefs {
		links = s.briefLinksNow() // every lineage below is read from these, not from all the links each time
	}
	plans := make(map[string]*TaskPlan)
	for i := range list {
		piece := &list[i]
		if resultReports {
			piece.ResultReport = s.taskResultReport(ctx, piece.Todo)
		}
		if piece.PartOf != "" {
			if root, ok := s.todoNow(piece.PartOf); ok && root.RequireAcceptedAfter {
				task := PlanTask{TodoID: piece.ID, RequestGate: root.ID}
				if piece.PlanID != "" {
					plan, cached := plans[piece.PlanID]
					if !cached {
						var err error
						plan, err = s.loadPlan(ctx, piece.PlanID)
						if err != nil && !errors.Is(err, errPlanNotFound) {
							return nil, err
						}
						plans[piece.PlanID] = plan
					}
					if plan != nil && plan.State == planStarted {
						for _, pt := range plan.Tasks {
							if pt.TodoID == piece.ID && pt.RequestGate == root.ID && pt.OwnerStarted {
								task.After = pt.After
								break
							}
						}
					}
				}
				blockers := s.requestBlockers(ctx, task)
				// An empty array tells clients this piece passed the manager's gate.
				piece.PrerequisiteBlockers = append([]string{}, blockers...)
			}
		}
		if briefs {
			list[i].Todo = s.withBriefFrom(list[i].Todo, links)
		}
		if a, ok := asks[list[i].ID]; ok {
			list[i].Ask = &a
		}
		if o, ok := s.orphanOf(list[i].ID); ok && list[i].DoneAt == nil {
			list[i].Orphaned = &o
		}
	}
	// Newest first; equal times by id, so unchanged state is the same bytes whatever order the map gave (the ETag).
	slices.SortFunc(list, func(a, b listedTodo) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), strings.Compare(a.ID, b.ID))
	})
	return list, nil
}

// viewed gives every row of list its view at now and answers the list's projection.
func (s *Service) viewed(ctx context.Context, list []listedTodo, now time.Time) todoProjection {
	cfg, _ := s.settingsLastGood(ctx)
	return s.viewedWithSettings(ctx, list, now, cfg)
}

func (s *Service) viewedWithSettings(ctx context.Context, list []listedTodo, now time.Time, cfg Settings) todoProjection {
	p := s.projectTodoRows(ctx, list, now, nil, cfg, false)
	applyTodoProjection(list, p)
	return p
}

func applyTodoProjection(list []listedTodo, p todoProjection) {
	if p.err != nil {
		return
	}
	for i := range list {
		list[i].View = &p.views[i]
		list[i].Wait = p.waits[i]
		list[i].stateSection = p.sections[i]
		list[i].PrimaryWait = p.primaryWaits[i]
		list[i].taskGateWait = p.taskGateWaits[list[i].ID]
	}
}

func (s *Service) todosViewed(ctx context.Context, briefs bool) ([]listedTodo, todoProjection, error) {
	snapshot, err := s.readTodoList(ctx, briefs)
	return snapshot.rows, snapshot.projection, err
}

type todoListSnapshot struct {
	rows       []listedTodo
	projection todoProjection
	settings   Settings
}

// readTodoList collects and projects every to-do with one settings snapshot. Keep those settings with the rows for
// the board and revision. What each row is filed under is held against what the apps were told (todoViewsSeen).
func (s *Service) readTodoList(ctx context.Context, briefs bool) (todoListSnapshot, error) {
	gen := s.todoViewGen() // before the to-dos are read: a push from then on makes these views old
	cfg, _ := s.settingsLastGood(ctx)
	list, err := s.collectTodoRows(ctx, briefs, nil, zoneOf(cfg.Timezone))
	if err != nil {
		return todoListSnapshot{}, err
	}
	p := s.viewedWithSettings(ctx, list, s.todoViewNow(), cfg)
	if p.err != nil {
		return todoListSnapshot{}, p.err
	}
	if s.todoViewsSeen(gen, p, nil) {
		s.todoViewDiffers()
	}
	s.todosCounted(gen, p) // the counts view's to-dos (counts_view.go)
	return todoListSnapshot{rows: list, projection: p, settings: cfg}, nil
}

// todoItem is GET /api/v1/todos/{id}'s answer: the to-do's row, and beside it the paper's rounds, results and recap
// (todo_timeline.go, #10465), plus the latest auditable context handoff when present (#12980).
type todoItem struct {
	Todo json.RawMessage `json:"todo"`
	assistantwire.TodoItemDetail
	Handoff *TodoContextHandoff `json:"handoff,omitempty"`
}

// viewedTodo is to-do id as GET /api/v1/todos/{id} answers it: its row as the list has it, with its view and its
// brief; false when there is none.
func (s *Service) viewedTodo(ctx context.Context, id string) (listedTodo, bool, error) {
	t, _, found, err := s.viewedTodoRuns(ctx, id, false)
	return t, found, err
}

// viewedTodoRuns is viewedTodo with the sessions of the to-do's active runs as its view read them (todoFactsOf),
// which its timeline reads rather than ask the computers again (todo_timeline.go).
func (s *Service) viewedTodoRuns(ctx context.Context, id string, extension bool) (listedTodo, []proto.Session, bool, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return listedTodo{}, nil, false, err
	}
	cfg, _ := s.settingsLastGood(ctx)
	ids, hierarchy := s.todoDetailNeighborhood(id, cfg.todosV2On())
	if ids == nil {
		return listedTodo{}, nil, false, nil
	}
	list, err := s.collectTodoRows(ctx, false, ids, zoneOf(cfg.Timezone))
	if err != nil {
		return listedTodo{}, nil, false, err
	}
	i := slices.IndexFunc(list, func(t listedTodo) bool { return t.ID == id })
	if i == -1 {
		return listedTodo{}, nil, false, nil
	}
	p := s.projectTodoRows(ctx, list, s.todoViewNow(), s.todoSupersededFor(list), cfg, true)
	if p.err != nil {
		return listedTodo{}, nil, false, p.err
	}
	applyTodoProjection(list, p)
	t := list[i]
	t.View.Rank = 0 // A detail response is a one-item list for ordering purposes.
	if cfg.todosV2On() {
		if extension {
			// Direction and parent labels use only visible hierarchy rows.
			visible, _, err := s.extensionRows(ctx, hierarchy, p)
			if err != nil {
				return listedTodo{}, nil, false, err
			}
			hierarchy = visible
		} else {
			populateTodoParentTitles(hierarchy)
		}
		s.populateTodoEffectiveDirections(hierarchy, s.todoDirectionLabels(ctx, cfg))
		if j := slices.IndexFunc(hierarchy, func(t listedTodo) bool { return t.ID == id }); j >= 0 {
			row := hierarchy[j]
			t.ParentTitle = row.ParentTitle
			t.EffectiveDirectionID, t.EffectiveDirectionName = row.EffectiveDirectionID, row.EffectiveDirectionName
		}
	}
	t.Todo = s.withBrief(t.Todo)
	return t, p.facts[i].Sessions, true, nil
}

// todoDetailNeighborhood looks up the target and direct hierarchy. Sibling metadata participates only in
// legacy umbrella direction inheritance. The siblings' execution facts and sessions are never projected.
func (s *Service) todoDetailNeighborhood(id string, directions bool) (map[string]bool, []listedTodo) {
	b := &s.todos
	b.mu.RLock()
	defer b.mu.RUnlock()
	t := b.todos[id]
	if t == nil {
		return nil, nil
	}
	ids := map[string]bool{id: true}
	for child := range b.childrenByTodo[id] {
		ids[child] = true
	}
	if t.PartOf != "" && t.PartOf != id && b.todos[t.PartOf] != nil {
		ids[t.PartOf] = true
	}
	if !directions {
		return ids, nil
	}
	hierarchy := make([]listedTodo, 0, len(ids))
	for member := range ids {
		hierarchy = append(hierarchy, listedTodo{Todo: copyTodoLocked(b.todos[member])})
	}
	if !t.directionStored && t.DirectionID == "" {
		for sibling := range b.childrenByTodo[t.PartOf] {
			if !ids[sibling] {
				hierarchy = append(hierarchy, listedTodo{Todo: copyTodoLocked(b.todos[sibling])})
			}
		}
	}
	return ids, hierarchy
}

func (s *Service) todoViewRoutes() {
	// GET /api/v1/todos/{id}: one to-do as GET /api/v1/todos lists it, its view included, and what the paper shows of
	// its history (todoItemDetail; an extension's token as todoTimelineOf reads it) → {"todo": row, "rounds",
	// "rounds_total", "recap"?, "results"?}; an unknown id 404 todo_not_found, as is one an extension is not shown
	// (todoScoped).
	s.handle("GET /api/v1/todos/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := s.ensureTodosLoaded(r.Context()); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
			return
		}
		s.todos.mu.RLock()
		_, known := s.todos.todos[id]
		s.todos.mu.RUnlock()
		if !known {
			apierr.WriteCode(w, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found"))
			return
		}
		if f := s.todoItemCopyHook; f != nil {
			f(id)
		}
		ext := r.Header.Get(RoleHeader) == roleExtension
		t, sessions, found, err := s.viewedTodoRuns(r.Context(), id, ext)
		switch {
		case err != nil:
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		case !found: // deleted meanwhile
			apierr.WriteCode(w, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found"))
		default:
			raw, err := json.Marshal(t)
			if err != nil {
				apierr.Write(w, http.StatusInternalServerError, err)
				return
			}
			// Its runs' sessions as its view read them: the timeline asks no computer again.
			item := todoItem{Todo: raw, TodoItemDetail: s.todoItemDetail(r.Context(), t.Todo, raw, sessions, ext)}
			if ext && !s.extensionTodoAllowed(r.Context(), w, id, &t.Todo, sessionsReadMap(sessions)) {
				return
			}
			if !ext {
				item.Handoff = s.latestTodoContextHandoff(r.Context(), t.ID)
			}
			apierr.WriteJSON(w, item)
		}
	})
	// GET /api/v1/todos/places: the To-dos sidebar's places with the list's counts (assistantwire.TodoPlaces).
	s.handle("GET /api/v1/todos/places", func(w http.ResponseWriter, r *http.Request) {
		_, p, err := s.todosViewed(r.Context(), false)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
			return
		}
		apierr.WriteJSON(w, s.todoPlaces(r.Context(), p))
	})
}

// nextDueBoundary combines only the rows returned by this list or page.
func nextDueBoundary(rows []listedTodo) *time.Time {
	var timing assistantwire.TodoDueRead
	for _, row := range rows {
		timing = duegroupsadapt.Earliest(timing, assistantwire.TodoDueRead{NextBoundary: row.dueBoundary})
	}
	return timing.NextBoundary
}
