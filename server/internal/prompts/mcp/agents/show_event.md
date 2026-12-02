The full text of an event Persona shortened before it reached you. A long event (a worker's report, an Inbox follow-up, a reminder, a long task brief) arrives as a preview that ends with a line like `[truncated; full text: show_event ev_…]`: call this with that id when the part you did not see matters for what you do next. Only events sent to you, or a task brief spilled as your task started, are readable; others say there is no such event.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["id"],
  "properties": {
    "id": {
      "type": "string",
      "description": "the event id from the truncation line, e.g. ev_3f2a…"
    }
  }
}
```
