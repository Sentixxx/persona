package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// personalTodoLinkKind is the task link kind upstream's opt-in Personal To-dos module writes for an Agent task delegated
// from a personal item. The module is not built here; the kind stays known so links written elsewhere still read.
const personalTodoLinkKind = "personal_todo"

const maxTaskLinkBody = 64 << 10

var errTaskLinkManaged = errors.New("a personal delegation owns this link")

type taskLinkInputError struct{ error }

func (s *Service) taskLinkRoutes() {
	s.handleTask(assistantwire.RouteTaskListLinks, s.getTaskLinks)
	s.handleTask(assistantwire.RouteTaskAddLink, s.writeTaskLink)
	s.handleTask(assistantwire.RouteTaskUpdateLink, s.writeTaskLink)
	s.handleTask(assistantwire.RouteTaskRemoveLink, s.removeTaskLink)
}

func (s *Service) taskLinkStore() (db.TaskLinkStore, bool) {
	if st, ok := s.store().(interface{ TaskLinks() db.TaskLinkStore }); ok {
		return st.TaskLinks(), true
	}
	return db.TaskLinkStore{}, false
}

func (s *Service) taskLinksForRequest(w http.ResponseWriter, r *http.Request) (db.TaskLinkStore, string, bool) {
	id, ok := s.ownerTaskID(w, r)
	if !ok {
		return db.TaskLinkStore{}, "", false
	}
	st, ok := s.taskLinkStore()
	if !ok {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
	}
	return st, id, ok
}

func taskLinkRecord(l db.TaskLinkRow) assistantwire.TaskLinkRecord {
	return assistantwire.TaskLinkRecord{
		ID: assistantwire.TaskLinkID(l.ID), Kind: assistantwire.TaskLinkKind(l.Kind), ExternalRef: l.ExternalRef, SourceExtension: l.SourceExtension,
		Role: assistantwire.TaskLinkRole(l.Role.String()), DeliveryState: assistantwire.TaskLinkDeliveryState(l.DeliveryState), Label: l.Label, URL: l.URL,
		Meta: assistantwire.TaskLinkMetadata(l.MetaJSON), CreatedAt: l.CreatedAt, UpdatedAt: l.UpdatedAt,
	}
}

func listTaskLinkRecords(ctx context.Context, st db.TaskLinkStore, id string) ([]assistantwire.TaskLinkRecord, error) {
	rows, err := st.ListForTask(ctx, id, nil)
	if err != nil {
		return nil, err
	}
	links := make([]assistantwire.TaskLinkRecord, 0, len(rows))
	for _, row := range rows {
		links = append(links, taskLinkRecord(row))
	}
	return links, nil
}

func (s *Service) getTaskLinks(w http.ResponseWriter, r *http.Request) {
	st, id, ok := s.taskLinksForRequest(w, r)
	if !ok {
		return
	}
	links, err := listTaskLinkRecords(r.Context(), st, id)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return
	}
	apierr.WriteJSON(w, assistantwire.TaskLinksReply{Links: links})
}

func (s *Service) writeTaskLink(w http.ResponseWriter, r *http.Request) {
	st, id, ok := s.taskLinksForRequest(w, r)
	if !ok {
		return
	}
	var in assistantwire.TaskLinkInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTaskLinkBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeBodyErr(w, err, err)
		return
	}
	row, err := s.saveTaskLink(r.Context(), st, id, in, r.Method == http.MethodPost)
	if err != nil {
		writeTaskLinkError(w, err)
		return
	}
	apierr.WriteJSON(w, assistantwire.TaskLinkReply{Link: taskLinkRecord(row)})
}

