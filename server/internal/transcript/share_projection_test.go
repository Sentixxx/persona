package transcript

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
)

func TestShareSanitizerBeforeDisplayClipping(t *testing.T) {
	secret := "PRIVATE-BLOCK-SECRET"
	input := strings.Repeat("x", ShareDisplayLimit-40) + "-----BEGIN RSA PRIVATE KEY-----\n" + strings.Repeat(secret, 4000)
	sanitized, err := SanitizeShareText(input)
	if err != nil {
		t.Fatal(err)
	}
	shown := ShareDisplayText(sanitized)
	if strings.Contains(shown, secret) || strings.Contains(shown, "BEGIN RSA") {
		t.Fatal("private-key block escaped redaction before clipping")
	}
	for _, text := range []string{"Authorization: Bearer synthetic-secret", `password="synthetic-password"`, "https://me:synthetic-password@example.test/?token=synthetic-token", "sk-abcdefghijklmnopqrstuvwxyz123456"} {
		clean, err := SanitizeShareText(text)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(clean, "synthetic-secret") || strings.Contains(clean, "synthetic-password") || strings.Contains(clean, "synthetic-token") || strings.Contains(clean, "sk-abcdef") {
			t.Fatalf("credential retained: %s", clean)
		}
	}
	raw := json.RawMessage(`{"outer":{"password":"synthetic-secret","text":"Authorization: Bearer synthetic-token"}}`)
	clean, err := SanitizeShareArguments(raw)
	if err != nil || strings.Contains(clean, "synthetic-secret") || strings.Contains(clean, "synthetic-token") {
		t.Fatalf("arguments: %s %v", clean, err)
	}
	if _, err := SanitizeShareText(strings.Repeat("x", ShareMessageLimit+1)); err == nil {
		t.Fatal("oversized component accepted")
	}
}
func TestShareProjectionRejectsDisguisedPaths(t *testing.T) {
	for _, input := range []string{
		"home∕bob∕.ssh∕id_rsa", "home⁄bob⁄.ssh⁄id_rsa", "home⧸bob／.ssh∕id_rsa", "home＼bob⧹.ssh∖id_rsa",
		"https://x.y/a?u=/etc/shadow", "https://x.y/a#/etc/shadow", "https://x.y/a#u=∕etc∕shadow",
		"https://x.y/a?u=%2Fetc%2Fshadow&ok=1", "https://x.y/a#path=%252Fetc%252Fshadow",
		"https://x.y/%2Fetc%2Fshadow", "https://x.y/a/%252Fetc%252Fshadow?q=public",
	} {
		clean, err := SanitizeShareText(input)
		if err != nil || strings.Contains(clean, "shadow") || strings.Contains(clean, "bob") {
			t.Errorf("private path survived in %q: %q, %v", input, clean, err)
		}
		projection := devicewire.ShareProjection{Messages: []devicewire.ShareProjectionMessage{
			{Submission: true, Message: devicewire.PublicShareMessage{Role: devicewire.PublicShareRoleUser, Text: input}},
			{Message: devicewire.PublicShareMessage{Role: devicewire.PublicShareRoleAssistant, Text: "Done", Execution: []devicewire.ShareExecution{
				{Kind: "tool", Arguments: `{"arg":"` + input + `"}`},
				{Kind: "tool", Results: []devicewire.ShareResult{{Text: input}}},
			}}},
		}}
		FilterShareProjection(&projection)
		if len(projection.Messages) != 1 || projection.Omitted != 2 || len(projection.Messages[0].Message.Execution) != 1 ||
			projection.Messages[0].Message.Execution[0].Arguments != `"[REDACTED]"` {
			t.Errorf("unfiltered receipt or tool data for %q: %+v", input, projection)
		}
	}
	const public = "[Manual](https://example.test/docs/start?q=how%20to#usage)"
	if clean, err := SanitizeShareText(public); err != nil || clean != public || privateShareComponent(clean) {
		t.Fatalf("public link changed: %q, %v", clean, err)
	}
	if privateShareComponent("and/or both x/y") || !privateShareComponent("open /etc/shadow") || !privateShareComponent("path src/main.go") {
		t.Fatal("English pairs must remain visible without masking file paths")
	}
	for _, input := range []string{"read etc/passwd now", "open home/bob please", "edit src/main now", "(Users/alice)", "open custom/folder now", "prefixand/or", "and/or/file"} {
		if !privateShareComponent(input) {
			t.Errorf("relative path survived: %q", input)
		}
	}
	if privateShareComponent("Either/or (his/her) yes/no") {
		t.Fatal("known English phrases were filtered")
	}
}

