package repository

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/taskwatch/taskwatchwire"
)

// GitLabReview asks GET /api/v4/projects/<encoded path>/merge_requests/<iid> (field names as GitLab's REST docs give
// them, doc/api/merge_requests.md "Retrieve a merge request"), sends the token only in PRIVATE-TOKEN, and maps the
// documented states; an answer about another merge request, or a status other than 200, is never a state.
func TestGitLabReview(t *testing.T) {
	const mr = "https://gitlab.example.test/group/sub/project/-/merge_requests/17"
	id, link, err := ParseTaskLink(mr)
	if err != nil || id.Provider != GitLab {
		t.Fatalf("%+v %v", id, err)
	}
	answer := func(state, extra string) string {
		return `{"iid":17,"state":"` + state + `","web_url":"` + mr + `"` + extra + `}`
	}
	terminalAt := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		name, body, token, want, code string
		status                        int
		terminalAt                    time.Time
	}{
		{name: "opened", body: answer("opened", `,"merge_commit_sha":null`), want: "open"},
		{name: "locked is still being merged", body: answer("locked", ""), want: "open"},
		{name: "closed", body: answer("closed", `,"closed_at":"2026-01-02T03:04:05Z"`), want: "closed", terminalAt: terminalAt},
		{name: "merged", body: answer("merged", `,"merge_commit_sha":"abc123","merged_at":"2026-01-02T03:04:05Z"`), want: "merged", token: "secret-token", terminalAt: terminalAt},
		{name: "merged by squash", body: answer("merged", `,"merge_commit_sha":null,"squash_commit_sha":"def456"`), want: "merged"},
		{name: "unknown state", body: answer("draft", ""), code: "inconclusive"},
		{name: "another merge request", body: `{"iid":18,"state":"merged","web_url":"https://gitlab.example.test/group/sub/project/-/merge_requests/18"}`, code: "inconclusive"},
		{name: "another project", body: `{"iid":17,"state":"merged","web_url":"https://gitlab.example.test/group/other/-/merge_requests/17"}`, code: "inconclusive"},
		{name: "hidden or missing", status: 404, body: `{"message":"404 Not found"}`, code: "unavailable"},
		{name: "bad token", status: 401, body: `{}`, token: "stale", code: "authentication"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Checker{transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != "https://gitlab.example.test/api/v4/projects/group%2Fsub%2Fproject/merge_requests/17" {
					t.Errorf("asked %s", req.URL)
				}
				if got := req.Header.Get("PRIVATE-TOKEN"); got != tc.token || req.Header.Get("Authorization") != "" {
					t.Errorf("token header %q, want %q", got, tc.token)
				}
				status := tc.status
				if status == 0 {
					status = 200
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(tc.body)), Request: req}, nil
			})}
			got, err := c.GitLabReview(context.Background(), id, link, tc.token)
			var ce *CheckError
			switch {
			case tc.code != "":
				if !errors.As(err, &ce) || ce.Code != tc.code {
					t.Fatalf("%+v %v, want %s", got, err, tc.code)
				}
			case err != nil || got.State != tc.want:
				t.Fatalf("%+v %v, want %s", got, err, tc.want)
			case tc.want == "merged" && got.MergeCommit == "":
				t.Fatalf("merged without its commit: %+v", got)
			case !got.TerminalAt.Equal(tc.terminalAt):
				t.Fatalf("terminal time %v, want %v", got.TerminalAt, tc.terminalAt)
			}
		})
	}
	// Only a GitLab merge request is asked about.
	c := Checker{transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("asked")
		return nil, nil
	})}
	issue := link
	issue.Kind = "issue"
	gh, ghLink, _ := ParseTaskLink("https://github.com/o/r/pull/1")
	for _, bad := range []struct {
		id   Identity
		link TaskLink
	}{{id, issue}, {gh, ghLink}} {
		if _, err := c.GitLabReview(context.Background(), bad.id, bad.link, ""); err == nil {
			t.Errorf("%+v %+v: read", bad.id, bad.link)
		}
	}
}

// GitLabMRState reads the head pipeline from the merge request and the approval from its approvals endpoint; an
// approvals read that fails leaves the approval unknown instead of failing the state.
func TestGitLabMRState(t *testing.T) {
	const mr = "https://gitlab.example.test/group/project/-/merge_requests/9"
	id, link, err := ParseTaskLink(mr)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, mrBody, approvals string
		approvalStatus          int
		want                    taskwatchwire.MRSnapshot
	}{
		{name: "running, not approved", mrBody: `{"iid":9,"state":"opened","sha":"abc","web_url":"` + mr + `","head_pipeline":{"status":"running"}}`,
			approvals: `{"approved":false,"approved_by":[]}`, want: taskwatchwire.MRSnapshot{State: "open", HeadSHA: "abc", CI: "running", Review: "pending", Approvals: 0}},
		{name: "failed, approved twice", mrBody: `{"iid":9,"state":"opened","sha":"abc","web_url":"` + mr + `","head_pipeline":{"status":"failed"}}`,
			approvals: `{"approved":true,"approved_by":[{"user":{"id":1}},{"user":{"id":2}}]}`, want: taskwatchwire.MRSnapshot{State: "open", HeadSHA: "abc", CI: "failed", Review: "approved", Approvals: 2}},
		{name: "merged, no pipeline, approvals hidden", mrBody: `{"iid":9,"state":"merged","sha":"def","web_url":"` + mr + `","head_pipeline":null}`,
			approvalStatus: 403, approvals: `{}`, want: taskwatchwire.MRSnapshot{State: "merged", HeadSHA: "def", CI: "none", Approvals: -1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Checker{transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				body, status := tc.mrBody, 200
				switch req.URL.String() {
				case "https://gitlab.example.test/api/v4/projects/group%2Fproject/merge_requests/9":
				case "https://gitlab.example.test/api/v4/projects/group%2Fproject/merge_requests/9/approvals":
					body, status = tc.approvals, tc.approvalStatus
					if status == 0 {
						status = 200
					}
				default:
					t.Errorf("asked %s", req.URL)
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})}
			got, err := c.GitLabMRState(context.Background(), id, link, "")
			if err != nil || got != tc.want {
				t.Fatalf("got %+v %v, want %+v", got, err, tc.want)
			}
		})
	}
}
