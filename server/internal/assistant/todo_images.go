package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/visualevidence"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
)

type TodoImage = visualevidence.TodoImage
type todoImageInputJSON = visualevidence.AttachmentInput

const maxPhotoBytes = visualevidence.MaxPhotoBytes

var todoImageMetadata = visualevidence.AttachmentMetadata
var todoProtoImages = visualevidence.ProtoImages

type todoImageStore interface {
	TodoImageContent(context.Context, string, string) (db.TodoImage, error)
	TodoImageContents(context.Context, string) ([]db.TodoImage, error)
}

var _ todoImageStore = (*db.DB)(nil)

func parseTodoImages(in []todoImageInputJSON) ([]db.TodoImage, int, error) {
	return visualevidence.ParseAttachments(in, newTodoImageID)
}

// newTodoImageID makes a UUID when an additive client did not supply one. randomHex is 128 bits from crypto/rand.
func newTodoImageID() string {
	raw := randomHex(16)
	raw = raw[:12] + "4" + raw[13:16] + "8" + raw[17:]
	return raw[:8] + "-" + raw[8:12] + "-" + raw[12:16] + "-" + raw[16:20] + "-" + raw[20:]
}

func (s *Service) todoImageRoutes() {
	s.handle("GET /api/v1/todos/{id}/images/{image}", s.todoImageHandler(func(w http.ResponseWriter) {
		apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-todos.not_found"))
	}))
}

type noDecisionMedia struct{}

func canReadTodoImages(r *http.Request) bool {
	return fullRole(r) || r.Header.Get(RoleHeader) == "answer"
}

func (s *Service) todoImageHandler(notFound func(http.ResponseWriter)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		decision := strings.HasPrefix(r.PathValue("image"), "decision-")
		// Answer devices may draw the same to-do as full ones. An extension gets no media scope (route_scopes.txt).
		if !canReadTodoImages(r) {
			if decision {
				notFound(w)
				return
			}
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-todos.images_forbidden"))
			return
		}
		if err := s.ensureTodosLoaded(r.Context()); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
			return
		}
		var img db.TodoImage
		var err error
		if decision {
			img, err = (taskMedia{s, r.PathValue("id")}).content(r.Context(), r.PathValue("image"))
		} else {
			img, err = s.todoImageContent(r.Context(), r.PathValue("id"), r.PathValue("image"))
		}
		if errors.Is(err, db.ErrTodoImageNotFound) {
			notFound(w)
			return
		}
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		h := w.Header()
		h.Set("Content-Type", img.Mime)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "private, no-store")
		_, _ = w.Write(img.Data)
	}
}

type taskMedia struct {
	service *Service
	id      string
}

func (media taskMedia) content(ctx context.Context, imageID string) (db.TodoImage, error) {
	s, todoID := media.service, media.id
	for _, round := range s.acceptanceRoundsOf(ctx, false, map[string]bool{todoID: true}) {
		ask := &round.ask
		index, valid := visualevidence.ImageSlot(imageID, ask.AskedAt, ask.VisualEvidence)
		if !valid || round.todo != todoID || !media.visible(ctx, ask) {
			break
		}
		task, ok := s.todoNow(todoID)
		if !ok {
			break
		}
		readCtx, cancel := context.WithTimeout(ctx, visualevidence.PerImageTimeout)
		data, _, err := media.source(readCtx, task, "").Screenshot(readCtx, ask.AskedAt, index, ask.VisualEvidence.Screenshots[index])
		cancel()
		mime, _, valid := botcard.DetectImageMIME(data)
		if err == nil && valid && media.visible(ctx, ask) {
			return db.TodoImage{Mime: mime, Data: data}, nil
		}
	}
	return db.TodoImage{}, db.ErrTodoImageNotFound
}

func (media taskMedia) source(ctx context.Context, task Todo, reviewer string) visualevidence.Source {
	service := media.service
	return visualevidence.Source{
		TaskID: media.id, Store: service.store(), Attachments: task.Images, ReadAttachment: service.todoImageContent,
		LocalMachine: service.settings(ctx).MachineID, ScratchRoot: service.accept.decisionScratchRoot,
		AllowScratch: func(ctx context.Context) bool {
			if task.ID != media.id || !service.isMain(ctx, task.Origin) || len(task.Spaces) != 0 ||
				reviewer != "" && reviewer != task.Origin || supervisorOf(task) != "" && supervisorOf(task) != task.Origin {
				return false
			}
			space, known := service.conversationSpace(ctx, task.Origin)
			if !known || space != "" || service.askPolicyBlocked(ctx, task, nil) {
				return false
			}
			for _, agent := range task.Agents {
				if identity.SpaceAt(agent.Cwd) != "" {
					return false
				}
			}
			return ctx.Err() == nil
		},
		SameMachine: service.sameMachine, Call: service.call, AgentCount: len(task.Agents),
		Agent: func(index int) (string, string) {
			agent := task.Agents[index]
			if !agent.active() || agent.SessionID == "" {
				return "", ""
			}
			return agent.MachineID, agent.Cwd
		},
	}
}

