package assistant

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/apierr"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (s *Service) taskReadRoutes() {
	routes.Register(s.handle, s.tasksKernelEnabled, s.readTaskList, s.readTaskRevision, s.readTaskDetail, s.readTaskTimeline, s.todoImageHandler(writeTaskNotFound))
}

func (s *Service) tasksKernelEnabled(ctx context.Context) bool {
	cfg, _ := s.settingsLastGood(ctx)
	return cfg.tasksKernelOn()
}

func (s *Service) taskManagerID() assistantwire.TaskManagerID {
	return assistantwire.TaskManagerID(cmp.Or(s.id, assistantwire.AssistantID))
}

func (s *Service) readTaskList(w http.ResponseWriter, r *http.Request) {
	page, err := assistantwire.ReadTaskPage(r.URL.Query())
	if err != nil {
		apierr.WriteCode(w, http.StatusBadRequest, assistantwire.TaskPageErrorCode(err), err)
		return
	}
	ctx := r.Context()
	cfg, _ := s.settingsLastGood(ctx)
	gen, writes := s.todoViewGen(), s.trevision.writes.Load()
	rows, err := s.collectTodoReadRows(ctx, false, false, nil, zoneOf(cfg.Timezone))
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return
	}
	p := s.projectTodoReads(ctx, rows, s.todoViewNow(), nil, cfg, false, false)
	if p.err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return
	}
	applyTodoProjection(rows, p)
	var revision string
	if r.Header.Get(RoleHeader) == roleExtension {
		var partial bool
		rows, partial, err = s.extensionRows(ctx, rows, p)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
			return
		}
		if partial {
			writeTodoUntold(w)
			return
		}
	} else {
		if s.todoViewsSeen(gen, p, nil) {
			s.todoViewDiffers()
		}
		revision = s.taskListRevision(cfg, p, writes)
	}
	tasks := make([]assistantwire.TaskSummary, 0, len(rows))
	counts := assistantwire.TaskListCounts{}
	for _, row := range rows {
		summary := s.taskSummary(row)
		tasks = append(tasks, summary)
		taskview.Count(&counts, summary.Phase, *row.View, row.Quiet)
	}
	tasks, next := page.Slice(tasks, false)
	routes.List(w, r, assistantwire.TaskList{Tasks: tasks, Counts: counts, NextCursor: next}, revision)
}

func (s *Service) taskSummary(row listedTodo) assistantwire.TaskSummary {
	return taskview.Summary(s.taskManagerID(), assistantwire.TaskID(row.ID), assistantwire.TaskTitle(row.Title),
		row.UpdatedAt, *row.View, row.stateSection, row.Wait, row.PrimaryWait != nil && row.PrimaryWait.BlockerID != "", row.taskGateWait)
}

// With the legacy view disabled, persisted gates supply a Core wait for rows
// that the shared projection would otherwise place in the idle section.
func (s *Service) readTaskGateWaits(ctx context.Context, p todoProjection) map[string]*assistantwire.CoreTaskWait {
	st := s.todoBlockerDB()
	if st == nil {
		return nil
	}
	var ids []string
	for i, fact := range p.facts {
		if p.views[i].Section == assistantwire.TodoListSectionTodo {
			ids = append(ids, fact.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	edges, err := st.ListTodoReadinessBlockers(ctx, ids)
	waits := make(map[string]*assistantwire.CoreTaskWait)
	if err != nil {
		s.logf("task projection: read prerequisites: %v", err)
		checking := &assistantwire.CoreTaskWait{Kind: assistantwire.TaskWaitKindExternal,
			Reason: assistantwire.TaskWaitReason(s.checkingTodoPrerequisites(ctx).WaitingOn)}
		for _, id := range ids {
			waits[id] = checking
		}
		return waits
	}
	dependency := &assistantwire.CoreTaskWait{Kind: assistantwire.TaskWaitKindDependency}
	for _, edge := range edges {
		if edge.State == db.TodoBlockerStateActive {
			waits[edge.TodoID] = dependency
		}
	}
	return waits
}

// The revision shares the write counter and the existing live and clock-driven
// view checks. Each row contributes a digest of the actual Core summary and
// count inputs so a wait can change without changing the legacy view class.
func (s *Service) taskFingerprint(p todoProjection, i int) [32]byte {
	f, v := p.facts[i], p.views[i]
	task := taskview.Summary(s.taskManagerID(), assistantwire.TaskID(f.ID), assistantwire.TaskTitle(f.Title),
		f.UpdatedAt, v, p.sections[i], p.waits[i], p.primaryWaits[i] != nil && p.primaryWaits[i].BlockerID != "", p.taskGateWaits[f.ID])
	var counts assistantwire.TaskListCounts
	taskview.Count(&counts, task.Phase, v, f.Quiet)
	raw, _ := json.Marshal(struct {
		assistantwire.TaskSummary
		assistantwire.TaskListCounts
	}{task, counts})
	return sha256.Sum256(raw)
}

func (s *Service) taskRevision(cfg Settings, writes uint64, views [][32]byte, stale bool) string {
	slices.SortFunc(views, func(a, b [32]byte) int { return bytes.Compare(a[:], b[:]) })
	meta, _ := json.Marshal(struct {
		Instance string
		Writes   uint64
		Settings todoRevisionPrefs
		Stale    bool
	}{s.trevision.id(), writes, todoRevisionPrefsOf(cfg), stale})
	digest := sha256.New()
	digest.Write(meta)
	for _, row := range views {
		digest.Write(row[:])
	}
	return `W/"tr-task-v1-` + hex.EncodeToString(digest.Sum(nil)[:16]) + `"`
}

func (s *Service) currentTaskRevision(cfg Settings) string {
	b := &s.tview
	b.mu.Lock()
	writes := s.trevision.writes.Load()
	views := make([][32]byte, 0, len(b.listed))
	stale := b.listed == nil || len(b.machines) != 0 || b.rechecking
	for _, row := range b.listed {
		views = append(views, row.task)
	}
	now := b.clock()
	for _, at := range b.next {
		if !now.Before(at) {
			stale = true
			break
		}
	}
	b.mu.Unlock()
	return s.taskRevision(cfg, writes, views, stale)
}

func (s *Service) taskListRevision(cfg Settings, p todoProjection, writes uint64) string {
	if writes != s.trevision.writes.Load() {
		return ""
	}
	views := make([][32]byte, len(p.facts))
	for i := range p.facts {
		views[i] = s.taskFingerprint(p, i)
	}
	tag := s.taskRevision(cfg, writes, views, false)
	if tag == s.currentTaskRevision(cfg) && writes == s.trevision.writes.Load() {
		return tag
	}
	return ""
}

func (s *Service) readTaskRevision(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(RoleHeader) == roleExtension {
		apierr.WriteCode(w, http.StatusConflict, assistantwire.CodeTaskRevisionUnavailable, i18n.Err("assistant-task_reads.revision_unavailable"))
		return
	}
	cfg, _ := s.settingsLastGood(r.Context())
	routes.Revision(w, r, s.currentTaskRevision(cfg))
}
