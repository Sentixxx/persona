package proposalstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// Host exposes placement, normal review/reopen and feed publication only.
type SweepHost interface {
	platform.Base
	ProposalProjects() *projects.Component
	ProposalTarget(context.Context, string, string) (string, string, error)
	ProposalPublished(context.Context, db.FeedRow)
}

// Host adds explicit review/reopen ports only for owner action handlers.
type Host interface {
	SweepHost
	ReviewCloseProposal(context.Context, db.TodoProposalRow, json.RawMessage) (string, error)
	UndoCloseProposal(context.Context, string) error
}
type sweepStore interface {
	TodoProposalInputs(context.Context, ...string) ([]db.TodoProposalInput, error)
	ProposeTodo(context.Context, db.TodoProposalRow) (bool, db.FeedRow, error)
}
type store interface {
	sweepStore
	TodoProposal(context.Context, string, string) (db.TodoProposalRow, error)
	TodoProposals(context.Context, string) ([]db.TodoProposalRow, error)
	DismissTodoProposal(context.Context, string, db.TodoProposalAction, time.Time) error
}

// Module adds a bounded periodic DB sweep and guarded owner action routes.
type Module struct{ host Host }

func NewModule(host Host) Module     { Install(); return Module{host: host} }
func (Module) Name() seam.ModuleName { return seam.NewModuleName("close-proposals") }
func (m Module) Register(k seam.Kernel) {
	k.Route(seam.NewRoute(assistantwire.RouteTodoProposals, m.serve))
	k.Route(seam.NewRoute(assistantwire.RouteTodoProposalAction, m.serve))
	k.Loop(seam.NewLoopName("close-proposals"), func(ctx context.Context) { Run(ctx, m.host) })
}

// Sweep reads facts and placement before any write. No side effect occurs on an
// unreadable source; only insertion of a new fingerprint publishes a card.
func Sweep(ctx context.Context, host SweepHost, now time.Time) error {
	st, ok := host.Store().(sweepStore)
	if !ok {
		return nil
	}
	inputs, err := st.TodoProposalInputs(ctx)
	if err != nil {
		return err
	}
	if len(inputs) == 0 {
		return nil
	}
	effective, err := projects.TodoProjects(ctx, host.ProposalProjects(), inputs, func(in db.TodoProposalInput) (string, string, string) {
		return in.Todo.ID, in.Todo.Project, in.Todo.DirectionID
	})
	if err != nil {
		return err
	}
	catalog, err := host.ProposalProjects().Store().ListProjects(ctx)
	if err != nil {
		return err
	}
	pending := []db.TodoProposalRow{}
	for _, in := range inputs {
		proof, err := (Policy{}).Project(in)
		if err != nil {
			return err
		}
		if !proof.Ready {
			continue
		}
		logical, allowed := ManagerForProject(effective[in.Todo.ID], catalog)
		if !allowed {
			continue
		}
		machine, recipient, err := host.ProposalTarget(ctx, in.Todo.ID, logical)
		if err != nil {
			return err
		}
		if machine == "" || recipient == "" {
			continue
		}
		sum := sha256.Sum256([]byte(in.Todo.ID + "\x00" + proof.Fingerprint))
		pending = append(pending, db.TodoProposalRow{ID: "proposal_" + hex.EncodeToString(sum[:]), TodoID: in.Todo.ID, Fingerprint: proof.Fingerprint, ContentVersion: proof.ContentVersion, MachineID: machine, Recipient: recipient, Language: string(host.Lang(ctx)), CreatedAt: now})
	}
	for _, p := range pending {
		fresh, feed, err := st.ProposeTodo(ctx, p)
		if errors.Is(err, db.ErrTodoProposalChanged) {
			continue
		}
		if err != nil {
			return err
		}
		if fresh {
			host.ProposalPublished(ctx, feed)
		}
	}
	return nil
}
func Run(ctx context.Context, host SweepHost) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		if err := Sweep(ctx, host, time.Now().UTC()); err != nil {
			host.Logf("close proposals: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
func (m Module) serve(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("only the owner may act on close proposals"))
		return
	}
	st, ok := m.host.Store().(store)
	if !ok {
		apierr.Write(w, http.StatusServiceUnavailable, errors.New("close proposal storage is unavailable"))
		return
	}
	task := r.PathValue("id")
	if r.Method == http.MethodGet {
		rows, err := st.TodoProposals(r.Context(), task)
		if err != nil {
			writeError(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"proposals": rows})
		return
	}
	var action db.TodoProposalAction
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&action); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if action.ID != "" && action.ID != r.PathValue("pid") {
		apierr.Write(w, http.StatusConflict, db.ErrTodoProposalChanged)
		return
	}
	action.ID = r.PathValue("pid")
	if action.Version < 1 || action.ResolvedAt.IsZero() {
		apierr.Write(w, http.StatusBadRequest, errors.New("version and resolved_at are required"))
		return
	}
	p, err := act(r.Context(), m.host, st, task, r.PathValue("action"), action)
	if err != nil {
		writeError(w, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"proposal": p})
}

