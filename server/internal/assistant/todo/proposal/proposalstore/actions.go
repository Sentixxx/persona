package proposalstore

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/db"
)

type cardStore interface {
	store
	TodoProposalForCard(context.Context, string, string) (db.TodoProposalRow, error)
	AssistantView(context.Context, string, string) (*db.AssistantViewRow, error)
}

// HandleViewAction settles proposal cards without an assistant/model turn. The
// caller's owner gate, conversation scope, native confirmation and visible card
// version are checked before entering the same guarded action as the public API.
func HandleViewAction(w http.ResponseWriter, r *http.Request, host Host, in wire.ViewActionInput) bool {
	key, conversation := r.PathValue("key"), r.PathValue("id")
	if !strings.HasPrefix(key, "proposal_") {
		return false
	}
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("only the owner may act on close proposals"))
		return true
	}
	if in.ExpectedVersion < 1 || in.Page != "" || len(in.Values) != 0 || (in.Action != "accept" && in.Action != "dismiss" && in.Action != "undo") || (in.Action != "dismiss" && !in.Confirmed) {
		apierr.Write(w, http.StatusBadRequest, errors.New("invalid close proposal card action or missing confirmation"))
		return true
	}
	st, ok := host.Store().(cardStore)
	if !ok {
		apierr.Write(w, http.StatusServiceUnavailable, errors.New("close proposal storage is unavailable"))
		return true
	}
	p, err := st.TodoProposalForCard(r.Context(), conversation, key)
	if err != nil {
		writeError(w, err)
		return true
	}
	v, err := st.AssistantView(r.Context(), conversation, key)
	if err != nil {
		writeError(w, err)
		return true
	}
	if v == nil || p.Version != in.ExpectedVersion || v.Version != in.ExpectedVersion {
		writeError(w, db.ErrTodoProposalChanged)
		return true
	}
	p, err = act(r.Context(), host, st, p.TodoID, in.Action, db.TodoProposalAction{ID: key, Version: in.ExpectedVersion, ResolvedAt: time.Now().UTC()})
	if err != nil {
		writeError(w, err)
		return true
	}
	apierr.WriteJSON(w, map[string]any{"proposal": p})
	return true
}
