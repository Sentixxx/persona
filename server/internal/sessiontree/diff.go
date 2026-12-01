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

// UntrackedDiffStats counts lines in a full diff against an empty file.
func UntrackedDiffStats(diff string) (int, bool) {
	added := 0
	inHunk := false
	for line := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "Binary files "), line == "GIT binary patch":
			return 0, true
		case strings.HasPrefix(line, "@@ "):
			inHunk = true
		case inHunk && strings.HasPrefix(line, "+"):
			added++
		}
	}
	return added, false
}

// FormatArtifactSummaryWithDiff replaces the previous generated diff summary, if present.
func FormatArtifactSummaryWithDiff(existing string, diff proto.SessionTreeDiffSummary) string {
	base := strings.TrimSpace(existing)
	diffText := strings.TrimSpace(diff.Summary)
	if diffText == "" {
		return base
	}
	parts := strings.Split(base, " | ")
	for len(parts) > 0 && isGeneratedDiffSummary(parts[len(parts)-1]) {
		parts = parts[:len(parts)-1]
	}
	base = strings.Join(parts, " | ")
	if base == "" {
		return diffText
	}
	return base + " | " + diffText
}

func isGeneratedDiffSummary(text string) bool {
	if text == "clean (0 files changed)" {
		return true
	}
	var files, added, deleted int
	format := "%d files changed (+%d/-%d)"
	if strings.Contains(text, " file changed ") {
		format = "%d file changed (+%d/-%d)"
	}
	n, _ := fmt.Sscanf(text, format, &files, &added, &deleted)
	return n == 3
}