func TestShareProjectionRedactsSessionUUIDs(t *testing.T) {
	const id = "a0000000-0000-4000-8000-000000000001"
	compact := strings.ReplaceAll(id, "-", "")
	for _, input := range []string{compact, "agy-" + strings.ToUpper(compact), compact + compact} {
		if clean, err := SanitizeShareText(input); err != nil || clean != "[REDACTED]" {
			t.Fatalf("compact session reference survived: %q, %v", clean, err)
		}
	}
	const text = "the session ID is " + id + " or agy-" + id
	const want = "the session ID is [REDACTED] or [REDACTED]"
	if clean, err := SanitizeShareText(text); err != nil || clean != want {
		t.Fatalf("session reference survived: %q, %v", clean, err)
	}
	projection := devicewire.ShareProjection{Messages: []devicewire.ShareProjectionMessage{
		{Submission: true, Message: devicewire.PublicShareMessage{Role: devicewire.PublicShareRoleUser, Text: text}},
		{Message: devicewire.PublicShareMessage{Role: devicewire.PublicShareRoleAssistant, Text: text, Execution: []devicewire.ShareExecution{
			{Kind: "text", Text: text},
			{Kind: "tool", Name: "agy-" + id, Arguments: `{"id":"` + id + `"}`, Results: []devicewire.ShareResult{{Text: strings.ToUpper(text)}}},
		}}},
	}}
	FilterShareProjection(&projection)
	raw, err := json.Marshal(projection.Messages)
	if err != nil || strings.Contains(strings.ToLower(string(raw)), id) || strings.Contains(string(raw), "agy-") ||
		len(projection.Messages) != 2 || projection.Messages[0].Message.Text != want || projection.Messages[1].Message.Text != want {
		t.Fatalf("projected session references: %s, %v", raw, err)
	}
}

