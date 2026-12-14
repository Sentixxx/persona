Spawn an Agent for one bounded part of your task in your directory, with the same to-do and supervisor. Use this instead of create_thread. A spawned child cannot spawn again. The server sets launch and permission from your assignment. Unknown permission stays read-only. The receipt names the child, to-do and supervisor. Ask your supervisor about unrelated work or an uncertain start. Do not retry.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "title": {
      "type": "string",
      "description": "Short title for this part of the existing task"
    },
    "prompt": {
      "type": "string",
      "description": "State the subtask's scope, exclusions and evidence to return. Never copy the parent assignment verbatim."
    }
  },
  "required": ["title", "prompt"],
  "additionalProperties": false
}
```
