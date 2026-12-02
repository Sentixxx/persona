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

const maxTaskLinkBody = 64 << 10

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
	attributes, err := taskLinkAttributes(in)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	ctx, now := r.Context(), time.Now().UTC()
	var row db.TaskLinkRow
	if r.Method == http.MethodPost {
		kind, ref := strings.TrimSpace(string(in.Kind)), strings.TrimSpace(in.ExternalRef)
		if in.ID != "" || kind == "" || ref == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("kind and external_ref are required for a new link"))
			return
		}
		if kind == personalTodoLinkKind {
			writeDelegationLinkConflict(w)
			return
		}
		row, err = st.CreateLink(ctx, db.TaskLinkRow{
			ID: "link_" + randomHex(8), TaskID: id, Kind: kind, ExternalRef: ref,
			TaskLinkAttributes: attributes, CreatedAt: now, UpdatedAt: now,
		})
	} else {
		current, ok := taskLinkForWrite(w, ctx, st, id, string(in.ID))
		if !ok {
			return
		}
		if (in.Kind != "" && string(in.Kind) != current.Kind) || (in.ExternalRef != "" && in.ExternalRef != current.ExternalRef) {
			apierr.Write(w, http.StatusBadRequest, errors.New("a link's kind and external_ref cannot change"))
			return
		}
		attributes.SourceExtension = current.SourceExtension
		row, err = st.UpdateLink(ctx, id, current.ID, attributes, now)
	}
	if err != nil {
		writeTaskLinkError(w, err)
		return
	}
	s.todosChanged(ctx)
	apierr.WriteJSON(w, assistantwire.TaskLinkReply{Link: taskLinkRecord(row)})
}

func (s *Service) removeTaskLink(w http.ResponseWriter, r *http.Request) {
	st, id, ok := s.taskLinksForRequest(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	row, ok := taskLinkForWrite(w, ctx, st, id, r.URL.Query().Get("id"))
	if !ok {
		return
	}
	if err := st.DeleteLink(ctx, id, row.ID); err != nil {
		writeTaskLinkError(w, err)
		return
	}
	s.todosChanged(ctx)
	apierr.WriteJSON(w, assistantwire.TaskWriteOK{OK: true})
}

func taskLinkForWrite(w http.ResponseWriter, ctx context.Context, st db.TaskLinkStore, taskID, id string) (db.TaskLinkRow, bool) {
	if strings.TrimSpace(id) == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("link id is required"))
		return db.TaskLinkRow{}, false
	}
	row, err := st.GetLink(ctx, id)
	switch {
	case err != nil:
		writeTaskLinkError(w, err)
	case row.TaskID != taskID:
		writeTaskLinkError(w, pgx.ErrNoRows)
	case row.Kind == personalTodoLinkKind:
		writeDelegationLinkConflict(w)
	default:
		return row, true
	}
	return db.TaskLinkRow{}, false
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

func writeDelegationLinkConflict(w http.ResponseWriter) {
	apierr.WriteCode(w, http.StatusConflict, "task_link_managed", errors.New("a personal delegation owns this link"))
}

func writeTaskLinkError(w http.ResponseWriter, err error) {
	var pgErr *pgconn.PgError
	switch {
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
