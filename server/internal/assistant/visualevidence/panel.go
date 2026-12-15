package visualevidence

import (
	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
	"strings"
)

func EvidenceSummary(l i18n.Lang, ve *Evidence) string {
	if !ve.HasAny() {
		return ""
	}
	links := make([]string, len(ve.Links))
	for i, lk := range ve.Links {
		links[i] = lk.URL
	}
	return Summary(l, min(len(ve.Screenshots), MaxScreenshots),
		len(visualMetricRowsFiltered(ve)), UniqueLinkCount(links, visualEvidenceMaxLinks))
}

func EvidenceCue(l i18n.Lang, ve *Evidence) string {
	return MetaCue(l, EvidenceSummary(l, ve))
}

func EvidenceTitle(l i18n.Lang, ve *Evidence, hasFollowUp bool) string {
	return PanelTitle(l, EvidenceSummary(l, ve), hasFollowUp)
}

func visualLinkKindLabel(l i18n.Lang, kind string) string {
	return LinkKindLabel(l, kind)
}

func visualMetricRowsFiltered(ve *Evidence) []Metric {
	if ve == nil || len(ve.Metrics) == 0 {
		return nil
	}
	rows := make([]Metric, 0, min(len(ve.Metrics), visualEvidenceMaxMetrics))
	for _, m := range ve.Metrics {
		if len(rows) >= visualEvidenceMaxMetrics {
			break
		}
		metric := decisionformat.ClipWordSafe(textfmt.OneLine(m.Metric), visualEvidenceMetricMaxRunes)
		before := decisionformat.ClipWordSafe(textfmt.OneLine(m.Before), MetricValueMaxRunes)
		after := decisionformat.ClipWordSafe(textfmt.OneLine(m.After), MetricValueMaxRunes)
		if metric == "" || (before == "" && after == "") {
			continue
		}
		rows = append(rows, Metric{
			Metric: metric,
			Before: before,
			After:  after,
			Delta:  decisionformat.ClipWordSafe(textfmt.OneLine(m.Delta), MetricDeltaMaxRunes),
			Status: NormalizeMetricStatus(m.Status),
		})
	}
	return rows
}

func visualMetricsColumnElements(l i18n.Lang, rows []Metric) []map[string]any {
	if len(rows) == 0 {
		return nil
	}
	hasDelta := false
	for _, r := range rows {
		if r.Delta != "" || r.Status != "" {
			hasDelta = true
			break
		}
	}
	headers := []string{
		i18n.T(l, "assistant-reports.decision_visual_col_metric"),
		i18n.T(l, "assistant-reports.decision_visual_col_before"),
		i18n.T(l, "assistant-reports.decision_visual_col_after"),
	}
	weights := []int{2, 1, 1}
	if hasDelta {
		headers = append(headers, i18n.T(l, "assistant-reports.decision_visual_col_delta"))
		weights = append(weights, 1)
	}
	out := make([]map[string]any, 0, len(rows)+1)
	if hdr := botcard.MetricColumnsRow(headers, weights, true); hdr != nil {
		out = append(out, hdr)
	}
	for _, r := range rows {
		cells := []string{r.Metric, r.Before, r.After}
		if hasDelta {
			cells = append(cells, FormatMetricDelta(r.Delta, r.Status))
		}
		if rowEl := botcard.MetricColumnsRow(cells, weights, false); rowEl != nil {
			out = append(out, rowEl)
		}
	}
	return out
}

