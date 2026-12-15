package visualevidence

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/botcard"
)

func FillAttachments(evidence *Evidence, count int, attachment func(int) (string, string)) *Evidence {
	if count == 0 {
		return evidence
	}
	existing := make(map[string]bool)
	if evidence == nil {
		evidence = &Evidence{}
	}
	for _, shot := range evidence.Screenshots {
		existing[shot.TodoImage] = true
	}
	for index := 0; index < count && len(evidence.Screenshots) < MaxScreenshots; index++ {
		id, label := attachment(index)
		if id == "" || existing[id] {
			continue
		}
		existing[id] = true
		evidence.Screenshots = append(evidence.Screenshots, Screenshot{TodoImage: id, Label: displayText(label, LabelMaxRunes)})
	}
	return evidence
}

type ImageReader func(context.Context, int, Screenshot) ([]byte, string, error)
type ImageUpload func(context.Context, []byte) (string, error)

func Prepare(ctx context.Context, evidence *Evidence, blocked func() bool, read ImageReader, upload ImageUpload) (*Evidence, bool) {
	if evidence == nil || len(evidence.Screenshots) == 0 || blocked() {
		return evidence, false
	}
	budget, cancel := context.WithTimeout(ctx, TotalTimeout)
	defer cancel()
	prepared := evidence.Clone()
	changed := false
	for index := range min(len(prepared.Screenshots), MaxScreenshots) {
		shot := &prepared.Screenshots[index]
		if botcard.ValidImageKey(strings.TrimSpace(shot.ImgKey)) || !shot.Committed && shot.Path == "" && shot.TodoImage == "" {
			continue
		}
		if budget.Err() != nil {
			break
		}
		if index > 0 && blocked() {
			return evidence, false
		}
		imageCtx, done := context.WithTimeout(budget, PerImageTimeout)
		data, code, err := read(imageCtx, index, *shot)
		if err != nil || len(data) == 0 {
			shot.UploadError = DisplayReadCode(code)
		} else if blocked() {
			done()
			return evidence, false
		} else if key, err := upload(imageCtx, data); err == nil && botcard.ValidImageKey(key) {
			shot.ImgKey, shot.UploadError = key, ""
		} else if imageCtx.Err() != nil {
			shot.UploadError = "timeout"
		} else {
			shot.UploadError = "upload_failed"
		}
		done()
		changed = true
	}
	return prepared, changed
}
