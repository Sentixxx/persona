package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type taskDetails struct {
	Task      taskDetailRow              `json:"task"`
	Criteria  []BriefCriterion           `json:"criteria"`
	Rounds    []assistantwire.TodoRound  `json:"rounds"`
	Results   []assistantwire.TodoResult `json:"results,omitempty"`
	Recap     *assistantwire.TodoRecap   `json:"recap,omitempty"`
	Decisions []db.TodoDecisionRow       `json:"decisions"`
	Links     []taskReadLink             `json:"links,omitempty"`
	Gates     []taskReadGate             `json:"gates,omitempty"`
	Handoffs  []TodoContextHandoff       `json:"handoffs,omitempty"`
}

type taskDetailRow struct {
	assistantwire.TaskSummary
	Notes           string                         `json:"notes"`
	CreatedAt       time.Time                      `json:"created_at"`
	Origin          string                         `json:"origin,omitempty"`
	PlanID          string                         `json:"plan_id,omitempty"`
	DoneAt          *time.Time                     `json:"done_at"`
	DoneBy          string                         `json:"done_by,omitempty"`
	DoneReason      string                         `json:"done_reason,omitempty"`
	CancelledAt     *time.Time                     `json:"cancelled_at,omitempty"`
	CancelledReason string                         `json:"cancelled_reason,omitempty"`
	ReopenedAt      *time.Time                     `json:"reopened_at,omitempty"`
	SeenAt          *time.Time                     `json:"seen_at,omitempty"`
	StartError      string                         `json:"start_error,omitempty"`
	Quiet           bool                           `json:"quiet"`
	Agents          []TodoAgent                    `json:"agents"`
	Images          []TodoImage                    `json:"images,omitempty"`
	Brief           *TaskBrief                     `json:"brief,omitempty"`
	Supervision     *Supervision                   `json:"supervision,omitempty"`
	Ask             *todoAsk                       `json:"ask,omitempty"`
	Delivery        *TodoDelivery                  `json:"delivery,omitempty"`
	Check           *TodoCheck                     `json:"check,omitempty"`
	ResultReport    *taskResultReport              `json:"result_report,omitempty"`
	RuntimePhase    assistantwire.TaskPhase        `json:"runtime_phase,omitempty"`
	WaitState       *assistantwire.TaskWaitState   `json:"wait_state,omitempty"`
	ExternalRun     *assistantwire.TaskExternalRun `json:"external_run,omitempty"`
}

type taskReadLink struct {
	ID              assistantwire.TaskLinkID            `json:"id"`
	Kind            assistantwire.TaskLinkKind          `json:"kind"` // Open: external link providers can introduce new kinds.
	ExternalRef     string                              `json:"external_ref"`
	SourceExtension string                              `json:"source_extension,omitempty"`
	Role            assistantwire.TaskLinkRole          `json:"role"`
	DeliveryState   assistantwire.TaskLinkDeliveryState `json:"delivery_state,omitempty"`
	Label           string                              `json:"label,omitempty"`
	URL             string                              `json:"url,omitempty"`
	Meta            json.RawMessage                     `json:"meta,omitempty"`
	CreatedAt       time.Time                           `json:"created_at"`
	UpdatedAt       time.Time                           `json:"updated_at"`
}

type taskReadGate struct {
	ID         assistantwire.TodoBlockerID    `json:"id"`
	Kind       assistantwire.TaskGateKind     `json:"kind"`
	Target     string                         `json:"target"`
	Condition  json.RawMessage                `json:"condition,omitempty"`
	State      assistantwire.TodoBlockerState `json:"state"`
	EdgeEpoch  int64                          `json:"edge_epoch"`
	CreatedAt  time.Time                      `json:"created_at"`
	UpdatedAt  time.Time                      `json:"updated_at"`
	ResolvedAt *time.Time                     `json:"resolved_at,omitempty"`
}

func writeTaskNotFound(w http.ResponseWriter) {
	apierr.WriteCode(w, http.StatusNotFound, assistantwire.CodeTaskNotFound, i18n.Err("assistant-task_reads.not_found"))
}

func (s *Service) extensionTaskAllowed(w http.ResponseWriter, r *http.Request, task Todo, sessions []proto.Session) bool {
	if r.Header.Get(RoleHeader) != roleExtension {
		return true
	}
	v, decided, err := s.extensionTodoVerdict(r.Context(), task.ID, &task, sessionsReadMap(sessions))
	return !writeTaskSubjectRefusal(w, v, decided, err, assistantwire.CodeTaskNotFound, i18n.Err("assistant-task_reads.not_found"))
}

