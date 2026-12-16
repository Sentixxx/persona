Bind one external object to one task and route only its changes to that task (no Inbox triage). action bind|list|unbind. kind: lark_thread (target chat_id+thread_id or topic url; condition.on reply, exclude_senders), mr_status/github_pr (target url of a PR/MR; condition.on any, ci_failed, ci_passed, ci_finished, ci_changed, approved, changes_requested, approval_changed, terminal, merged, closed, state_changed, head_changed), extension_watch (target {provider,...} of a manager.json watch_providers program). The first read is the baseline; later matching changes wake a park that names the watch (task_review evidence.watch_id) or reach the task's supervisor. Rebinding the same target updates its condition.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["action", "todo_id"],
  "properties": {
    "action": {"type": "string", "enum": ["bind", "list", "unbind"]},
    "todo_id": {"type": "string"},
    "watch_id": {"type": "string", "description": "unbind: the watch to end"},
    "kind": {"type": "string", "enum": ["lark_thread", "mr_status", "github_pr", "extension_watch"]},
    "target": {"type": "object", "description": "bind: the object, by kind"},
    "condition": {
      "type": "object",
      "properties": {
        "on": {"type": "array", "items": {"type": "string"}},
        "exclude_senders": {"type": "array", "items": {"type": "string"}}
      },
      "additionalProperties": false
    }
  },
  "additionalProperties": false
}
```
