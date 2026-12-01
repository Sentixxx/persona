Report progress, a question, a blocker, or completion from a child session to its parent in the Persona session tree. The report is delivered to the parent as a structured session-tree event (never as a fake user message). When reporting completion (kind="done") from an isolated worktree, Persona automatically computes the uncommitted git diff summary (files changed and +N/-M stats) and attaches it together with the dirty flag for parent review without ever auto-committing.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["kind", "text"],
  "properties": {
    "kind": {
      "type": "string",
      "enum": ["progress", "question", "blocked", "done"],
      "description": "Type of structured report to send to the parent node"
    },
    "text": {
      "type": "string",
      "description": "Concise summary of progress, the question/options, what blocks you, or completed work"
    },
    "evidence": {
      "type": "array",
      "maxItems": 8,
      "items": { "type": "string" },
      "description": "Optional file paths, test commands, or links supporting the report"
    }
  }
}
```