func (s *Service) readTaskDetail(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("id")
	ext := r.Header.Get(RoleHeader) == roleExtension
	t, sessions, found, err := s.viewedTodoRuns(ctx, id, ext)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return
	}
	if !found {
		writeTaskNotFound(w)
		return
	}
	if !s.extensionTaskAllowed(w, r, t.Todo, sessions) {
		return
	}
	raw, err := json.Marshal(t)
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	history, decisions, err := s.readTodoHistory(ctx, raw, sessions, ext)
	if err != nil {
		s.logf("task %s: history: %v", id, err)
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return
	}
	result := taskDetails{
		Task: s.taskDetailRow(t, ext), Rounds: nonNilSlice(history.Rounds), Results: history.Results, Recap: history.Recap,
		Decisions: nonNilSlice(decisions), Criteria: []BriefCriterion{},
	}
	if t.Brief != nil {
		result.Criteria = nonNilSlice(briefCriteriaFrom(t.Todo, *t.Brief))
	} else if t.Supervision != nil {
		result.Criteria = nonNilSlice(briefCriteriaFrom(t.Todo, TaskBrief{Criteria: t.Supervision.DoneWhen}))
	}
	if fullRole(r) {
		if err := s.readTaskRecords(ctx, id, &result); err != nil {
			s.logf("task %s: attached records: %v", id, err)
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
			return
		}
	} else if !ext {
		if latest := s.latestTodoContextHandoff(ctx, id); latest != nil {
			result.Handoffs = []TodoContextHandoff{*latest}
		}
	}
	apierr.WriteJSON(w, result)
}

func (s *Service) taskDetailRow(t listedTodo, ext bool) taskDetailRow {
	row := taskDetailRow{
		TaskSummary: s.taskSummary(t), Notes: t.Notes, CreatedAt: t.CreatedAt, Origin: t.Origin, PlanID: t.PlanID, DoneAt: t.DoneAt,
		DoneBy: t.DoneBy, DoneReason: t.DoneReason, CancelledAt: t.CancelledAt, CancelledReason: t.CancelledReason,
		ReopenedAt: t.ReopenedAt, SeenAt: t.SeenAt, StartError: t.StartError, Quiet: t.Quiet,
		Agents: nonNilSlice(t.Agents), Brief: t.Brief, Supervision: t.Supervision, RuntimePhase: t.Phase, WaitState: t.WaitState,
		Ask: t.Ask, Delivery: t.Delivery, Check: t.Check, ResultReport: t.ResultReport, ExternalRun: taskview.ExternalRun(t.ExternalRun),
	}
	if !ext {
		row.Images = slices.Clone(t.Images)
		for i := range row.Images {
			row.Images[i].URL = "/api/v1/tasks/" + url.PathEscape(t.ID) + "/images/" + url.PathEscape(row.Images[i].ID) +
				"?" + url.Values{assistantwire.ManagerQuery: {row.Manager.String()}}.Encode()
		}
	}
	return row
}

func (s *Service) readTaskRecords(ctx context.Context, id string, out *taskDetails) error {
	if store, ok := s.store().(interface{ TaskLinks() db.TaskLinkStore }); ok {
		links, err := store.TaskLinks().ListForTask(ctx, id, nil)
		if err != nil {
			return err
		}
		for _, l := range links {
			out.Links = append(out.Links, taskReadLink{
				ID: assistantwire.TaskLinkID(l.ID), Kind: assistantwire.TaskLinkKind(l.Kind), ExternalRef: l.ExternalRef, SourceExtension: l.SourceExtension,
				Role: assistantwire.TaskLinkRole(l.Role.String()), DeliveryState: assistantwire.TaskLinkDeliveryState(l.DeliveryState), Label: l.Label, URL: l.URL,
				Meta: l.MetaJSON, CreatedAt: l.CreatedAt, UpdatedAt: l.UpdatedAt,
			})
		}
	}
	gates, err := s.listTodoBlockers(ctx, id)
	if err != nil {
		return err
	}
	for _, g := range gates {
		out.Gates = append(out.Gates, taskReadGate{
			ID: assistantwire.TodoBlockerID(g.ID), Kind: assistantwire.TaskGateKind(g.Kind), Target: g.TargetRef, Condition: json.RawMessage(g.ConditionJSON),
			State: assistantwire.TodoBlockerState(g.State), EdgeEpoch: g.EdgeEpoch, CreatedAt: g.CreatedAt,
			UpdatedAt: g.UpdatedAt, ResolvedAt: g.ResolvedAt,
		})
	}
	if s.todoHandoffDB() != nil {
		out.Handoffs, err = s.listTodoContextHandoffs(ctx, id)
	}
	return err
}
