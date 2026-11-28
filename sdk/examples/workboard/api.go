package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

type apiError struct {
	Error string `json:"error"`
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/workboard/board", a.getBoard)
	mux.HandleFunc("PUT /api/v1/workboard/projects/{id}", a.putProject)
	mux.HandleFunc("DELETE /api/v1/workboard/projects/{id}", a.deleteProject)
	mux.HandleFunc("PUT /api/v1/workboard/issues/{id}", a.putIssue)
	mux.HandleFunc("DELETE /api/v1/workboard/issues/{id}", a.deleteIssue)
	mux.HandleFunc("PUT /api/v1/workboard/sessions/{id}", a.putSession)
	mux.HandleFunc("DELETE /api/v1/workboard/sessions/{id}", a.deleteSession)
	mux.HandleFunc("POST /api/v1/workboard/sessions/aggregate", a.aggregateSessions)
	mux.HandleFunc("PUT /api/v1/workboard/resources/{id}", a.putResource)
	mux.HandleFunc("DELETE /api/v1/workboard/resources/{id}", a.deleteResource)
	return mux
}

func decodeStrict(w http.ResponseWriter, r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after JSON object")
	}
	return nil
}

func writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNotFound):
		answer(w, http.StatusNotFound, apiError{Error: err.Error()})
	case errors.Is(err, errBadID), errors.Is(err, errBadPayload):
		answer(w, http.StatusBadRequest, apiError{Error: err.Error()})
	default:
		answer(w, http.StatusInternalServerError, apiError{Error: err.Error()})
	}
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *app) getBoard(w http.ResponseWriter, r *http.Request) {
	snap, err := a.store.Snapshot()
	if err != nil {
		writeErr(w, err)
		return
	}
	answer(w, http.StatusOK, snap)
}

func (a *app) putProject(w http.ResponseWriter, r *http.Request) {
	var in Project
	if err := decodeStrict(w, r, &in); err != nil {
		answer(w, http.StatusBadRequest, apiError{Error: "invalid body: " + err.Error()})
		return
	}
	in.ID = r.PathValue("id")
	saved, rev, err := a.store.UpsertProject(in, a.now())
	if err != nil {
		writeErr(w, err)
		return
	}
	answer(w, http.StatusOK, map[string]any{"ok": true, "project": saved, "revision": rev})
}

func (a *app) deleteProject(w http.ResponseWriter, r *http.Request) {
	rev, err := a.store.DeleteProject(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	answer(w, http.StatusOK, map[string]any{"ok": true, "revision": rev})
}

func (a *app) putIssue(w http.ResponseWriter, r *http.Request) {
	var in Issue
	if err := decodeStrict(w, r, &in); err != nil {
		answer(w, http.StatusBadRequest, apiError{Error: "invalid body: " + err.Error()})
		return
	}
	in.ID = r.PathValue("id")
	saved, rev, err := a.store.UpsertIssue(in, a.now())
	if err != nil {
		writeErr(w, err)
		return
	}
	answer(w, http.StatusOK, map[string]any{"ok": true, "issue": saved, "revision": rev})
}

func (a *app) deleteIssue(w http.ResponseWriter, r *http.Request) {
	rev, err := a.store.DeleteIssue(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	answer(w, http.StatusOK, map[string]any{"ok": true, "revision": rev})
}

func (a *app) putSession(w http.ResponseWriter, r *http.Request) {
	var in SessionLink
	if err := decodeStrict(w, r, &in); err != nil {
		answer(w, http.StatusBadRequest, apiError{Error: "invalid body: " + err.Error()})
		return
	}
	in.ID = r.PathValue("id")
	saved, rev, err := a.store.UpsertSession(in, a.now())
	if err != nil {
		writeErr(w, err)
		return
	}
	answer(w, http.StatusOK, map[string]any{"ok": true, "session": saved, "revision": rev})
}

func (a *app) deleteSession(w http.ResponseWriter, r *http.Request) {
	rev, err := a.store.DeleteSession(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	answer(w, http.StatusOK, map[string]any{"ok": true, "revision": rev})
}

func (a *app) aggregateSessions(w http.ResponseWriter, r *http.Request) {
	var in AggregateRequest
	if err := decodeStrict(w, r, &in); err != nil {
		answer(w, http.StatusBadRequest, apiError{Error: "invalid body: " + err.Error()})
		return
	}
	iss, updated, rev, err := a.store.AggregateSessions(in, a.now())
	if err != nil {
		writeErr(w, err)
		return
	}
	answer(w, http.StatusOK, map[string]any{"ok": true, "issue": iss, "sessions": updated, "revision": rev})
}

func (a *app) putResource(w http.ResponseWriter, r *http.Request) {
	var in Resource
	if err := decodeStrict(w, r, &in); err != nil {
		answer(w, http.StatusBadRequest, apiError{Error: "invalid body: " + err.Error()})
		return
	}
	in.ID = r.PathValue("id")
	saved, rev, err := a.store.UpsertResource(in, a.now())
	if err != nil {
		writeErr(w, err)
		return
	}
	answer(w, http.StatusOK, map[string]any{"ok": true, "resource": saved, "revision": rev})
}

func (a *app) deleteResource(w http.ResponseWriter, r *http.Request) {
	rev, err := a.store.DeleteResource(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	answer(w, http.StatusOK, map[string]any{"ok": true, "revision": rev})
}
