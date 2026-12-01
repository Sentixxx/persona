package sessiontree

import (
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// SummarizeDiffFiles aggregates node-side git status/numstat file records into a concise
// uncommitted worktree diff summary. Isolated worktrees are never auto-committed; any changed
// or untracked file sets Dirty=true so the parent can review the diff.
func SummarizeDiffFiles(files []proto.SessionTreeDiffFile) proto.SessionTreeDiffSummary {
	var out proto.SessionTreeDiffSummary
	if len(files) == 0 {
		out.Summary = "clean (0 files changed)"
		return out
	}
	seen := make(map[string]bool, len(files))
	for _, f := range files {
		p := strings.TrimSpace(f.Path)
		if p == "" {
			continue
		}
		if !seen[p] {
			seen[p] = true
			out.FilesChanged++
		}
		if f.Binary {
			out.BinaryFiles++
		} else {
			if f.Added > 0 {
				out.Added += f.Added
			}
			if f.Deleted > 0 {
				out.Deleted += f.Deleted
			}
		}
	}
	if out.FilesChanged == 0 {
		out.Summary = "clean (0 files changed)"
		return out
	}
	out.Dirty = true
	noun := "files"
	if out.FilesChanged == 1 {
		noun = "file"
	}
	summary := fmt.Sprintf("%d %s changed (+%d/-%d)", out.FilesChanged, noun, out.Added, out.Deleted)
	if out.BinaryFiles > 0 {
		binNoun := "binary files"
		if out.BinaryFiles == 1 {
			binNoun = "binary file"
		}
		summary += fmt.Sprintf(", %d %s", out.BinaryFiles, binNoun)
	}
	out.Summary = summary
	return out
}

// FormatArtifactSummaryWithDiff combines an optional report summary with a computed diff summary
// without duplicating the diff line if it is already present.
func FormatArtifactSummaryWithDiff(existing string, diff proto.SessionTreeDiffSummary) string {
	base := strings.TrimSpace(existing)
	diffText := strings.TrimSpace(diff.Summary)
	if diffText == "" {
		return base
	}
	if base == "" {
		return diffText
	}
	if strings.Contains(base, diffText) {
		return base
	}
	return base + " | " + diffText
}
