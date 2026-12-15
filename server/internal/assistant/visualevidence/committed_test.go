package visualevidence

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type committedFixture struct{ image db.DecisionImage }

func (fixture committedFixture) DecisionImageContent(context.Context, string, string, int) (db.DecisionImage, error) {
	return fixture.image, nil
}

func TestStageKeepsBytesWithoutRetainingSource(t *testing.T) {
	ctx := t.Context()
	source := Source{ScratchRoot: t.TempDir(), TaskID: "example", AllowScratch: func(context.Context) bool { return true }}
	path := filepath.Join(source.ScratchRoot, "screen.png")
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, picture.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	shot := Screenshot{Path: path, Label: "Screenshot", Caption: path}
	evidence, err := Validate(&Evidence{Screenshots: []Screenshot{{PreviewURL: "https://example.org"}, shot}})
	if err != nil {
		t.Fatal(err)
	}
	askedAt := time.Now().UTC()
	if _, _, err := source.Screenshot(ctx, askedAt, 1, shot); err != nil {
		t.Fatalf("legacy source unavailable: %v", err)
	}
	inputs, err := Stage(ctx, evidence, func(ctx context.Context, index int, shot Screenshot) ([]byte, string, error) {
		return source.Read(ctx, shot)
	})
	if err != nil || len(inputs) != 1 || inputs[0].Position != 1 || !evidence.Screenshots[1].Committed {
		t.Fatalf("stage failed: %v", err)
	}
	raw, err := json.Marshal(evidence)
	if err != nil || bytes.Contains(raw, []byte(path)) {
		t.Fatal("staged screenshot exposed the source")
	}
	if _, _, err := source.Screenshot(ctx, askedAt, 1, Screenshot{Path: path, Committed: true}); err == nil {
		t.Fatal("committed slot fell back to the source")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	source.Store = committedFixture{db.DecisionImage{TodoID: source.TaskID, AskKey: askedAt.Format(time.RFC3339Nano),
		Position: 1, Data: inputs[0].Data}}
	data, _, err := source.Screenshot(ctx, askedAt, 1, evidence.Screenshots[1])
	if err != nil || !bytes.Equal(data, picture.Bytes()) {
		t.Fatal("committed image depended on the file")
	}
	if _, _, err := source.Screenshot(ctx, askedAt.Add(time.Second), 1, evidence.Screenshots[1]); err == nil {
		t.Fatal("read a different round")
	}
	if _, _, err := source.Screenshot(ctx, askedAt, 1, shot); err == nil || strings.Contains(err.Error(), path) {
		t.Fatal("stale legacy image was visible or disclosed its path")
	}
}

func TestRestrictedScratchCannotFallBackToLocalNode(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "other-task.png")
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, picture.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	source := Source{
		TaskID: "restricted", LocalMachine: "host", ScratchRoot: root,
		SameMachine: func(first, second string) bool { return first == second || first == "alias" && second == "host" },
		AgentCount:  1,
		Agent:       func(int) (string, string) { return "alias", filepath.Dir(root) },
		Call: func(context.Context, string, string, any, any) error {
			t.Fatal("restricted scratch read reached the local node")
			return nil
		},
	}
	for _, machine := range []string{"", "host", "alias"} {
		shot := Screenshot{MachineID: machine, Path: path}
		data, code, err := source.Screenshot(t.Context(), time.Now(), 0, shot)
		if err == nil || code != CodeInvalidPath || data != nil || strings.Contains(err.Error(), path) {
			t.Fatalf("legacy image visible for %q: %v (%s)", machine, err, code)
		}
	}
	source.AllowScratch = func(context.Context) bool { return false }
	source.Agent = func(int) (string, string) { return "remote", "/workspace" }
	source.Call = func(ctx context.Context, machine, method string, params, result any) error {
		request := params.(proto.FileChunkRequest)
		if machine != "remote" || method != "file.chunk" || request.EvidenceRoot != "/workspace" || request.Path != "/workspace/chart.png" {
			t.Fatal("unexpected target")
		}
		*result.(*proto.FileChunk) = proto.FileChunk{Revision: "rev", RootChecked: true, Size: int64(picture.Len()), Data: picture.Bytes()}
		return nil
	}
	if _, code, err := source.Read(t.Context(), Screenshot{Path: path}); err == nil || code != CodeInvalidPath {
		t.Fatal("restricted task read another task's screenshot")
	}
	if data, _, err := source.Read(t.Context(), Screenshot{Path: "/workspace/chart.png"}); err != nil || !bytes.Equal(data, picture.Bytes()) {
		t.Fatalf("bound remote image unavailable: %v", err)
	}
}

func TestStageRejectsInvalidSourcesEvenWithPreviews(t *testing.T) {
	for _, code := range []string{CodeInvalidPath, CodeInvalidFormat, CodeTooLarge, CodeNotFound, "timeout", CodeRemoteUnavailable} {
		const path = "/workspace/private.png"
		evidence := &Evidence{Screenshots: []Screenshot{{Path: path, PreviewURL: "https://example.org", ImgKey: "img_v3_0001_valid"}}}
		images, err := Stage(t.Context(), evidence, func(context.Context, int, Screenshot) ([]byte, string, error) {
			return nil, code, errors.New(path)
		})
		if len(images) != 0 || evidence.Screenshots[0].Committed {
			t.Fatalf("committed invalid screenshot for %s", code)
		}
		if code == CodeRemoteUnavailable {
			if err != nil || evidence.Screenshots[0].Path != "" {
				t.Fatal("offline decision retained the source or blocked text delivery")
			}
		} else if err == nil || strings.Contains(err.Error(), path) {
			t.Fatalf("unsafe refusal for %s", code)
		}
	}
}