func (s *Service) saveTaskLink(ctx context.Context, st db.TaskLinkStore, id string, in assistantwire.TaskLinkInput, create bool) (db.TaskLinkRow, error) {
	attributes, err := taskLinkAttributes(in)
	if err != nil {
		return db.TaskLinkRow{}, taskLinkInputError{err}
	}
	now := time.Now().UTC()
	var row db.TaskLinkRow
	if create {
		kind, ref := strings.TrimSpace(string(in.Kind)), strings.TrimSpace(in.ExternalRef)
		if in.ID != "" || kind == "" || ref == "" {
			return db.TaskLinkRow{}, taskLinkInputError{errors.New("kind and external_ref are required for a new link")}
		}
		if kind == personalTodoLinkKind {
			return db.TaskLinkRow{}, errTaskLinkManaged
		}
		row, err = st.CreateLink(ctx, db.TaskLinkRow{
			ID: "link_" + randomHex(8), TaskID: id, Kind: kind, ExternalRef: ref,
			TaskLinkAttributes: attributes, CreatedAt: now, UpdatedAt: now,
		})
	} else {
		current, lookupErr := taskLinkForWrite(ctx, st, id, string(in.ID))
		if lookupErr != nil {
			return db.TaskLinkRow{}, lookupErr
		}
		if (in.Kind != "" && string(in.Kind) != current.Kind) || (in.ExternalRef != "" && in.ExternalRef != current.ExternalRef) {
			return db.TaskLinkRow{}, taskLinkInputError{errors.New("a link's kind and external_ref cannot change")}
		}
		attributes.SourceExtension = current.SourceExtension
		row, err = st.UpdateLink(ctx, id, current.ID, attributes, now)
	}
	if err == nil {
		s.todosChanged(ctx)
		s.queueProjectTodo(id)
		s.queueProjectTaskLink(row)
	}
	return row, err
}

func (s *Service) removeTaskLink(w http.ResponseWriter, r *http.Request) {
	st, id, ok := s.taskLinksForRequest(w, r)
	if !ok {
		return
	}
	if err := s.deleteTaskLink(r.Context(), st, id, r.URL.Query().Get("id")); err != nil {
		writeTaskLinkError(w, err)
		return
	}
	apierr.WriteJSON(w, assistantwire.TaskWriteOK{OK: true})
}

func (s *Service) deleteTaskLink(ctx context.Context, st db.TaskLinkStore, taskID, linkID string) error {
	row, err := taskLinkForWrite(ctx, st, taskID, linkID)
	if err != nil {
		return err
	}
	if err := st.DeleteLink(ctx, taskID, row.ID); err != nil {
		return err
	}
	s.todosChanged(ctx)
	s.queueProjectTodo(taskID)
	s.queueProjectTaskLink(row)
	return nil
}

func taskLinkForWrite(ctx context.Context, st db.TaskLinkStore, taskID, id string) (db.TaskLinkRow, error) {
	if strings.TrimSpace(id) == "" {
		return db.TaskLinkRow{}, taskLinkInputError{errors.New("link id is required")}
	}
	row, err := st.GetLink(ctx, id)
	switch {
	case err != nil:
		return db.TaskLinkRow{}, err
	case row.TaskID != taskID:
		return db.TaskLinkRow{}, pgx.ErrNoRows
	case row.Kind == personalTodoLinkKind:
		return db.TaskLinkRow{}, errTaskLinkManaged
	default:
		return row, nil
	}
}

func taskLinkAttributes(in assistantwire.TaskLinkInput) (db.TaskLinkAttributes, error) {
	var role db.TaskLinkRole
	switch in.Role {
	case "", assistantwire.TaskLinkRoleReference:
		role = db.TaskLinkReference()
	case assistantwire.TaskLinkRoleContext:
		role = db.TaskLinkContext()
	case assistantwire.TaskLinkRoleDelivery:
		role = db.TaskLinkDelivery()
	default:
		return db.TaskLinkAttributes{}, db.ErrInvalidTaskLinkRole
	}
	if in.DeliveryState != "" && role != db.TaskLinkDelivery() {
		return db.TaskLinkAttributes{}, errors.New("delivery_state requires a delivery link")
	}
	if in.URL != "" {
		u, err := url.Parse(in.URL)
		if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return db.TaskLinkAttributes{}, errors.New("url must be an absolute HTTP(S) URL")
		}
	}
	return db.TaskLinkAttributes{
		Role: role, DeliveryState: string(in.DeliveryState), Label: in.Label, URL: in.URL, MetaJSON: json.RawMessage(in.Meta),
	}, nil
}

func writeTaskLinkError(w http.ResponseWriter, err error) {
	var pgErr *pgconn.PgError
	var inputErr taskLinkInputError
	switch {
	case errors.As(err, &inputErr):
		apierr.Write(w, http.StatusBadRequest, err)
	case errors.Is(err, errTaskLinkManaged):
		apierr.WriteCode(w, http.StatusConflict, "task_link_managed", err)
	case errors.Is(err, pgx.ErrNoRows):
		apierr.WriteCode(w, http.StatusNotFound, "task_link_not_found", errors.New("task link not found"))
	case errors.As(err, &pgErr) && pgErr.Code == "23505":
		apierr.WriteCode(w, http.StatusConflict, "task_link_exists", errors.New("the task already has this link"))
	case pgErr != nil && pgErr.Code == "23503":
		writeTaskNotFound(w)
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}
