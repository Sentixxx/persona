package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// The assistant layer appends a queued owner-correction notice as a second text block (never folding it into the
// first block's JSON). The stdio MCP serializer must carry every block on the wire with the first block intact.
// This pins the wire shape the cross-runtime notice relies on (Claude Code, Codex, Antigravity's pass-through
// mcp-proxy and the other MCP clients all read the same content array).
func TestToolResultOwnerWaitingNoticeSecondBlock(t *testing.T) {
	originalJSON := `{"todos":[],"count":0}`
	notice := "[persona:owner-message-waiting] 1 verified owner correction is waiting in this conversation's relay queue"
	res := proto.ToolResult{Content: []proto.Content{
		{Type: "text", Text: originalJSON},
		{Type: "text", Text: notice},
	}}

	b, err := json.Marshal(toolResult(res))
	if err != nil {
		t.Fatalf("marshal toolResult: %v", err)
	}
	var wire struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(b, &wire); err != nil {
		t.Fatalf("wire JSON must parse: %v\nwire: %s", err, b)
	}
	if len(wire.Content) != 2 {
		t.Fatalf("want exactly 2 content blocks on the wire, got %d: %s", len(wire.Content), b)
	}
	if wire.Content[0].Type != "text" || wire.Content[0].Text != originalJSON {
		t.Fatalf("first block must remain the untouched JSON result, got %+v", wire.Content[0])
	}
	if !json.Valid([]byte(wire.Content[0].Text)) {
		t.Fatalf("first block must still be valid JSON: %q", wire.Content[0].Text)
	}
	if wire.Content[1].Type != "text" || !strings.HasPrefix(wire.Content[1].Text, "[persona:owner-message-waiting]") {
		t.Fatalf("second block must be the owner notice, got %+v", wire.Content[1])
	}
	if wire.IsError {
		t.Fatal("a successful annotated result must not be an error")
	}

	// The raw wire bytes keep both text blocks as separate JSON objects.
	raw := string(b)
	if strings.Count(raw, `"type":"text"`) != 2 {
		t.Fatalf("wire must contain two text blocks, got %s", raw)
	}
}
