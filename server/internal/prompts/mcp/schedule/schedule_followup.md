Wake yourself later with `prompt`; `new_conversation: true` uses its own chat. Wakes reset the message hop chain at most once per 10 minutes. `at` accepts RFC3339 or relative 30m/2h/1d. For repeats set `every` (5m-7d) once; never chain runs. Or use `cron` instead of at/every: 5 fields in the user's zone, at least 5m apart; @hourly/@daily/@weekly/@monthly/@yearly work. Day 0/7 is Sunday; restricted day fields match either. Inspect the reply's next runs. `until` cannot be a bare clock time.

Runs inherit Main chat's launcher/model/effort; overrides require an own conversation, and permission mode stays the user's choice. `inbox` is only for requested Inbox results. `fresh_each_run: true` starts a new chat each run with its state note. See field descriptions for push and end-time edit rules.

For approved recurring work advancing a supervised to-do, pass its explicit `todo_id`; do not guess from a title. Omission keeps an association; "" clears it; one-shots refuse it. From the second run, progress is new Agent answers or tool calls (not waits or repeats), criterion changes or progress reports; a long stall asks Change approach / Keep waiting, even with `push: asked`. Get owner consent before creating or changing recurring work.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["prompt"],
  "properties": {
    "wake_on": {
      "type": "object",
      "description": "Run early on a new reply. Use at as deadline, a chat ID or WhatsApp JID, thread only for larkcli. Requires the chat read tool. Group from must resolve to stable sender IDs at setup. Names alone cannot trigger a run.",
      "required": ["source", "chat"],
      "properties": {
        "source": {"type": "string", "enum": ["lark", "larkx", "larkcli", "whatsapp"]},
        "chat": {"type": "string"},
        "thread": {"type": "string"},
        "from": {"type": "array", "items": {"type": "string"}, "maxItems": 20}
      }
    },
    "todo_id": {
      "type": "string",
      "description": "explicit supervised to-do this recurring follow-up advances"
    },
    "fresh_each_run": { "type": "boolean" },
    "at": {
      "type": "string",
      "description": "when (the first run, with every); default with every: one interval from now"
    },
    "every": {
      "type": "string",
      "description": "repeat this often, e.g. 30m"
    },
    "cron": {
      "type": "string",
      "description": "minute hour day-of-month month day-of-week, e.g. */30 9-18 * * 1-5"
    },
    "prompt": {
      "type": "string",
      "description": "what to do then, self-contained"
    },
    "tags": { "type": "array", "items": { "type": "string", "maxLength": 64 }, "maxItems": 16, "description": "Trim and deduplicate in order. Omit to keep, [] to clear." },
    "title": {
      "type": "string",
      "description": "short label shown in the app"
    },
    "new_conversation": {
      "type": "boolean",
      "description": "start a fresh conversation instead of continuing this one"
    },
    "push": {
      "type": "string",
      "enum": ["every", "asked"],
      "description": "every (default) pushes each answer. asked pushes only notify_user, with no answer copies to channels. From Main chat it uses its own chat. Omit to keep."
    },
    "inbox": {
      "type": "string",
      "enum": ["off", "worthy", "every"],
      "description": "Independent of push. off (default), worthy (use inbox_post for worthwhile results), every (Persona adds a row). Omit to keep."
    },
    "until": {
      "type": ["string", "null"],
      "description": "optional end time (RFC 3339 or 30m / 2h / 1d). After it, Persona turns the task off and records a skipped run instead of running. Omit to keep an existing task's end time; null clears it. Ignored for a one-off."
    },
    "launcher": {
      "type": "string",
      "description": "Launcher on the target computer. Requires new_conversation. Empty restores Main chat's. Omit to keep."
    },
    "model": {
      "type": "string",
      "description": "model id for the launcher above; without a launcher it pins the launcher the task runs on now. Empty uses the launcher's default. Omit to keep an existing task's"
    },
    "effort": {
      "type": "string",
      "enum": ["low", "medium", "high", "xhigh", "max"],
      "description": "thinking effort for Claude launchers; without a launcher it pins the launcher the task runs on now. Omit to keep an existing task's; empty clears it"
    }
  }
}
```
