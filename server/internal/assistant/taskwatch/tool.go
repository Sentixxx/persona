package taskwatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ToolName is the MCP tool that binds, lists and unbinds a task's watches.
const ToolName = "task_watch"

// RunTool runs one task_watch call for caller by. allowed checks the caller may act on the task.
func (e Engine) RunTool(ctx context.Context, by string, raw json.RawMessage, allowed func(todoID string) error) (string, error) {
	var a ToolArgs
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	todoID, watchID := strings.TrimSpace(string(a.TodoID)), strings.TrimSpace(string(a.WatchID))
	if todoID == "" {
		return "", errors.New("todo_id is required")
	}
	if allowed != nil {
		if err := allowed(todoID); err != nil {
			return "", err
		}
	}
	switch a.Action {
	case "bind":
		w, created, err := e.Bind(ctx, todoID, by, Spec{Kind: a.Kind, Target: a.Target, Condition: a.Condition})
		if err != nil {
			return "", err
		}
		verb := "Bound"
		if !created {
			verb = "Already bound; condition updated for"
		}
		return verb + " watch " + string(w.ID) + " to task " + todoID + ". Its first read records the current state as the " +
			"baseline; only later changes route to this task (a park can wait on it with evidence.watch_id).\n" + view(w), nil
	case "list":
		list, err := e.List(ctx, todoID)
		if err != nil {
			return "", err
		}
		if len(list) == 0 {
			return "Task " + todoID + " has no watches.", nil
		}
		out, _ := json.MarshalIndent(list, "", "  ")
		return string(out), nil
	case "unbind":
		if watchID == "" {
			return "", errors.New("watch_id is required to unbind")
		}
		ok, err := e.Unbind(ctx, todoID, watchID, "unbound by "+by)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", fmt.Errorf("task %s has no active watch %s", todoID, watchID)
		}
		return "Unbound watch " + watchID + " from task " + todoID + ".", nil
	default:
		return "", fmt.Errorf("action %q: bind, list or unbind", a.Action)
	}
}

func view(w Watch) string {
	out, _ := json.MarshalIndent(w, "", "  ")
	return string(out)
}
