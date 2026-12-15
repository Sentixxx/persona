package visualevidence

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestDecisionImageRequiresExactRoundAndPublicSlot(t *testing.T) {
	now := time.Now().UTC()
	evidence := &Evidence{Screenshots: []Screenshot{{Committed: true}, {TodoImage: "attachment"}, {Path: "private.png", UploadError: CodeInvalidFormat}}}
	view := evidence.ToTodoView()
	view.BindImages("example", now)
	key := "decision-" + now.Format(time.RFC3339Nano) + "-"
	if len(view.Screenshots) != 2 || view.Screenshots[0].ImageURL != "/api/v1/todos/example/images/"+key+"0" || view.Screenshots[1].ImageURL != "" {
		t.Fatalf("unexpected URLs %+v", view)
	}
	if index, ok := ImageSlot(key+"0", now, evidence); !ok || index != 0 {
		t.Fatal("missing valid slot")
	}
	for _, suffix := range []string{"", "00", "1", "2", "4", "-1", "0?x"} {
		if _, ok := ImageSlot(key+suffix, now, evidence); ok {
			t.Errorf("accepted slot %q", suffix)
		}
	}
	if _, ok := ImageSlot(key+"0", now.Add(time.Nanosecond), evidence); ok {
		t.Fatal("accepted a previous round")
	}
}

func TestEvidenceRejectsInvalidSources(t *testing.T) {
	for _, input := range []Evidence{
		{Screenshots: []Screenshot{{Path: "../bad.png"}}},
		{Screenshots: []Screenshot{{Path: "ok.png", EvidenceID: "ev"}}},
		{Screenshots: []Screenshot{{ImgKey: "img_../file"}}},
		{Screenshots: []Screenshot{{TodoImage: "other", Path: "ok.png"}}},
		{Screenshots: []Screenshot{{Committed: true, Path: "ok.png"}}},
		{Screenshots: []Screenshot{{PreviewURL: "file:///pictures/file.png"}}},
		{Metrics: []Metric{{Metric: "time", After: "1s", Status: "bogus"}}},
		{Links: []Link{{URL: "javascript:alert(1)"}}},
		{Links: []Link{{URL: "https://example.com/a", Kind: "shell"}}},
	} {
		if _, err := Validate(&input); err == nil {
			t.Errorf("accepted invalid evidence %+v", input)
		}
	}
}

func TestEvidencePublicView(t *testing.T) {
	const path = "/private/artifacts/capture.png"
	evidence, err := Validate(&Evidence{
		Screenshots: []Screenshot{{Path: path, MachineID: "private-machine", Label: "Before", Caption: "Source " + path}},
		Metrics:     []Metric{{Metric: "Time", Before: "3s", After: "2s", Status: "improved"}},
		Links:       []Link{{URL: "https://example.com", Kind: "report"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	copy := evidence.Clone()
	copy.Screenshots = append(copy.Screenshots, Screenshot{TodoImage: "attachment"})
	view := copy.ToTodoView()
	if len(view.Screenshots) != 1 || view.Screenshots[0].FileIndex != 1 || len(view.Metrics) != 1 || len(view.Links) != 1 {
		t.Fatalf("unexpected projection %+v", view)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	for _, output := range []string{string(raw), Plain(i18n.En, evidence), Plain(i18n.Ja, evidence)} {
		if strings.Contains(output, "private") || !strings.Contains(output, "Before") || strings.Contains(output, "attachment") {
			t.Errorf("unexpected evidence %s", output)
		}
	}
}
