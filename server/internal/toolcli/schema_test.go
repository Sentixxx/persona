package toolcli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func decodeFailure(t *testing.T, stderr string) (kind, errMsg string, retry int) {
	t.Helper()
	var got struct {
		Error      string `json:"error"`
		Kind       string `json:"kind"`
		RetryAfter int    `json:"retry_after"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(stderr)), &got); err != nil {
		t.Fatalf("stderr is not JSON: %v (%q)", err, stderr)
	}
	return got.Kind, got.Error, got.RetryAfter
}

func TestReportToSupervisorCLIHintsAndRateLimitExit(t *testing.T) {
	// Syntax error includes stdin/stdin and minimal example.
	f := &fakeNode{}
	code, _, errOut := run(t, f, "", "report_to_supervisor", "{bad json")
	kind, errMsg, _ := decodeFailure(t, errOut)
	if code != exitUsage || kind != "usage" || !strings.Contains(errMsg, "stdin") || !strings.Contains(errMsg, `"kind":"progress"`) {
		t.Fatalf("bad json hint: code=%d kind=%q msg=%q", code, kind, errMsg)
	}

	// Server enum/wait_state rejection is enriched with actionable shapes and examples.
	for _, tc := range []struct {
		name      string
		res       proto.ToolResult
		wantCode  int
		wantKind  string
		wantRetry int
		wantParts []string
	}{
		{
			name:      "invalid kind",
			res:       proto.TextResult("kind must be progress, question, blocked or done", true),
			wantCode:  exitFailed,
			wantKind:  "failed",
			wantParts: []string{"progress|question|blocked|done", `"kind":"progress"`, "stdin"},
		},
		{
			name:      "wait_state validation",
			res:       proto.TextResult("wait_target.ref and wait_state.reason are required and can hold up to 600 bytes", true),
			wantCode:  exitFailed,
			wantKind:  "failed",
			wantParts: []string{"expected wait_state shape", `"wait_target":{"kind":"pr|issue|todo|chat|url|time","ref":"..."}`},
		},
		{
			name:      "structured rate limit",
			res:       proto.ErrorResult(proto.ToolErrorRateLimited, "too many reports: at most 10 in 10 minutes (retry in 42s)", 42),
			wantCode:  exitRateLimited,
			wantKind:  "rate_limited",
			wantRetry: 42,
			wantParts: []string{"too many reports"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := call
			t.Cleanup(func() { call = old })
			call = func(_ context.Context, _ string, _ any) (proto.ToolResult, error) {
				return tc.res, nil
			}
			var out, errBuf strings.Builder
			gotCode := Main(t.Context(), []string{"report_to_supervisor", `{"kind":"update","text":"hi"}`}, strings.NewReader(""), &out, &errBuf)
			gotKind, gotMsg, gotRetry := decodeFailure(t, errBuf.String())
			if gotCode != tc.wantCode || gotKind != tc.wantKind || gotRetry != tc.wantRetry {
				t.Fatalf("code=%d kind=%q retry=%d err=%q, want code=%d kind=%q retry=%d", gotCode, gotKind, gotRetry, gotMsg, tc.wantCode, tc.wantKind, tc.wantRetry)
			}
			for _, part := range tc.wantParts {
				if !strings.Contains(gotMsg, part) {
					t.Errorf("error %q missing %q", gotMsg, part)
				}
			}
		})
	}
}
