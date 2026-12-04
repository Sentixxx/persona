Unbind a session-tree node from a Persona to-do, removing its task_links delivery association and releasing the linked session from the to-do.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["todo_id", "session_id"],
  "properties": {
    "todo_id": {
      "type": "string",
      "description": "To-do ID (todo_...) to unbind"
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
