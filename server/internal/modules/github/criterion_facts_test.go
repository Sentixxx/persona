package github

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/connectorwire"
)

type criterionTransport struct{ paths []string }

func (t *criterionTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.paths = append(t.paths, r.URL.Path)
	body := `[]`
	switch r.URL.Path {
	case api12:
		body = `{"title":"Change","state":"open","head":{"sha":"head-v2"},"html_url":"https://github.com/example-org/example-repo/pull/12"}`
	case "/repos/example-org/example-repo/issues/12":
		body = `{"comments":0}`
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}
func TestExistingInboxPRFetchEmitsCriterionFacts(t *testing.T) {
	transport := &criterionTransport{}
	c := New(Config{}, "", nil)
	c.client = &http.Client{Transport: transport}
	c.token = "test-token"
	var n notification
	n.Subject.Type = "PullRequest"
	n.Subject.URL = "https://api.github.com" + api12
	thing, err := c.describe(t.Context(), n, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if thing.PRHeadOID != connectorwire.GitCommitID("head-v2") || thing.PRObservedAt == nil || thing.PRObservedAt.IsZero() || thing.ThreadState != "open" {
		t.Fatalf("missing provider facts: %+v", thing)
	}
	// These are describe's existing PR, issue-comment-count, comments and reviews
	// requests. Adding criterion facts must not introduce another provider read.
	if len(transport.paths) != 4 {
		t.Fatalf("extra provider request: %v", transport.paths)
	}
}