func prepareDecisionTodoImages(task Todo, ask *acceptAsk) {
	if ask == nil || !decideAsk(ask) {
		return
	}
	ask.VisualEvidence = visualevidence.FillAttachments(ask.VisualEvidence, len(task.Images), func(index int) (string, string) {
		image := task.Images[index]
		return image.ID, sanitizeAttachmentName(image.Name)
	})
}

func (media taskMedia) prepare(ctx context.Context, task Todo, ask *acceptAsk) bool {
	s := media.service
	blocked := func() bool {
		current, ok := s.todoNow(task.ID)
		return !ok || current.DoneAt != nil || !media.bound(current, ask) || s.askPolicyBlocked(ctx, current, ask)
	}
	read := func(ctx context.Context, index int, shot visualevidence.Screenshot) ([]byte, string, error) {
		current, ok := s.todoNow(media.id)
		if !ok || !media.bound(current, ask) {
			return nil, visualevidence.CodeNotFound, db.ErrTodoImageNotFound
		}
		return media.source(ctx, current, "").Screenshot(ctx, ask.AskedAt, index, shot)
	}
	upload := func(ctx context.Context, data []byte) (string, error) {
		var result struct {
			ImageKey string `json:"image_key"`
		}
		err := s.appCall(ctx, AppFeishu, FeishuUploadImage, map[string]any{"name": "evidence", "data": data}, &result)
		return result.ImageKey, err
	}
	prepared, changed := visualevidence.Prepare(ctx, ask.VisualEvidence, blocked, read, upload)
	ask.VisualEvidence = prepared
	return changed
}

func (media taskMedia) reviewable(ctx context.Context, self string) (Todo, bool) {
	s, id := media.service, media.id
	task, ok := s.todoNow(id)
	if !ok || task.DoneAt != nil || !s.canReviewLedger(ctx, self, task, task.Supervision) {
		return Todo{}, false
	}
	rules, err := s.toolSessionReferenceRules(ctx)
	return task, err == nil && s.checkReviewWorkers(ctx, rules, task) == nil
}

func toolTodoEvidenceAdd(ctx context.Context, s *Service, self string, raw json.RawMessage) (string, error) {
	id, path, machine, label, err := visualevidence.ParseImportRequest(raw)
	if err != nil {
		return "", err
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", errTodosUnavailable
	}
	shot := visualevidence.Screenshot{Label: label, Path: path, MachineID: machine}
	ask := &acceptAsk{VisualEvidence: &visualEvidence{Screenshots: []visualevidence.Screenshot{shot}}}
	media := taskMedia{s, id}
	task, ok := media.reviewable(ctx, self)
	if !ok || s.askPolicyBlocked(ctx, task, ask) {
		return "", errors.New("task not available for evidence import")
	}
	return media.source(ctx, task, self).Import(ctx, shot, func() bool {
		current, allowed := media.reviewable(ctx, self)
		return allowed && current.UpdatedAt.Equal(task.UpdatedAt) && !s.askPolicyBlocked(ctx, current, ask)
	}, func() string { return "ev_" + randomHex(12) })
}

func (s *Service) todoImageContent(ctx context.Context, todoID, imageID string) (db.TodoImage, error) {
	if st, ok := s.store().(todoImageStore); ok {
		return st.TodoImageContent(ctx, todoID, imageID)
	}
	t, ok := s.todoNow(todoID)
	if !ok {
		return db.TodoImage{}, db.ErrTodoImageNotFound
	}
	for _, meta := range t.Images {
		if meta.ID == imageID {
			data, ok := t.imageData[imageID]
			if !ok {
				return db.TodoImage{}, db.ErrTodoImageNotFound
			}
			return db.TodoImage{TodoID: todoID, ID: meta.ID, Mime: meta.Mime, Width: meta.Width, Height: meta.Height,
				Name: meta.Name, Size: len(data), Data: data}, nil
		}
	}
	return db.TodoImage{}, db.ErrTodoImageNotFound
}

func (s *Service) todoImageContents(ctx context.Context, t Todo) ([]db.TodoImage, error) {
	if len(t.Images) == 0 {
		return nil, nil
	}
	if st, ok := s.store().(todoImageStore); ok {
		return st.TodoImageContents(ctx, t.ID)
	}
	out := make([]db.TodoImage, 0, len(t.Images))
	for _, meta := range t.Images {
		data, ok := t.imageData[meta.ID]
		if !ok {
			return nil, db.ErrTodoImageNotFound
		}
		out = append(out, db.TodoImage{TodoID: t.ID, ID: meta.ID, Mime: meta.Mime, Width: meta.Width, Height: meta.Height,
			Name: meta.Name, Size: len(data), Data: data})
	}
	return out, nil
}
