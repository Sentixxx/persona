package sessiontree

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

// ShouldHandover reports whether a parent tree node should initiate context handover:
//   - non-terminal, not hibernated, not already waiting for handover
//   - parent node (hasChildren)
//   - idle with nothing queued
//   - context usage >= HandoverContextPct (default 60%)
func ShouldHandover(node proto.SessionTreeNode, contextTokens, contextWindow int, idle bool, queuedCount int, hasChildren bool, cfg proto.SessionTreeRuntimeConfig) bool {
	if !hasChildren || node.State.Terminal() || node.Hibernated || node.HandoverPending {
		return false
	}
	if !idle || queuedCount > 0 {
		return false
	}
	if contextTokens <= 0 || contextWindow <= 0 {
		return false
	}
	norm := NormalizeRuntimeConfig(cfg)
	// Use exact integer arithmetic: contextTokens * 100 >= contextWindow * pct.
	return int64(contextTokens)*100 >= int64(contextWindow)*int64(norm.HandoverContextPct)
}

// HandoverPrompt returns the structured prompt asking a long-lived parent to write its handover snapshot.
func HandoverPrompt(node proto.SessionTreeNode, openChildren []string) string {
	var b strings.Builder
	b.WriteString("Your session context usage has passed the handover threshold while idle. ")
	b.WriteString("Write a concise handover snapshot for your continuation session with these sections:\n")
	b.WriteString("1. State: current goal and progress\n")
	b.WriteString("2. Decisions: settled choices and constraints\n")
	b.WriteString("3. Open Children: active/waiting child sessions and their status\n")
	b.WriteString("4. Next Steps: immediate actions for the continuation session\n")
	if len(openChildren) > 0 {
		b.WriteString("\nTracked open children:\n")
		for _, ch := range openChildren {
			if c := strings.TrimSpace(ch); c != "" {
				b.WriteString("- " + c + "\n")
			}
		}
	}
	if node.Title != "" {
		b.WriteString(fmt.Sprintf("\nTree node: %s (%s)\n", node.Title, node.EntityRef()))
	}
	return b.String()
}

// AssembleHandoverArtifact formats snapshot into a startup context artifact guaranteed to fit
// within budgetBytes (default 10 KB = 10240 bytes) using UTF-8-safe truncation.
func AssembleHandoverArtifact(snapshot proto.SessionTreeHandoverSnapshot, budgetBytes int) string {
	if budgetBytes <= 0 {
		budgetBytes = DefaultHandoverBudgetBytes
	}
	var sections []string
	header := "# Session Handover Snapshot"
	if snapshot.NodeRef != "" {
		header += " (" + string(snapshot.NodeRef) + ")"
	}
	sections = append(sections, header)

	if st := strings.TrimSpace(snapshot.State); st != "" {
		sections = append(sections, "## State\n"+st)
	}
	if bullets := formatBulletSection("## Decisions", snapshot.Decisions); bullets != "" {
		sections = append(sections, bullets)
	}
	if bullets := formatBulletSection("## Open Children", snapshot.OpenChildren); bullets != "" {
		sections = append(sections, bullets)
	}
	if bullets := formatBulletSection("## Next Steps", snapshot.NextSteps); bullets != "" {
		sections = append(sections, bullets)
	}
	if notes := strings.TrimSpace(snapshot.ExtraNotes); notes != "" {
		sections = append(sections, "## Notes\n"+notes)
	}
	full := strings.Join(sections, "\n\n")
	return trimUTF8Bytes(full, budgetBytes)
}

func formatBulletSection(heading string, items []string) string {
	var lines []string
	for _, raw := range items {
		if s := strings.TrimSpace(raw); s != "" {
			lines = append(lines, "- "+s)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return heading + "\n" + strings.Join(lines, "\n")
}

// trimUTF8Bytes trims s to at most limit bytes on a valid UTF-8 rune boundary,
// appending a short marker when truncated while staying strictly <= limit bytes.
func trimUTF8Bytes(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	const marker = "\n...[truncated]"
	if limit <= len(marker) {
		end := limit
		for end > 0 && !utf8.RuneStart(s[end]) {
			end--
		}
		return s[:end]
	}
	cut := limit - len(marker)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimRight(s[:cut], " \t\n\r") + marker
}