func visualMetricsBulletMarkdown(l i18n.Lang, rows []Metric) string {
	if len(rows) == 0 {
		return ""
	}
	lines := []string{i18n.T(l, "assistant-reports.decision_visual_metrics_heading")}
	for _, r := range rows {
		line := "- **" + botcard.EscapeMarkdownSafe(r.Metric) + "**: " +
			botcard.EscapeMarkdownSafe(r.Before) + " → " + botcard.EscapeMarkdownSafe(r.After)
		if d := FormatMetricDelta(r.Delta, r.Status); d != "" {
			line += " (" + botcard.EscapeMarkdownSafe(d) + ")"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func visualScreenshotElements(l i18n.Lang, ve *Evidence, withHeading bool) []map[string]any {
	if ve == nil {
		return nil
	}
	return ScreenshotElements(l, len(ve.Screenshots), withHeading, func(i int) (string, string, string, string, string) {
		ss := ve.Screenshots[i]
		return ss.Label, ss.Caption, ss.PreviewURL, ss.ImgKey, ss.UploadError
	})
}

func visualEvidencePanelElements(l i18n.Lang, ve *Evidence, useColumns bool) []map[string]any {
	if !ve.HasAny() {
		return nil
	}
	var els []map[string]any

	if rows := visualMetricRowsFiltered(ve); len(rows) > 0 {
		if useColumns {
			els = append(els, botcard.MarkdownBlock(i18n.T(l, "assistant-reports.decision_visual_metrics_heading")))
			els = append(els, visualMetricsColumnElements(l, rows)...)
		} else {
			els = append(els, botcard.MarkdownBlock(visualMetricsBulletMarkdown(l, rows)))
		}
	}

	els = append(els, visualScreenshotElements(l, ve, true)...)

	if len(ve.Links) > 0 {
		var linkLines []string
		seen := map[string]bool{}
		for _, lk := range ve.Links {
			if len(linkLines) >= visualEvidenceMaxLinks {
				break
			}
			safeURL, ok := botcard.NormalizeVisualURL(strings.TrimSpace(lk.URL))
			if !ok || seen[safeURL] {
				continue
			}
			seen[safeURL] = true
			label := decisionformat.ClipWordSafe(textfmt.OneLine(lk.Label), LabelMaxRunes)
			if label == "" {
				label = LinkFallbackLabel(safeURL)
			}
			kindPrefix := ""
			if kindLabel := visualLinkKindLabel(l, lk.Kind); kindLabel != "" {
				kindPrefix = botcard.EscapeMarkdownSafe(kindLabel) + ": "
			}
			linkLines = append(linkLines, "- "+kindPrefix+"["+botcard.EscapeMarkdownSafe(label)+"]("+safeURL+")")
		}
		if len(linkLines) > 0 {
			block := i18n.T(l, "assistant-reports.decision_visual_links_heading") + "\n" + strings.Join(linkLines, "\n")
			els = append(els, botcard.MarkdownBlock(block))
		}
	}

	return els
}

func AppendPanel(c *botcard.Card, l i18n.Lang, title string, ve *Evidence, detailSections []string, buildTail func(*botcard.Card)) {
	var tailComps, tailBytes int
	if buildTail != nil {
		tailProbe := botcard.NewCard("", "", "")
		buildTail(tailProbe)
		tailComps = botcard.CountComponents(tailProbe.Body.Elements)
		tailBytes = botcard.ElementBytes(buildTail)
	}

	const (
		stampReserveComponents = 4
		stampReserveBytes      = 700
	)
	reserveComponents := tailComps + stampReserveComponents
	reserveBytes := tailBytes + stampReserveBytes
	if ve != nil && len(ve.Screenshots) > 0 {

		shots := &Evidence{Screenshots: ve.Screenshots}
		shotElems := visualScreenshotElements(l, shots, false)
		shotTitle := strings.Trim(i18n.T(l, "assistant-reports.decision_visual_screenshots_heading"), "*")
		probe := botcard.NewCard("", "", "")
		probe.PanelElements(shotTitle, true, shotElems...)
		shotBytes := botcard.ElementBytes(func(tmp *botcard.Card) {
			tmp.PanelElements(shotTitle, true, shotElems...)
		})
		shotComps := botcard.CountComponents(probe.Body.Elements)
		if len(probe.Body.Elements) > 0 &&
			botcard.CountComponents(c.Body.Elements)+shotComps+reserveComponents <= botcard.MaxFeishuCardComponents &&
			len(c.JSON())+shotBytes+reserveBytes <= botcard.MaxBytes {
			c.PanelElements(shotTitle, true, shotElems...)
			veWithoutShots := ve.Clone()
			veWithoutShots.Screenshots = nil
			ve = veWithoutShots
		}
	}
	if !ve.HasAny() {
		if len(detailSections) > 0 {
			c.Panel(title, false, strings.Join(detailSections, "\n\n"))
		}
		return
	}
	baseComps := botcard.CountComponents(c.Body.Elements)
	baseBytes := len(c.JSON())
	fits := func(elems []map[string]any) bool {
		if len(elems) == 0 {
			return false
		}
		probe := botcard.NewCard("", "", "")
		probe.PanelElements(title, false, elems...)
		panelComps := botcard.CountComponents(probe.Body.Elements)
		if baseComps+panelComps+reserveComponents > botcard.MaxFeishuCardComponents {
			return false
		}
		panelBytes := botcard.ElementBytes(func(tmp *botcard.Card) {
			tmp.PanelElements(title, false, elems...)
		})
		return baseBytes+panelBytes+reserveBytes <= botcard.MaxBytes
	}

	buildElems := func(useColumns bool, details []string) []map[string]any {
		var elems []map[string]any
		elems = append(elems, visualEvidencePanelElements(l, ve, useColumns)...)
		if len(details) > 0 {
			elems = append(elems, botcard.MarkdownBlock(strings.Join(details, "\n\n")))
		}
		return elems
	}

	if elems := buildElems(true, detailSections); fits(elems) {
		c.PanelElements(title, false, elems...)
		return
	}

	if elems := buildElems(false, detailSections); fits(elems) {
		c.PanelElements(title, false, elems...)
		return
	}

	keptDetails := append([]string(nil), detailSections...)
	for len(keptDetails) > 0 {
		keptDetails = keptDetails[:len(keptDetails)-1]
		if elems := buildElems(false, keptDetails); fits(elems) {
			c.PanelElements(title, false, elems...)
			return
		}
	}

	vis := visualEvidencePanelElements(l, ve, false)
	for len(vis) > 0 {
		if fits(vis) {
			c.PanelElements(title, false, vis...)
			return
		}
		vis = vis[:len(vis)-1]
	}
}

func Plain(l i18n.Lang, ve *Evidence) string {
	if !ve.HasAny() {
		return ""
	}
	var sections []string
	if rows := visualMetricRowsFiltered(ve); len(rows) > 0 {
		lines := []string{strings.Trim(i18n.T(l, "assistant-reports.decision_visual_metrics_heading"), "*")}
		for _, r := range rows {
			line := "- " + r.Metric + ": " + r.Before + " → " + r.After
			if d := FormatMetricDelta(r.Delta, r.Status); d != "" {
				line += " (" + d + ")"
			}
			lines = append(lines, line)
		}
		sections = append(sections, strings.Join(lines, "\n"))
	}
	limit := min(len(ve.Screenshots), MaxScreenshots)
	var lines []string
	for i := 0; i < limit; i++ {
		ss := ve.Screenshots[i]
		if ss.TodoImage != "" {
			continue // already attached to the to-do; the phone push has no image payload.
		}
		label := decisionformat.ClipWordSafe(textfmt.OneLine(ss.Label), LabelMaxRunes)
		if label == "" {
			label = i18n.T(l, "assistant-reports.decision_visual_screenshot_default", i18n.Args{"n": i + 1})
		}
		line := "- " + label
		if capText := decisionformat.ClipWordSafe(textfmt.OneLine(ss.Caption), visualEvidenceCaptionMaxRunes); capText != "" {
			line += ": " + capText
		}
		if RejectCode(ss.ImgKey, ss.UploadError) != "" {
			line += " — " + i18n.T(l, "assistant-reports.decision_visual_screenshot_unavailable_badge")
		}
		if safeURL, ok := botcard.NormalizeVisualURL(strings.TrimSpace(ss.PreviewURL)); ok {
			line += " (" + safeURL + ")"
		}
		lines = append(lines, line)
	}
	if len(lines) > 0 {
		heading := strings.Trim(i18n.T(l, "assistant-reports.decision_visual_screenshots_heading"), "*")
		sections = append(sections, heading+"\n"+strings.Join(lines, "\n"))
	}
	if len(ve.Links) > 0 {
		seen := map[string]bool{}
		var linkLines []string
		for _, lk := range ve.Links {
			if len(linkLines) >= visualEvidenceMaxLinks {
				break
			}
			safeURL, ok := botcard.NormalizeVisualURL(strings.TrimSpace(lk.URL))
			if !ok || seen[safeURL] {
				continue
			}
			seen[safeURL] = true
			label := decisionformat.ClipWordSafe(textfmt.OneLine(lk.Label), LabelMaxRunes)
			if label == "" {
				label = LinkFallbackLabel(safeURL)
			}
			prefix := ""
			if kindLabel := visualLinkKindLabel(l, lk.Kind); kindLabel != "" {
				prefix = "[" + kindLabel + "] "
			}
			linkLines = append(linkLines, "- "+prefix+label+": "+safeURL)
		}
		if len(linkLines) > 0 {
			sections = append(sections, strings.Trim(i18n.T(l, "assistant-reports.decision_visual_links_heading"), "*")+"\n"+strings.Join(linkLines, "\n"))
		}
	}
	return strings.Join(sections, "\n\n")
}