func shareSyntheticHistory() []byte {
	return []byte(`{"type":"user","uuid":"u1","origin":{"kind":"human"},"message":{"role":"user","content":"Synthetic input"}}
{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"role":"assistant","content":[{"type":"text","text":"Synthetic narration"},{"type":"tool_use","id":"t1","name":"Read","input":{"password":"synthetic-secret","content":"Synthetic argument"}}]}}
{"type":"user","uuid":"r1","parentUuid":"a1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"Synthetic result"}]}}
{"type":"assistant","uuid":"a2","parentUuid":"r1","message":{"role":"assistant","content":[{"type":"text","text":"Synthetic final answer"}]}}
{"type":"system","subtype":"turn_duration","uuid":"end1","parentUuid":"a2"}
`)
}
func TestShareProjectionCompleteUnclippedAndProvenance(t *testing.T) {
	data := shareSyntheticHistory()
	out, err := ProjectShareBytes(context.Background(), data, "synthetic-source", "synthetic-incarnation", nil)
	if err != nil || !out.Complete || len(out.Messages) != 2 {
		t.Fatalf("projection: %+v %v", out, err)
	}
	answer := out.Messages[1].Message
	if answer.Text != "Synthetic final answer" || len(answer.Execution) != 2 {
		t.Fatalf("answer: %+v", answer)
	}
	if strings.Contains(answer.Execution[0].Arguments, "synthetic-secret") {
		t.Fatal("tool secret leaked")
	}
	unknown := strings.Replace(string(data), `"origin":{"kind":"human"},`, "", 1)
	omitted, err := ProjectShareBytes(context.Background(), []byte(unknown), "synthetic-source", "synthetic-incarnation", nil)
	if err != nil || len(omitted.Messages) != 1 || omitted.Omitted != 1 {
		t.Fatalf("unknown provenance: %+v %v", omitted, err)
	}
	peer := strings.Replace(string(data), `"kind":"human"`, `"kind":"peer"`, 1)
	peerOut, _ := ProjectShareBytes(context.Background(), []byte(peer), "synthetic-source", "synthetic-incarnation", nil)
	if len(peerOut.Messages) != 1 {
		t.Fatal("peer promoted to human input")
	}
}
func TestShareProjectionEOFAndRewriteFrontiers(t *testing.T) {
	ctx := context.Background()
	base := shareSyntheticHistory()
	partial := []byte(`{"type":"user","uuid":"u2","origin":{"kind":"human"},"message":{"role":"user","content":"Old partial`)
	observed := append(append([]byte{}, base...), partial...)
	first, err := ProjectShareBytes(ctx, observed, "source", "incarnation", nil)
	if err != nil || !first.Complete {
		t.Fatal(err, first.Reason)
	}
	appended := append(append([]byte{}, observed...), []byte(" row\"}}\n")...)
	next, err := ProjectShareBytes(ctx, appended, "source", "incarnation", &first.Frontier)
	if err != nil || !next.Complete {
		t.Fatal(err, next.Reason)
	}
	last := next.Messages[len(next.Messages)-1]
	if last.FirstSeen >= first.Frontier.EOF {
		t.Fatal("old partial row became future content")
	}
	rewrite := append([]byte{}, appended...)
	rewrite[20] = 'X'
	failed, err := ProjectShareBytes(ctx, rewrite, "source", "incarnation", &next.Frontier)
	if err != nil || failed.Complete || failed.Reason != "source_changed" {
		t.Fatal("same-length rewrite accepted")
	}
	failed, _ = ProjectShareBytes(ctx, appended, "replacement", "incarnation", &next.Frontier)
	if failed.Complete {
		t.Fatal("source replacement accepted")
	}
}
func TestSharePrivateKeyAcrossAssistantSegments(t *testing.T) {
	data := strings.Replace(string(shareSyntheticHistory()), "Synthetic narration", "-----BEGIN RSA PRIVATE KEY-----", 1)
	data = strings.Replace(data, "Synthetic final answer", "SyntheticSecretSuffix", 1)
	out, err := ProjectShareBytes(context.Background(), []byte(data), "synthetic-source", "synthetic-incarnation", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out.Messages)
	if strings.Contains(string(raw), "SyntheticSecretSuffix") {
		t.Fatal("cross-segment private-key suffix published")
	}
}

