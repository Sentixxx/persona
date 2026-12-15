package visualevidence

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	visualEvidenceMaxMetrics      = 8
	visualEvidenceMaxLinks        = 4
	visualEvidenceCaptionMaxRunes = 140
	visualEvidenceMetricMaxRunes  = 40
)

type Link struct {
	Label string `json:"label"`
	URL   string `json:"url"`
	Kind  string `json:"kind,omitempty"`
}

type Evidence struct {
	Screenshots []Screenshot `json:"screenshots,omitempty"`
	Metrics     []Metric     `json:"metrics,omitempty"`
	Links       []Link       `json:"links,omitempty"`
}

type Screenshot struct {
	Label       string `json:"label,omitempty"`
	Caption     string `json:"caption,omitempty"`
	ImgKey      string `json:"img_key,omitempty"`
	Path        string `json:"path,omitempty"`
	MachineID   string `json:"machine_id,omitempty"`
	PreviewURL  string `json:"preview_url,omitempty"`
	UploadError string `json:"upload_error,omitempty"`

	TodoImage string `json:"todo_image,omitempty"`

	EvidenceID string `json:"evidence_id,omitempty"`

	Committed bool `json:"committed,omitempty"`
}

type Metric struct {
	Metric string `json:"metric"`
	Before string `json:"before"`
	After  string `json:"after"`
	Delta  string `json:"delta,omitempty"`
	Status string `json:"status,omitempty"`
}

type View struct {
	Screenshots []ViewShot `json:"screenshots,omitempty"`
	Metrics     []Metric   `json:"metrics,omitempty"`
	Links       []Link     `json:"links,omitempty"`
}

type ViewShot struct {
	ImageURL   string `json:"image_url,omitempty"`
	FileIndex  int    `json:"-"`
	Label      string `json:"label,omitempty"`
	Caption    string `json:"caption,omitempty"`
	ImgKey     string `json:"img_key,omitempty"`
	PreviewURL string `json:"preview_url,omitempty"`

	Unavailable bool `json:"unavailable,omitempty"`
}

func (view *View) Clone() *View {
	if view == nil {
		return nil
	}
	return &View{Screenshots: slices.Clone(view.Screenshots), Metrics: slices.Clone(view.Metrics), Links: slices.Clone(view.Links)}
}

func (ve *Evidence) HasAny() bool {
	if ve == nil {
		return false
	}
	return len(ve.Screenshots) > 0 || len(ve.Metrics) > 0 || len(ve.Links) > 0
}

func (ve *Evidence) Clone() *Evidence {
	if ve == nil {
		return nil
	}
	cp := &Evidence{}
	if len(ve.Screenshots) > 0 {
		cp.Screenshots = append([]Screenshot(nil), ve.Screenshots...)
	}
	if len(ve.Metrics) > 0 {
		cp.Metrics = append([]Metric(nil), ve.Metrics...)
	}
	if len(ve.Links) > 0 {
		cp.Links = append([]Link(nil), ve.Links...)
	}
	return cp
}

