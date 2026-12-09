package linksstore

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
	"github.com/nwverse/persona/server/internal/i18n"
)

// PersonalTodoLinkKind is owned by personal delegation, rather than generic edits.
// The optional personal to-do module writes it for delegated tasks. The module
// is not built here; the kind stays known so links written elsewhere still read.
const PersonalTodoLinkKind = "personal_todo"
const personalTodoLinkKind = PersonalTodoLinkKind

var errTaskLinkManaged = errors.New("a personal delegation owns this link")

type taskLinkInputError struct{ error }

// SaveLink validates and applies a generic task-link command.
func SaveLink(ctx context.Context, st db.TaskLinkStore, id string, in assistantwire.TaskLinkInput, create bool, newID string, now time.Time) (db.TaskLinkRow, error) {
	attributes, err := taskLinkAttributes(in)
	if err != nil {
		return db.TaskLinkRow{}, taskLinkInputError{err}
	}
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
			ID: newID, TaskID: id, Kind: kind, ExternalRef: ref,
			TaskLinkAttributes: attributes, CreatedAt: now, UpdatedAt: now,
		})
	} else {
		current, lookupErr := ForWrite(ctx, st, id, string(in.ID))
		if lookupErr != nil {
			return db.TaskLinkRow{}, lookupErr
		}
		if (in.Kind != "" && string(in.Kind) != current.Kind) || (in.ExternalRef != "" && in.ExternalRef != current.ExternalRef) {
			return db.TaskLinkRow{}, taskLinkInputError{errors.New("a link's kind and external_ref cannot change")}
		}
		attributes.SourceExtension = current.SourceExtension
		row, err = st.UpdateLink(ctx, id, current.ID, attributes, now)
	}
	return row, err
}

// ForWrite checks ownership and the editable link kinds.
func ForWrite(ctx context.Context, st db.TaskLinkStore, taskID, id string) (db.TaskLinkRow, error) {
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

// WriteError translates a task-link command failure to HTTP.
func WriteError(w http.ResponseWriter, err error) {
	var pgErr *pgconn.PgError
	var inputErr taskLinkInputError
	switch {
	case errors.As(err, &inputErr):
		apierr.Write(w, http.StatusBadRequest, err)
	case errors.Is(err, errTaskLinkManaged):
		apierr.WriteCode(w, http.StatusConflict, "task_link_managed", err)
	case errors.Is(err, pgx.ErrNoRows):
		apierr.WriteCode(w, http.StatusNotFound, "task_link_not_found", errors.New("task link not found"))
	case errors.Is(err, db.ErrTaskLinkExists) || (errors.As(err, &pgErr) && pgErr.Code == "23505"):
		apierr.WriteCode(w, http.StatusConflict, "task_link_exists", errors.New("the task already has this link"))
	case pgErr != nil && pgErr.Code == "23503":
		apierr.WriteCode(w, http.StatusNotFound, assistantwire.CodeTaskNotFound, i18n.Err("assistant-task_reads.not_found"))
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}

// RequestStore resolves owner access and the link store for an HTTP command.
func RequestStore(w http.ResponseWriter, r *http.Request, owner func(http.ResponseWriter, *http.Request) (string, bool), lookup func() (db.TaskLinkStore, bool), unavailable error) (db.TaskLinkStore, string, bool) {
	id, ok := owner(w, r)
	if !ok {
		return db.TaskLinkStore{}, "", false
	}
	st, ok := lookup()
	if !ok {
		apierr.Write(w, http.StatusServiceUnavailable, unavailable)
	}
	return st, id, ok
}

// WriteList renders the generic link read endpoint.
func WriteList(w http.ResponseWriter, r *http.Request, st db.TaskLinkStore, id string, unavailable error) {
	links, err := ListForTask(r.Context(), st, id)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, unavailable)
		return
	}
	apierr.WriteJSON(w, assistantwire.TaskLinksReply{Links: links})
}

// WriteCommand decodes and renders an owner link mutation.
func WriteCommand(w http.ResponseWriter, r *http.Request, save func(assistantwire.TaskLinkInput, bool) (db.TaskLinkRow, error), bodyError func(error)) {
	var in assistantwire.TaskLinkInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		bodyError(err)
		return
	}
	row, err := save(in, r.Method == http.MethodPost)
	if err != nil {
		WriteError(w, err)
		return
	}
	apierr.WriteJSON(w, assistantwire.TaskLinkReply{Link: LinkRecord(row)})
}

// WriteRemoval renders a governed removal after its routing projection is ready.
func WriteRemoval(w http.ResponseWriter, remove func() error) {
	if err := remove(); err != nil {
		WriteError(w, err)
		return
	}
	apierr.WriteJSON(w, assistantwire.TaskWriteOK{OK: true})
}