// TestShareProjectionResultlessToolStaysPublishable reproduces the public share
// page failure for a genuinely pending call: an Agent turn closed by an interrupt
// while a tool call has no result record used to publish the tool with an omitted
// "results" field (omitempty), and the strict viewer of the time rejected that
// shape for the whole page. The call stays in the projection with zero results
// and the wire now always encodes the array. A completed result with no
// publishable text (image-only or empty content) is covered by the Codex test.
func TestShareProjectionResultlessToolStaysPublishable(t *testing.T) {
	data := []byte(strings.Join([]string{
		`{"type":"user","uuid":"u1","origin":{"kind":"human"},"message":{"role":"user","content":"Run the long test suite"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"role":"assistant","content":[{"type":"text","text":"Starting the tests."},{"type":"tool_use","id":"run1","name":"Bash","input":{"command":"npm test -- --run"}}]}}`,
		// The turn is interrupted before the tool result is recorded.
		`{"type":"system","subtype":"turn_duration","uuid":"int1","parentUuid":"a1"}`,
		`{"type":"user","uuid":"u2","origin":{"kind":"human"},"message":{"role":"user","content":"Never mind, show the summary"}}`,
		`{"type":"assistant","uuid":"a2","parentUuid":"u2","message":{"role":"assistant","content":[{"type":"text","text":"The interrupted run produced no result."}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"end2","parentUuid":"a2"}`,
	}, "\n") + "\n")

	out, err := ProjectShareBytes(context.Background(), data, "synthetic-resultless", "inc-1", nil)
	if err != nil || !out.Complete {
		t.Fatalf("projection failed: %+v %v", out, err)
	}
	// Chronology: u1, a1 (the interrupted turn with the pending tool), u2, a2.
	if len(out.Messages) != 4 {
		t.Fatalf("messages = %d, want 4: %+v", len(out.Messages), out.Messages)
	}
	firstAnswer := out.Messages[1].Message
	if firstAnswer.Text != "Starting the tests." || len(firstAnswer.Execution) != 1 {
		t.Fatalf("interrupted turn mismatch: %+v", firstAnswer)
	}
	tool := firstAnswer.Execution[0]
	if tool.Kind != "tool" || tool.Name != "Bash" {
		t.Fatalf("execution[0] = %+v, want the pending Bash tool", tool)
	}
	if len(tool.Results) != 0 {
		t.Fatalf("pending tool results = %d, want zero entries", len(tool.Results))
	}
	// The published wire bytes must carry an explicit empty results array:
	// the public viewer accepts a tool only with a results array.
	raw, err := json.Marshal(firstAnswer)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Execution []struct {
			Kind    string `json:"kind"`
			Name    string `json:"name"`
			Results []any  `json:"results"`
		} `json:"execution"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("wire not JSON: %v", err)
	}
	if len(wire.Execution) != 1 || wire.Execution[0].Results == nil {
		t.Fatalf("wire execution must include a results array: %s", raw)
	}
	if len(wire.Execution[0].Results) != 0 {
		t.Fatalf("wire results = %v, want []", wire.Execution[0].Results)
	}
}

func TestShareCodexCompleteEventsAndFrontier(t *testing.T) {
	data := []byte(`{"type":"session_meta","payload":{"id":"synthetic-thread"}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":"synthetic-turn"}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":"Ambiguous input"}]}}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"a1","content":[{"type":"text","text":"Synthetic result"}]}}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"synthetic-turn"}}
`)
	out, err := ProjectShareBytes(context.Background(), data, "synthetic-source", "synthetic-incarnation", nil)
	if err != nil || !out.Complete || len(out.Messages) != 1 || out.Messages[0].Message.Text != "Synthetic result" || out.Omitted != 1 {
		t.Fatalf("Codex complete events: %+v %v", out, err)
	}
	rewritten := append([]byte(nil), data...)
	rewritten[10] = 'X'
	bad, _ := ProjectShareBytes(context.Background(), rewritten, "synthetic-source", "synthetic-incarnation", &out.Frontier)
	if bad.Complete {
		t.Fatal("Codex rewrite accepted")
	}
}

func TestShareCodexMcpTextOnly(t *testing.T) {
	data := []byte(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn"}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"mcp","server":"example","tool":"lookup","arguments":{},"result":{"content":[{"type":"text","text":"Synthetic result"},{"type":"image","data":"SyntheticImageBytes","mimeType":"image/png"}],"rawPayload":"SyntheticRawPayload"}}}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"answer","content":[{"type":"text","text":"Done"}]}}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn"}}
`)
	out, err := ProjectShareBytes(context.Background(), data, "synthetic-source", "synthetic-incarnation", nil)
	if err != nil || !out.Complete || len(out.Messages) != 1 {
		t.Fatalf("share projection: %+v %v", out, err)
	}
	work := out.Messages[0].Message.Execution
	if len(work) != 1 || len(work[0].Results) != 1 || work[0].Results[0].Text != "Synthetic result" {
		t.Fatalf("MCP text export: %+v", work)
	}
	encoded, err := json.Marshal(out.Messages)
	if err != nil || strings.Contains(string(encoded), "SyntheticImageBytes") || strings.Contains(string(encoded), "SyntheticRawPayload") {
		t.Fatalf("image or raw payload exported: %s %v", encoded, err)
	}
}

