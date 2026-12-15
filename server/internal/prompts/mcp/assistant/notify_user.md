Send a push that opens this chat. By default only owner decisions, subscribed reminders, verified one-time requests and P0 interrupt. Grading or attention mode may hold notices. Check the result before claiming delivery. A held notice did not alert the user.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["title", "body"],
  "properties": {
    "title": {
      "type": "string"
    },
    "body": {
      "type": "string"
    },
    "push_level": {
      "type": "string",
      "enum": ["P0", "P1"],
      "description": "P1 (default) for results, progress and conclusions. P0 only for urgent actions or decisions that require the owner now."
    },
    "owner_quote": {
      "type": "string",
      "description": "Exact words of the owner's request for this alert in this chat. The server verifies the quote for one use."
    },
    "related_key": {
      "type": "string",
      "description": "Optional: what this is about, such as a PR link or a to-do id. In push grading the same key interrupts at most once in 12 hours, and held notices about it are listed together."
    }
  }
}
```
