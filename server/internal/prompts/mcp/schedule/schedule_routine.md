Create recurring work or edit supplied fields by `id` (from list_followups). Get owner consent. `enabled: false` pauses. Use `time`/`weekdays` or 5-field `cron` in the user's zone (≥5m apart; aliases, 0/7=Sun, Vixie day OR; no seconds/@every/TZ=). Check the returned next runs.

Runs inherit Main chat's launcher/model/effort. The user sets permissions. `fresh_each_run` starts a new chat with its state note. For `todo_id`, Persona checks progress from run 2 and asks on stalls. For a writable `page_id`, wait for Keep on a draft; a kept page grants data access only.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "todo_id": {
      "type": "string",
      "description": "supervised to-do to advance; omit keeps, empty clears"
    },
    "page_id": {
      "type": "string",
      "description": "pg_ dashboard page (one routine, immutable, <=1/hour, no push/inbox/report/todo_id)"
    },
    "fresh_each_run": { "type": "boolean" },
    "id": {
      "type": "string",
      "description": "existing routine id to edit"
    },
    "tags": { "type": "array", "items": { "type": "string", "maxLength": 64 }, "maxItems": 16, "description": "Trim and deduplicate in order. Omit to keep, [] to clear." },
    "title": {
      "type": "string",
      "description": "short display name"
    },
    "prompt": {
      "type": "string",
      "description": "self-contained instructions for each run"
    },
    "time": {
      "type": "string",
      "description": "HH:MM, 24-hour"
    },
    "weekdays": {
      "type": "array",
      "items": {
        "type": "integer",
        "minimum": 1,
        "maximum": 7
      },
      "description": "1=Mon…7=Sun; omit/empty = every day"
    },
    "cron": {
      "type": "string",
      "description": "replaces time/weekdays: 5 fields in user's zone (e.g. */30 9-18 * * 1-5) or @hourly/@daily/@weekly/@monthly/@yearly"
    },
    "enabled": {
      "type": "boolean"
    },
    "report": {
      "type": "boolean",
      "description": "daily report: prepends Persona's north-star lines. Omit to keep"
    },
    "push": {
      "type": "string",
      "enum": ["every", "asked"],
      "description": "every (default): push every answer; asked: only notify_user (own chat). Omit to keep"
    },
    "inbox": {
      "type": "string",
      "enum": ["off", "worthy", "every"],
      "description": "Inbox rows (only when requested): off (default), worthy (inbox_post), every. Omit to keep"
    },
    "run_if": {
      "type": ["object", "null"],
      "description": "owner-approved pre-run shell check (exit 0 runs, 1 skips; null removes; omit keeps)",
      "properties": {
        "command": {"type": "string", "maxLength": 4096},
        "timeout_s": {"type": "integer", "minimum": 1, "maximum": 60, "default": 30},
        "on_error": {"type": "string", "enum": ["run", "skip"], "default": "run"}
      },
      "required": ["command"],
      "additionalProperties": false
    },
    "signals": {
      "type": ["array", "null"],
      "items": {"type": "string", "enum": ["todo_transitions", "needs_you", "failed", "inbox", "dirty_worktrees"]},
      "description": "Run when a watched fact changes. Omit to keep, null to clear."
    },
    "until": {
      "type": ["string", "null"],
      "description": "end time (RFC 3339 or 30m/2h/1d); null clears, omit keeps"
    },
    "launcher": {
      "type": "string",
      "description": "launcher override; empty resets to Main chat; omit keeps"
    },
    "model": {
      "type": "string",
      "description": "model id for launcher; empty uses launcher default; omit keeps"
    },
    "effort": {
      "type": "string",
      "enum": ["low", "medium", "high", "xhigh", "max"],
      "description": "Claude thinking effort; omit keeps"
    }
  }
}
```
