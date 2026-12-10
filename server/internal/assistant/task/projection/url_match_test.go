package projection_test

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

func TestURLMatch(t *testing.T) {
	hosts := map[string]string{"github.example.com": "github", "gitlab.example.com:8443": "gitlab"}
	for _, tc := range []struct{ in, want string }{
		{"http://WWW.GitHub.com/Example/Repo/issues/0007/?utm_source=inbox#comment-1", "https://github.com/example/repo/issues/7"},
		{"https://github.com/Example/Repo/pull/7/files?diff=split#L5", "https://github.com/example/repo/pull/7"},
		{"https://api.github.com/repos/Example/Repo/pulls/7?token=ignored", "https://github.com/example/repo/pull/7"},
		{"https://github.com:443/example/repo/commit/ABCDEF123#diff-1", "https://github.com/example/repo/commit/abcdef123"},
		{"https://github.com/example/repo/compare/main...Feature/Case?expand=1#L1", "https://github.com/example/repo/compare/main...Feature/Case"},
		{"https://gitlab.com/Group/Sub/Repo/-/issues/8?notification=1#note_3", "https://gitlab.com/group/sub/repo/-/issues/8"},
		{"https://gitlab.com/Group/Sub/Repo/-/merge_requests/8/diffs", "https://gitlab.com/group/sub/repo/-/merge_requests/8"},
		{"https://gitlab.com/Group/Sub/Repo/merge_requests/8", "https://gitlab.com/group/sub/repo/-/merge_requests/8"},
		{"https://gitlab.com/group/repo/-/commit/abcdef123#note_4", "https://gitlab.com/group/repo/-/commit/abcdef123"},
		{"https://gitlab.com/group/repo/-/compare?to=Feature&from=main&utm_medium=inbox", "https://gitlab.com/group/repo/-/compare/main...Feature"},
		{"https://gitlab.com/group/repo/-/compare/main...Feature?straight=true&from_project_id=3&tracking=x", "https://gitlab.com/group/repo/-/compare/main...Feature?from_project_id=3&straight=true"},
		{"https://github.example.com/Example/Repo/pull/9#comment", "https://github.example.com/example/repo/pull/9"},
		{"http://github.example.com/Example/Repo/issues/9", "http://github.example.com/example/repo/issues/9"},
		{"https://gitlab.example.com:8443/team/sub/repo/-/merge_requests/9", "https://gitlab.example.com:8443/team/sub/repo/-/merge_requests/9"},
		{"https://unknown.example.com/example/repo/pull/9", ""},
		{"https://gitlab.example.com/team/repo/-/merge_requests/9", ""},
		{"https://me@example.com@github.com/example/repo/pull/9", ""},
		{"ftp://github.com/example/repo/pull/9", ""},
		{"https://github.com/example/repo/issues/0", ""},
		{"https://github.com/example/repo/issues/9junk", ""},
		{"https://github.com/example/repo/commit/main", ""},
		{"https://github.com/example/repo/compare/main...", ""},
		{"https://github.com/example/repo/issues/9/../10", ""},
		{"https://github.com/example%2frepo/issues/9", ""},
		{"https://github.com/example/repo/tree/main", ""},
		{"https://github.com/example/repo/-/issues/9", ""},
	} {
		t.Run(tc.in, func(t *testing.T) {
			if got := projection.URLMatch(tc.in, hosts); got != tc.want {
				t.Fatalf("canonical=%q, want %q", got, tc.want)
			}
			if tc.want != "" && projection.URLMatch(tc.want, hosts) != tc.want {
				t.Fatal("canonical URL is not idempotent")
			}
		})
	}
}

func TestURLMatchesArePairsNotOwnershipChoices(t *testing.T) {
	const pr = "https://github.com/example/repo/pull/7"
	tasks := map[string][]string{"a": {pr, "See [change](" + pr + "#one)."}, "b": projection.RecordedTaskURLs("Task without a URL in its text", []repositorywire.TaskRepository{{Links: []repositorywire.TaskLink{{CanonicalURL: pr}}}}), "case": {"https://github.com/example/repo/compare/main...Feature"}}
	items := map[string][]string{"item": {"New comment: " + pr + "?noise=1#two", pr}, "different-ref": {"https://github.com/example/repo/compare/main...feature"}, "different-repo": {"https://github.com/other/repo/pull/7"}}
	want := map[[2]string]string{{"a", "item"}: pr, {"b", "item"}: pr}
	if got := projection.MatchInboxURLs(tasks, items, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("matches=%v", got)
	}
}
