package teamadapt

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

type defaultDigest struct{}

func prefix(text string, limit int) string {
	for index := range text {
		if limit == 0 {
			return text[:index]
		}
		limit--
	}
	return text
}

func excerpt(text string, head, tail int) string {
	end := len(text)
	for range tail {
		_, size := utf8.DecodeLastRuneInString(text[:end])
		end -= size
	}
	return prefix(text, head) + "\n…\n" + text[end:]
}

// Build limits the encoded record too. With bounded labels and no links,
// 1100 runes always fit even when each requires a six-byte JSON escape.
func (defaultDigest) Build(input Record) Record {
	result := Record{RouteKey: prefix(input.RouteKey, len("project:")+128), Status: input.Status, Text: input.Text}
	switch result.Status {
	case "done", "needs_you", "failed", "working":
	default:
		result.Status = "unknown"
	}
	result.Truncated = result.RouteKey != input.RouteKey || result.Status != input.Status
	if utf8.RuneCountInString(input.Text) > 1500 {
		result.Text = excerpt(input.Text, 900, 500)
		result.Truncated = true
	}
	seen := make(map[string]bool)
	for _, raw := range input.Links {
		link := prefix(raw, 300)
		if link == "" || seen[link] {
			continue
		}
		if len(result.Links) == 5 {
			result.Truncated = true
			break
		}
		seen[link] = true
		result.Links = append(result.Links, strings.Clone(link))
		result.Truncated = result.Truncated || raw != link
	}
	for {
		encoded, err := json.Marshal(result)
		if err == nil && len(encoded) < 8<<10 {
			return result
		}
		result.Truncated = true
		if count := len(result.Links); count > 0 {
			result.Links = result.Links[:count-1]
			continue
		}
		result.Text = excerpt(input.Text, 700, 400)
		return result
	}
}

// RenderDigest prepares one plain-text prompt segment in Text, including the header and links.
func RenderDigest(summary Record) Record {
	var text strings.Builder
	text.WriteString("[digest route=" + summary.RouteKey + " status=" + summary.Status + "]")
	if summary.Text != "" {
		text.WriteString("\n" + summary.Text)
	}
	for _, link := range summary.Links {
		text.WriteString("\nLink: " + link)
	}
	visible := prefix(text.String(), 2000)
	return Record{Text: visible, Truncated: summary.Truncated || len(visible) < text.Len()}
}
