package visualevidence

import (
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	PerImageTimeout = 5 * time.Second
	TotalTimeout    = 10 * time.Second
)

func (view *View) BindImages(todoID string, askedAt time.Time) {
	if view == nil || todoID == "" || askedAt.IsZero() {
		return
	}
	prefix := "/api/v1/todos/" + url.PathEscape(todoID) + "/images/decision-" + askedAt.UTC().Format(time.RFC3339Nano) + "-"
	for index := range view.Screenshots {
		shot := &view.Screenshots[index]
		if !shot.Unavailable && shot.FileIndex > 0 && shot.FileIndex <= MaxScreenshots {
			shot.ImageURL = prefix + strconv.Itoa(shot.FileIndex-1)
		}
	}
}

func ImageSlot(key string, askedAt time.Time, evidence *Evidence) (int, bool) {
	prefix := "decision-" + askedAt.UTC().Format(time.RFC3339Nano) + "-"
	slot, ok := strings.CutPrefix(key, prefix)
	if !ok || len(slot) != 1 || slot[0] < '0' || slot[0] >= '0'+MaxScreenshots || evidence == nil {
		return 0, false
	}
	index := int(slot[0] - '0')
	if index >= len(evidence.Screenshots) {
		return 0, false
	}
	shot := evidence.Screenshots[index]
	return index, shot.TodoImage == "" && (shot.Committed || shot.Path != "") && RejectCode(shot.ImgKey, shot.UploadError) == ""
}