// TestShareCodexMcpNonTextResultCompleted separates a completed MCP call whose
// result has no publishable text (image-only or empty content) from a call with
// no result record at all. The former keeps one empty-text result entry so
// readers show it as completed; the latter has zero entries and is "not
// finished".
func TestShareCodexMcpNonTextResultCompleted(t *testing.T) {
	cases := []struct {
		name          string
		item          string
		wantResults   int
		wantEmptyText bool
		wantWire      string
	}{
		{
			name:          "image-only result is completed-empty",
			item:          `{"type":"McpToolCall","id":"mcp-img","server":"example","tool":"frame","arguments":{},"result":{"content":[{"type":"image","data":"SyntheticImageBytes","mimeType":"image/png"}]}}`,
			wantResults:   1,
			wantEmptyText: true,
			wantWire:      `"results":[{"text":""}]`,
		},
		{
			name:          "empty content array is completed-empty",
			item:          `{"type":"McpToolCall","id":"mcp-empty","server":"example","tool":"lookup","arguments":{},"result":{"content":[]}}`,
			wantResults:   1,
			wantEmptyText: true,
			wantWire:      `"results":[{"text":""}]`,
		},
		{
			name:        "no result record is pending",
			item:        `{"type":"McpToolCall","id":"mcp-pending","server":"example","tool":"lookup","arguments":{}}`,
			wantResults: 0,
			wantWire:    `"results":[]`,
		},
		{
			name:          "error-only failed call is completed-empty",
			item:          `{"type":"McpToolCall","id":"mcp-err","server":"example","tool":"lookup","arguments":{},"status":"failed","error":{"message":"synthetic boom"}}`,
			wantResults:   1,
			wantEmptyText: true,
			wantWire:      `"results":[{"text":""}]`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn"}}
{"type":"event_msg","payload":{"type":"item_completed","item":` + tc.item + `}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"answer","content":[{"type":"text","text":"Done"}]}}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn"}}
`)
			out, err := ProjectShareBytes(context.Background(), data, "synthetic-source", "synthetic-incarnation", nil)
			if err != nil || !out.Complete || len(out.Messages) != 1 {
				t.Fatalf("projection: %+v %v", out, err)
			}
			work := out.Messages[0].Message.Execution
			if len(work) != 1 {
				t.Fatalf("execution = %+v", work)
			}
			got := work[0].Results
			if len(got) != tc.wantResults {
				t.Fatalf("results len = %d, want %d (%+v)", len(got), tc.wantResults, got)
			}
			if tc.wantEmptyText && (len(got) != 1 || got[0].Text != "") {
				t.Fatalf("completed-no-text marker = %+v, want one empty-text result", got)
			}
			encoded, err := json.Marshal(out.Messages)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encoded), "SyntheticImageBytes") {
				t.Fatalf("image bytes exported: %s", encoded)
			}
			if !strings.Contains(string(encoded), tc.wantWire) {
				t.Fatalf("wire bytes %s must contain %s", encoded, tc.wantWire)
			}
		})
	}
}

func TestShareCodexRejectsWrongResultTypes(t *testing.T) {
	for _, test := range []struct {
		name string
		item string
	}{
		{"MCP string", `{"type":"McpToolCall","id":"mcp","result":"opaque"}`},
		{"MCP wrong shape", `{"type":"McpToolCall","id":"mcp","result":{"content":"bad"}}`},
		{"generated string", `{"type":"Extension","kind":"image_gen.generation","id":"generated","savedPath":"/home/example/picture.png","result":"<base64>"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := []byte(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn"}}
{"type":"event_msg","payload":{"type":"item_completed","item":` + test.item + `}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"answer","content":[{"type":"text","text":"Done"}]}}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn"}}
`)
			out, err := ProjectShareBytes(context.Background(), data, "synthetic-source", "synthetic-incarnation", nil)
			if err != nil || out.Complete || out.Reason != "source_incomplete" || len(out.Messages) != 0 {
				t.Fatalf("malformed rollout published: %+v %v", out, err)
			}
		})
	}
}

func TestSharePendingCompletionRetainsFirstSeen(t *testing.T) {
	ctx := context.Background()
	pending := []byte(`{"type":"assistant","uuid":"pending","message":{"role":"assistant","content":[{"type":"text","text":"Pending result"}]}}
`)
	first, _ := ProjectShareBytes(ctx, pending, "source", "incarnation", nil)
	if len(first.Messages) != 0 {
		t.Fatal("pending result published")
	}
	next, _ := ProjectShareBytes(ctx, append(pending, []byte(`{"type":"system","subtype":"turn_duration","uuid":"end","parentUuid":"pending"}`+"\n")...), "source", "incarnation", &first.Frontier)
	if len(next.Messages) != 1 || next.Messages[0].FirstSeen != 0 {
		t.Fatal("completion used completion position")
	}
	var _ *devicewire.ShareFrontier = &next.Frontier
}

func TestShareSanitizerCommonCredentialFormats(t *testing.T) {
	// Synthetic values only: each must lose its secret part, keeping the name.
	leaks := map[string]string{
		"OPENAI_API_KEY=abc123def456ghi789":                                                  "abc123def456ghi789",
		"AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMIK7MDENGbPxRfiCYEX":                               "wJalrXUtnFEMIK7MDENGbPxRfiCYEX",
		"DB_PASSWORD=hunter2hunter2":                                                         "hunter2hunter2",
		"export PGPASSWORD=s3cretvalue":                                                      "s3cretvalue",
		"GITHUB_TOKEN=plain-looking-token-value":                                             "plain-looking-token-value",
		"token: tok_live_synthetic_value":                                                    "tok_live_synthetic_value",
		"client_secret=synthetic-client-secret":                                              "synthetic-client-secret",
		"Authorization: Basic dXNlcjpzeW50aGV0aWM=":                                          "dXNlcjpzeW50aGV0aWM=",
		"password: correct horse battery staple":                                             "battery staple",
		"postgres://app:Sup3rS3cret@db.example.test/app":                                     "Sup3rS3cret",
		"redis://:redispass@cache.example.test:6379":                                         "redispass",
		"slack xoxb-1234567890-synthetic-value":                                              "xoxb-1234567890",
		"https://bucket.example.test/o?X-Amz-Signature=abcdef0123&X-Amz-Credential=AKID":     "abcdef0123",
		"curl -u admin:synthetic-pw https://api.example.test":                                "synthetic-pw",
		"-----BEGIN PGP PRIVATE KEY BLOCK-----\nlQOYBF\n-----END PGP PRIVATE KEY BLOCK-----": "lQOYBF",
	}
	for in, secret := range leaks {
		out, err := SanitizeShareText(in)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, secret) {
			t.Errorf("leaked %q in %q", secret, out)
		}
	}
	for _, keep := range []string{"max_tokens=4096", "We used 1200 tokens today.", "The author: Synthetic Writer"} {
		if out, _ := SanitizeShareText(keep); out != keep {
			t.Errorf("over-redacted %q to %q", keep, out)
		}
	}
	args, err := SanitizeShareArguments(json.RawMessage(`{"env":{"OPENAI_API_KEY":"sk-proj-syntheticvalue0001","PATH":"/usr/bin"},"headers":{"X-Auth-Token":"opaque-synthetic"},"client_secret":"cs-synthetic","max_tokens":1000}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"sk-proj-syntheticvalue0001", "opaque-synthetic", "cs-synthetic"} {
		if strings.Contains(args, secret) {
			t.Errorf("argument leaked %q: %s", secret, args)
		}
	}
	if !strings.Contains(args, `"max_tokens":1000`) || !strings.Contains(args, "/usr/bin") {
		t.Errorf("argument over-redacted: %s", args)
	}
}
