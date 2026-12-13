//persona:layer testkit
package supervisetest

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func ReportQuota(t *testing.T, report func(string) proto.ToolResult) {
	t.Helper()
	// Repeated malformed and late-rejected reports must return actionable errors and must NOT consume the 10-in-10m quota.
	rejected := []struct {
		name      string
		payload   string
		wantParts []string
		forbid    []string
	}{
		{
			name:      "evidence string",
			payload:   `{"kind":"done","text":"finished","evidence":"go test ok"}`,
			wantParts: []string{`field "evidence"`, "JSON array of strings", "example:"},
			forbid:    []string{"[]string"},
		},
		{
			name:      "wait_target string",
			payload:   `{"kind":"done","phase":"waiting","text":"waiting","wait_state":{"waiting_on":"external","wait_target":"PR #1","reason":"CI"}}`,
			wantParts: []string{`field "wait_state.wait_target"`, `{"ref":"..."`},
			forbid:    []string{"TaskWaitTarget"},
		},
		{
			name:      "invalid kind",
			payload:   `{"kind":"update","text":"still running"}`,
			wantParts: []string{"kind must be progress, question, blocked or done"},
		},
		{
			name:      "invalid wait target kind",
			payload:   `{"kind":"progress","phase":"waiting","text":"waiting for deploy","wait_state":{"waiting_on":"external","wait_target":{"kind":"build","ref":"staging-build"},"reason":"waiting for build"}}`,
			wantParts: []string{"wait_target.kind must be todo, pr, issue, chat, url or time"},
		},
		{
			name:      "late rejection findings on ordinary task",
			payload:   `{"kind":"done","text":"found issue","findings":[{"id":"f1","summary":"bug","next":"fix","source":"log"}]}`,
			wantParts: []string{"multi_issue_report"},
		},
		{
			name:      "late rejection unlinked delivery_pr",
			payload:   `{"kind":"done","text":"opened PR","delivery_pr":"https://github.com/example/repo/pull/99"}`,
			wantParts: []string{"delivery_pr needs a bound delivery link or proof from the Agent's checkout"},
		},
	}

	// Run two passes (12 rejected calls > reportLimit of 10) to prove rejected reports never burn quota.
	for pass := range 2 {
		for _, tc := range rejected {
			res := report(tc.payload)
			text := ""
			if len(res.Content) > 0 {
				text = res.Content[0].Text
			}
			if !res.IsError {
				t.Fatalf("pass %d %s: expected error, got %q", pass, tc.name, text)
			}
			if res.ErrorKind == proto.ToolErrorRateLimited {
				t.Fatalf("pass %d %s: unexpectedly rate-limited: %+v", pass, tc.name, res)
			}
			for _, want := range tc.wantParts {
				if !strings.Contains(text, want) {
					t.Errorf("pass %d %s: error %q missing %q", pass, tc.name, text, want)
				}
			}
			for _, bad := range tc.forbid {
				if strings.Contains(text, bad) {
					t.Errorf("pass %d %s: error %q leaked %q", pass, tc.name, text, bad)
				}
			}
		}
	}

	// All 10 valid reports in the 10-minute window must still succeed.
	for i := range 10 {
		res := report(`{"kind":"progress","text":"valid step","evidence":["check passed"]}`)
		if res.IsError {
			t.Fatalf("valid report %d failed after rejected calls: %+v", i+1, res)
		}
	}

	// The 11th valid report must return structured ToolErrorRateLimited with a positive RetryAfter.
	limited := report(`{"kind":"progress","text":"eleventh report"}`)
	if !limited.IsError {
		t.Fatalf("11th valid report succeeded, want rate_limited error")
	}
	if limited.ErrorKind != proto.ToolErrorRateLimited {
		t.Fatalf("ErrorKind = %q, want %q (result=%+v)", limited.ErrorKind, proto.ToolErrorRateLimited, limited)
	}
	if limited.RetryAfter <= 0 || limited.RetryAfter > 600 {
		t.Fatalf("RetryAfter = %d, want in (0, 600]", limited.RetryAfter)
	}
}