func (ve *Evidence) PolicyText() string {
	if !ve.HasAny() {
		return ""
	}
	var parts []string
	for _, ss := range ve.Screenshots {
		if ss.Label != "" {
			parts = append(parts, ss.Label)
		}
		if ss.Caption != "" {
			parts = append(parts, ss.Caption)
		}
		if ss.PreviewURL != "" {
			parts = append(parts, ss.PreviewURL)
		}
	}
	for _, m := range ve.Metrics {
		parts = append(parts, m.Metric, m.Before, m.After, m.Delta)
	}
	for _, lk := range ve.Links {
		parts = append(parts, lk.Label, lk.URL)
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func (ve *Evidence) ToTodoView() *View {
	if !ve.HasAny() {
		return nil
	}
	out := &View{}
	for i, ss := range ve.Screenshots {
		if i >= MaxScreenshots {
			break
		}
		if ss.TodoImage != "" {
			continue
		}
		var item ViewShot
		item.Label = displayText(ss.Label, LabelMaxRunes)
		item.Caption = displayText(ss.Caption, visualEvidenceCaptionMaxRunes)
		if botcard.ValidImageKey(strings.TrimSpace(ss.ImgKey)) {
			item.ImgKey = strings.TrimSpace(ss.ImgKey)
		}
		if u, ok := botcard.NormalizeVisualURL(strings.TrimSpace(ss.PreviewURL)); ok {
			item.PreviewURL = u
		}
		source := ss.Path
		if ss.Committed {
			source = "committed"
		} else if source == "" {
			source = ss.EvidenceID
		}
		item.Unavailable, item.FileIndex = ViewPlacement(ss.ImgKey, ss.UploadError, source, i)
		if item.Unavailable || item.FileIndex > 0 || item.Label != "" || item.Caption != "" || item.ImgKey != "" || item.PreviewURL != "" {
			out.Screenshots = append(out.Screenshots, item)
		}
	}
	for i, m := range ve.Metrics {
		if i >= visualEvidenceMaxMetrics {
			break
		}
		row := Metric{
			Metric: decisionformat.ClipWordSafe(textfmt.OneLine(m.Metric), visualEvidenceMetricMaxRunes),
			Before: decisionformat.ClipWordSafe(textfmt.OneLine(m.Before), MetricValueMaxRunes),
			After:  decisionformat.ClipWordSafe(textfmt.OneLine(m.After), MetricValueMaxRunes),
			Delta:  decisionformat.ClipWordSafe(textfmt.OneLine(m.Delta), MetricDeltaMaxRunes),
			Status: NormalizeMetricStatus(m.Status),
		}
		if row.Metric != "" && (row.Before != "" || row.After != "") {
			out.Metrics = append(out.Metrics, row)
		}
	}
	seenLinks := map[string]bool{}
	for _, lk := range ve.Links {
		if len(out.Links) >= visualEvidenceMaxLinks {
			break
		}
		u, ok := botcard.NormalizeVisualURL(strings.TrimSpace(lk.URL))
		if !ok || seenLinks[u] {
			continue
		}
		seenLinks[u] = true
		label := decisionformat.ClipWordSafe(textfmt.OneLine(lk.Label), LabelMaxRunes)
		if label == "" {
			label = LinkFallbackLabel(u)
		}
		out.Links = append(out.Links, Link{
			Label: label,
			URL:   u,
			Kind:  NormalizeLinkKind(lk.Kind),
		})
	}
	if len(out.Screenshots) == 0 && len(out.Metrics) == 0 && len(out.Links) == 0 {
		return nil
	}
	return out
}

var fileReference = regexp.MustCompile(`(?i)(?:file://|(?:^|[\s("'` + "`" + `])(?:[a-z]:[\\/]|~?/[^/\s]+/|\.\.?/))`)

func displayText(raw string, limit int) string {
	if fileReference.MatchString(raw) {
		return ""
	}
	return decisionformat.ClipWordSafe(textfmt.OneLine(raw), limit)
}

func Validate(in *Evidence) (*Evidence, error) {
	if in == nil {
		return nil, nil
	}
	out := &Evidence{}
	for idx, ss := range in.Screenshots {
		if len(out.Screenshots) >= MaxScreenshots {
			return nil, fmt.Errorf("visual_evidence accepts at most %d screenshots", MaxScreenshots)
		}
		item := Screenshot{
			Label:      displayText(ss.Label, LabelMaxRunes),
			Caption:    displayText(ss.Caption, visualEvidenceCaptionMaxRunes),
			ImgKey:     strings.TrimSpace(ss.ImgKey),
			Path:       strings.TrimSpace(ss.Path),
			MachineID:  strings.TrimSpace(ss.MachineID),
			EvidenceID: strings.TrimSpace(ss.EvidenceID),
		}
		if ss.TodoImage != "" || ss.Committed || ss.UploadError != "" || item.Path != "" && item.EvidenceID != "" {
			return nil, fmt.Errorf("visual_evidence.screenshots[%d]: invalid source", idx)
		}
		if item.Path != "" {
			if strings.Contains(ss.Label, item.Path) {
				item.Label = ""
			}
			if strings.Contains(ss.Caption, item.Path) {
				item.Caption = ""
			}
		}
		if item.ImgKey != "" && !botcard.ValidImageKey(item.ImgKey) {
			return nil, fmt.Errorf("visual_evidence.screenshots[%d].img_key: invalid Feishu img_key format", idx)
		}
		if rawPreview := strings.TrimSpace(ss.PreviewURL); rawPreview != "" {
			norm, ok := botcard.NormalizeVisualURL(rawPreview)
			if !ok {
				return nil, fmt.Errorf("visual_evidence.screenshots[%d].preview_url: must be a valid http(s) URL without whitespace or control characters", idx)
			}
			item.PreviewURL = norm
		}
		if item.Path != "" {
			cleanPath, err := ValidateImagePathSyntax(item.Path)
			if err != nil {
				return nil, fmt.Errorf("visual_evidence.screenshots[%d].path: %w", idx, err)
			}
			item.Path = cleanPath
		}
		if item.ImgKey == "" && item.Path == "" && item.PreviewURL == "" && item.EvidenceID == "" {
			return nil, fmt.Errorf("visual_evidence.screenshots[%d]: supply img_key, path, evidence_id or preview_url", idx)
		}
		out.Screenshots = append(out.Screenshots, item)
	}

	for idx, m := range in.Metrics {
		if len(out.Metrics) >= visualEvidenceMaxMetrics {
			break
		}
		metric := displayText(m.Metric, visualEvidenceMetricMaxRunes)
		before := displayText(m.Before, MetricValueMaxRunes)
		after := displayText(m.After, MetricValueMaxRunes)
		delta := displayText(m.Delta, MetricDeltaMaxRunes)
		rawStatus := strings.TrimSpace(m.Status)
		status := NormalizeMetricStatus(rawStatus)
		if rawStatus != "" && status == "" {
			return nil, fmt.Errorf("visual_evidence.metrics[%d].status: must be one of improved, regressed, unchanged, pass, fail, warn", idx)
		}
		if metric == "" || (before == "" && after == "") {
			return nil, fmt.Errorf("visual_evidence.metrics[%d]: metric and at least one of before/after are required", idx)
		}
		out.Metrics = append(out.Metrics, Metric{
			Metric: metric,
			Before: before,
			After:  after,
			Delta:  delta,
			Status: status,
		})
	}

	seenURLs := map[string]bool{}
	for idx, lk := range in.Links {
		if len(out.Links) >= visualEvidenceMaxLinks {
			break
		}
		rawURL := strings.TrimSpace(lk.URL)
		normURL, ok := botcard.NormalizeVisualURL(rawURL)
		if !ok {
			return nil, fmt.Errorf("visual_evidence.links[%d].url: must be a valid http(s) URL without whitespace or control characters", idx)
		}
		rawKind := lk.Kind
		kind := NormalizeLinkKind(rawKind)
		if strings.TrimSpace(string(rawKind)) != "" && kind == "" {
			return nil, fmt.Errorf("visual_evidence.links[%d].kind: must be one of preview, recording, report, dashboard, diff", idx)
		}
		if seenURLs[normURL] {
			continue
		}
		seenURLs[normURL] = true
		label := displayText(lk.Label, LabelMaxRunes)
		if label == "" {
			label = LinkFallbackLabel(normURL)
		}
		out.Links = append(out.Links, Link{
			Label: label,
			URL:   normURL,
			Kind:  kind,
		})
	}

	if !out.HasAny() {
		return nil, nil
	}
	return out, nil
}