// act is shared by the explicit API and native card actions. Only these owner
// requests can call review/reopen; the sweep has neither capability.
func act(ctx context.Context, host Host, st store, task, operation string, action db.TodoProposalAction) (db.TodoProposalRow, error) {
	p, err := st.TodoProposal(ctx, task, action.ID)
	if err != nil {
		return p, err
	}
	if p.Version != action.Version || action.ResolvedAt.Before(p.Watermark) {
		return p, db.ErrTodoProposalChanged
	}
	switch operation {
	case "dismiss":
		err = st.DismissTodoProposal(ctx, task, action, time.Now().UTC())
	case "accept":
		var inputs []db.TodoProposalInput
		inputs, err = st.TodoProposalInputs(ctx, task)
		if err != nil {
			break
		}
		found := false
		for _, in := range inputs {
			if in.Todo.ID != task {
				continue
			}
			found = true
			var args json.RawMessage
			err = Validate(p, in, action)
			if err == nil {
				args, err = ReviewArgs(p, in, action.Review)
			}
			if err == nil {
				_, err = host.ReviewCloseProposal(db.WithTodoProposal(ctx, action, false), p, args)
			}
			break
		}
		if !found {
			err = db.ErrTodoProposalChanged
		}
	case "undo":
		err = host.UndoCloseProposal(db.WithTodoProposal(ctx, action, true), task)
	default:
		return p, errors.New("unknown proposal action")
	}
	if err != nil {
		return p, err
	}
	p, err = st.TodoProposal(ctx, task, action.ID)
	if err != nil {
		return p, err
	}
	expected := map[string]string{"accept": "accepted", "dismiss": "dismissed", "undo": "undone"}[operation]
	if p.Status != expected {
		return p, db.ErrTodoProposalChanged
	}
	// Existing clients redraw through their existing assistant_view event. Do not
	// store a generic one-shot answer: the accepted card must still offer Undo.
	view, _, err := (Policy{}).Card(p)
	if err != nil {
		return p, err
	}
	v, err := wire.ParseAssistantView(view.View)
	if err != nil {
		return p, err
	}
	host.Event(ctx, map[string]any{"type": string(assistantwire.AssistantViewChanged), "conversation": p.Recipient, "view": wire.AssistantView{ID: p.ID, Conversation: p.Recipient, Version: p.Version, View: *v, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt}})
	host.Publish(ctx)
	return p, nil
}

func writeError(w http.ResponseWriter, err error) {
	status := http.StatusConflict
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, db.ErrTodoNotFound) {
		status = http.StatusNotFound
	}
	apierr.Write(w, status, err)
}

// ManagerForProject uses only the core catalog's manager direction. Unknown
// legacy attachments have no project manager; known retired/unconfigured ones defer.
func ManagerForProject(id assistantwire.ProjectID, catalog []assistantwire.ProjectRecord) (string, bool) {
	for _, p := range catalog {
		if p.ID != id {
			continue
		}
		if projects.RetiredProject(p) || p.MasterDirectionID == "" {
			return "", false
		}
		return p.MasterDirectionID.String(), true
	}
	return "", true
}
