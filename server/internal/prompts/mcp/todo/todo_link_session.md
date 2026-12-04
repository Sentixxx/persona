Bind an existing Persona to-do to an existing session-tree node through task_links (kind session_tree_node, role delivery). Project managers can bind to-dos to sessions within their project subtree; the to-do is also assigned to the session's project if not already assigned.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["todo_id", "session_id"],
  "properties": {
    "todo_id": {
      "type": "string",
      "description": "To-do ID (todo_...) to bind"
    },
    "machine_id": {
      "type": "string",
      "description": "Session machine ID (defaults to the caller's machine)"
    },
    "session_id": {
      "type": "string",
      "description": "Session ID or resume handle of the session-tree node"
    }
  }
}
```
