package projects

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The project stream MCP tools. The assistant decides who may call them (the main assistant and active internal
// project leaders, as for project_list) before it hands a call here.
const (
	StreamListTool   = "project_stream_list"
	StreamCreateTool = "project_stream_create"
	StreamUpdateTool = "project_stream_update"
)

// StreamToolNames are the stream tools, in listing order.
var StreamToolNames = []string{StreamListTool, StreamCreateTool, StreamUpdateTool}

// IsStreamTool reports whether name is a stream tool.
func IsStreamTool(name string) bool {
	return name == StreamListTool || name == StreamCreateTool || name == StreamUpdateTool
}

// StreamTool runs one stream tool call and returns its JSON answer.
func (c *Component) StreamTool(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	decode := func(v any) error {
		if len(raw) == 0 {
			raw = json.RawMessage("{}")
		}
		if err := jsonv2.Unmarshal(raw, v, jsonv2.RejectUnknownMembers(true)); err != nil {
			return fmt.Errorf("arguments: %w", err)
		}
		return nil
	}
	var out any
	switch name {
	case StreamListTool:
		var in struct {
			ProjectID       string `json:"project_id"`
			IncludeArchived bool   `json:"include_archived"`
			IncludeIssues   bool   `json:"include_issues"`
		}
		if err := decode(&in); err != nil {
			return "", err
		}
		if in.IncludeIssues {
			board, err := c.projectBoard(ctx, in.ProjectID, in.IncludeArchived, boardDoneLimit)
			if err != nil {
				return "", err
			}
			out = board
			break
		}
		p, streams, err := c.ListStreams(ctx, in.ProjectID, in.IncludeArchived)
		if err != nil {
			return "", err
		}
		out = map[string]any{"project_id": p.ID, "streams": streams}
	case StreamCreateTool:
		var in struct {
			ProjectID   string `json:"project_id"`
			Name        string `json:"name"`
			Description string `json:"description"`
			SortOrder   int    `json:"sort_order"`
		}
		if err := decode(&in); err != nil {
			return "", err
		}
		saved, err := c.CreateStream(ctx, in.ProjectID, in.Name, in.Description, in.SortOrder)
		if err != nil {
			return "", err
		}
		out = saved
	case StreamUpdateTool:
		var in struct {
			ProjectID string `json:"project_id"`
			StreamID  string `json:"stream_id"`
			assistantwire.ProjectStreamPatch
		}
		if err := decode(&in); err != nil {
			return "", err
		}
		saved, err := c.UpdateStream(ctx, in.ProjectID, assistantwire.ProjectStreamID(in.StreamID), in.ProjectStreamPatch)
		if err != nil {
			return "", err
		}
		out = saved
	default:
		return "", fmt.Errorf("unknown tool %s", name)
	}
	body, err := json.Marshal(out)
	return string(body), err
}

// SetTodoStreamArg applies a to-do tool's project_stream_id argument: absent does nothing, "" clears it.
func (c *Component) SetTodoStreamArg(ctx context.Context, todoID string, raw json.RawMessage) (bool, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return false, nil
	}
	var stream string
	if err := json.Unmarshal(raw, &stream); err != nil {
		return false, fmt.Errorf("project_stream_id must be a string: %w", err)
	}
	return true, c.SetIssueStream(ctx, todoID, assistantwire.ProjectStreamID(strings.TrimSpace(stream)))
}
