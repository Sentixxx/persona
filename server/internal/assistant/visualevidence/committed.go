package visualevidence

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/localimage"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
)

type CommittedStore interface {
	DecisionImageContent(context.Context, string, string, int) (db.DecisionImage, error)
}

func Stage(ctx context.Context, evidence *Evidence, read ImageReader) ([]db.DecisionImageInput, error) {
	if evidence == nil {
		return nil, nil
	}
	var images []db.DecisionImageInput
	staged := evidence.Clone()
	refused, _ := Preflight(ctx, len(staged.Screenshots), func(index int) (string, string, string, string) {
		shot := staged.Screenshots[index]
		if shot.Path != "" || shot.EvidenceID != "" {
			return "", "", "source", ""
		}
		return "", "", "", ""
	}, func(ctx context.Context, index int) (string, error) {
		shot := &staged.Screenshots[index]
		data, code, err := read(ctx, index, *shot)
		if err != nil {
			if shot.EvidenceID == "" && code == CodeRemoteUnavailable {
				shot.UploadError = "read_failed"
				shot.Path, shot.MachineID = "", ""
				return "", nil
			}
			if !Deterministic(code) {
				code = CodeLocalUnreadable
			}
			return code, err
		}
		mime, ext, valid := botcard.DetectImageMIME(data)
		if !valid || !localimage.Valid(ctx, data) {
			return CodeInvalidFormat, errors.New("invalid image")
		}
		images = append(images, db.DecisionImageInput{Position: index, Data: data, Mime: mime, Name: "evidence" + ext})
		shot.Committed = true
		shot.Path, shot.MachineID, shot.EvidenceID = "", "", ""
		return "", nil
	}, PerImageTimeout, TotalTimeout)
	if err := PreflightError(refused); err != nil {
		return nil, err
	}
	for _, shot := range staged.Screenshots {
		if shot.Path != "" || shot.EvidenceID != "" {
			return nil, errors.New("image validation did not finish")
		}
	}
	*evidence = *staged
	return images, nil
}

// ReadCommittedImage reads bytes committed for one exact ask/slot. Retries after manager
// restart use them instead of depending on the original source path.
func ReadCommittedImage(ctx context.Context, store any, todoID string, askedAt time.Time, index int) []byte {
	if askedAt.IsZero() {
		return nil
	}
	st, ok := store.(CommittedStore)
	if !ok {
		return nil
	}
	key := askedAt.UTC().Format(time.RFC3339Nano)
	im, err := st.DecisionImageContent(ctx, todoID, key, index)
	if err != nil || im.TodoID != todoID || im.AskKey != key || im.Position != index {
		return nil
	}
	if !localimage.Valid(ctx, im.Data) {
		return nil
	}
	return im.Data
}
