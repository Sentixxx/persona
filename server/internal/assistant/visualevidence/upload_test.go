package visualevidence

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestDecisionImagesPrivateOrderedAndBounded(t *testing.T) {
	evidence := FillAttachments(&Evidence{Screenshots: []Screenshot{{Committed: true}}}, 6, func(index int) (string, string) {
		return fmt.Sprintf("attachment-%d", index), "Preview"
	})
	if len(evidence.Screenshots) != 4 || !evidence.Screenshots[0].Committed || evidence.Screenshots[3].TodoImage != "attachment-2" {
		t.Fatalf("unexpected order %+v", evidence)
	}
	reads, uploads := 0, 0
	read := func(ctx context.Context, index int, shot Screenshot) ([]byte, string, error) {
		reads++
		return []byte{byte(index)}, "", nil
	}
	upload := func(ctx context.Context, data []byte) (string, error) {
		uploads++
		if uploads == 1 {
			return "", errors.New("upload failed")
		}
		return "img_v3_0001_valid", nil
	}
	_, changed := Prepare(t.Context(), evidence, func() bool { return true }, read, upload)
	if changed || reads != 0 || uploads != 0 {
		t.Fatal("accessed private images")
	}
	prepared, changed := Prepare(t.Context(), evidence, func() bool { return false }, read, upload)
	if !changed || uploads != 4 || prepared.Screenshots[0].UploadError != "upload_failed" || prepared.Screenshots[1].ImgKey == "" {
		t.Fatalf("lost subsequent images %+v", prepared)
	}
	if evidence.Screenshots[1].ImgKey != "" || len(prepared.ToTodoView().Screenshots) != 1 {
		t.Fatal("mutated the initial ask or exposed a task attachment")
	}
	Prepare(t.Context(), prepared, func() bool { return false }, read, upload)
	if reads != 5 || uploads != 5 {
		t.Fatal("uploaded a successful image twice")
	}
	_, changed = Prepare(t.Context(), evidence, func() bool { return uploads > 5 }, read, upload)
	if changed || reads != 6 || uploads != 6 {
		t.Fatal("read another image after the policy changed")
	}
	_, changed = Prepare(t.Context(), evidence, func() bool { return reads > 6 }, read, upload)
	if changed || reads != 7 || uploads != 6 {
		t.Fatal("uploaded private bytes after the policy changed")
	}
}
