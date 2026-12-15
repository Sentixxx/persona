package visualevidence

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/localimage"
	"github.com/nwverse/persona/server/internal/db"
)

type Source struct {
	TaskID                    string
	Store                     any
	Attachments               []TodoImage
	ReadAttachment            func(context.Context, string, string) (db.TodoImage, error)
	LocalMachine, ScratchRoot string
	AllowScratch              func(context.Context) bool
	SameMachine               func(string, string) bool
	AgentCount                int
	Agent                     func(int) (string, string)
	Call                      DeviceCall
}

func (src Source) Screenshot(ctx context.Context, askedAt time.Time, index int, shot Screenshot) ([]byte, string, error) {
	if shot.Committed {
		data := ReadCommittedImage(ctx, src.Store, src.TaskID, askedAt, index)
		if len(data) == 0 {
			return nil, CodeRemoteUnavailable, db.ErrTodoImageNotFound
		}
		return data, "", nil
	}
	if shot.EvidenceID != "" {
		return nil, CodeNotFound, db.ErrTodoImageNotFound
	}
	return src.Read(ctx, shot)
}

func (src Source) Read(ctx context.Context, shot Screenshot) ([]byte, string, error) {
	if shot.EvidenceID != "" {
		store, ok := src.Store.(interface {
			PendingDecisionImageContent(context.Context, string, string) (db.DecisionImage, error)
		})
		if ok {
			image, err := store.PendingDecisionImageContent(ctx, src.TaskID, shot.EvidenceID)
			if err == nil && image.TodoID == src.TaskID && image.EvidenceID == shot.EvidenceID && image.AskKey == "" && localimage.Valid(ctx, image.Data) {
				return image.Data, "", nil
			}
		}
		return nil, CodeNotFound, db.ErrTodoImageNotFound
	}
	if shot.TodoImage != "" {
		if slices.ContainsFunc(src.Attachments, func(image TodoImage) bool { return image.ID == shot.TodoImage }) {
			image, err := src.ReadAttachment(ctx, src.TaskID, shot.TodoImage)
			if err == nil && localimage.Valid(ctx, image.Data) {
				return image.Data, "", nil
			}
		}
		return nil, CodeTodoImage, errors.New("task image unavailable")
	}
	path, err := ValidateImagePathSyntax(shot.Path)
	if err != nil || !filepath.IsAbs(path) {
		return nil, CodeInvalidPath, errors.New("invalid image path")
	}
	if (shot.MachineID == "" || src.SameMachine(shot.MachineID, src.LocalMachine)) && localimage.WithinRoot(src.ScratchRoot, path) {
		if src.AllowScratch == nil || !src.AllowScratch(ctx) {
			return nil, CodeInvalidPath, errors.New("image outside allowed roots")
		}
		_, data, code, err := localimage.ReadContext(ctx, src.ScratchRoot, path)
		return data, code, err
	}
	machine, roots, bound := ResolveRemoteTarget(shot.MachineID, src.AgentCount, src.Agent, src.SameMachine)
	if bound && (!src.SameMachine(machine, src.LocalMachine) || src.AllowScratch != nil && src.AllowScratch(ctx)) {
		for _, workspace := range roots {
			if StrictlyUnderAny(path, []string{workspace}) {
				return ReadTaskImage(ctx, machine, workspace, path, src.Call)
			}
		}
	}
	return nil, CodeInvalidPath, errors.New("image outside allowed roots")
}
