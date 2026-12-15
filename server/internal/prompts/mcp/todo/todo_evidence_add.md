Import a private image from the active task workspace or manager scratch. Requires review rights. Use evidence_id in task_review visual_evidence.screenshots for this task.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["todo_id", "path"],
  "properties": {
    "todo_id": {"type": "string"},
    "path": {"type": "string"},
    "machine_id": {"type": "string"},
    "label": {"type": "string"}
  },
  "additionalProperties": false
}
```
