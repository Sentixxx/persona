Post this conversation to the user's Inbox. The row opens it. Call only when the user explicitly asked or the scheduled task you are running is set to post findings to the Inbox. Never post ordinary replies, runs with nothing new or merely interesting results on your own. Give a short `title` and a one- or two-sentence `summary` of what to check. Use `tier` `action` if the user must act, otherwise `fyi` (default). The user sees `reason`, so name the authorizing request or task setting. Calling again soon updates the same row. This does not push to the phone. Use notify_user only if the user asked for a push.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["title", "summary", "reason"],
  "properties": {
    "title": {
      "type": "string"
    },
    "summary": {
      "type": "string"
    },
    "tier": {
      "type": "string",
      "enum": ["action", "fyi"]
    },
    "reason": {
      "type": "string"
    },
    "source_label": {
      "type": "string",
      "maxLength": 24,
      "description": "Optional short label for filtering Inbox items. Omit it to keep the current label."
    }
  }
}
```
