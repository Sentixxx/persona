Preview switches. `fresh_segment` makes a clean same-execution segment when idle; non-idle refuses `busy`. Ordinary busy chats wait. Returns batch/restore IDs.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "conversation_ids": {
      "type": "array",
      "items": {"type": "string"},
      "minItems": 1,
      "maxItems": 50,
      "uniqueItems": true
    },
    "machine_id": {"type": "string"},
    "runtime": {"type": "string"},
    "channel": {"type": "string"},
    "launcher": {"type": "string"},
    "model": {"type": "string"},
    "effort": {"type": "string"},
    "permission_mode": {"type": "string"},
    "fresh_segment": {"type": "boolean"},
    "preview": {"type": "boolean"},
    "restore_batch_id": {"type": "string"},
    "batch_id": {"type": "string"}
  }
}
```
