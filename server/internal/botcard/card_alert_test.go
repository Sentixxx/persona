package botcard

import (
	"strings"
	"testing"
)

func TestCardMarkdownRewritesGitHubAlertsOutsideCode(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{
			name: "standalone warning",
			in:   "> [!WARNING]\n> Circuit breaker tripped.",
			want: "> **Warning:**\n> Circuit breaker tripped.",
		},
		{
			name: "all alert kinds and inline text",
			in: strings.Join([]string{
				"> [!note] background",
				"> [!Tip]",
				"> [!IMPORTANT] critical step",
				"> [!caution] high risk",
			}, "\n"),
			want: strings.Join([]string{
				"> **Note:** background",
				"> **Tip:**",
				"> **Important:** critical step",
				"> **Caution:** high risk",
			}, "\n"),
		},
		{
			name: "regular blockquote unchanged",
			in:   "> Plain quote with [!UNKNOWN] token",
			want: "> Plain quote with [!UNKNOWN] token",
		},
		{
			name: "fenced code block unchanged",
			in:   "```markdown\n> [!WARNING]\n> keep verbatim\n```\n\n> [!NOTE]\n> outside",
			want: "```markdown\n> [!WARNING]\n> keep verbatim\n```\n\n> **Note:**\n> outside",
		},
		{
			name: "four-space indented code block unchanged",
			in:   "    > [!WARNING]\n    > keep indented code",
			want: "    > [!WARNING]\n    > keep indented code",
		},
		{
			name: "tab-indented code block unchanged",
			in:   "\t> [!NOTE]\n\t> keep tab code",
			want: "\t> [!NOTE]\n\t> keep tab code",
		},
		{
			name: "up to three spaces blockquote rewritten",
			in:   "   > [!TIP] still a quote",
			want: "   > **Tip:** still a quote",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CardMarkdown(tc.in); got != tc.want {
				t.Fatalf("CardMarkdown(%q):\n got %q\nwant %q", tc.in, got, tc.want)
			}
		})
	}
}
