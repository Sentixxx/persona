Give routed cards to the user when only they can decide: forms or secrets, outward messages in their name, spending, deletion, or decisions that are irreversible, visible to others, change a goal or revisit a prior decision. Use interaction_answer within your authority. Pass exactly one ID. With todo_id, the supervisor or main sends the task's waiting cards together and answers become task decisions. Main hears of a leader's escalation. With interaction_id, the current reviewer returns one card without a task. Add your reason and recommendation; avoid asking the user twice.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["reason"],
  "properties": {
    "todo_id": {
      "type": "string",
      "description": "task ID from the supervision message"
    },
    "interaction_id": {
      "type": "string",
      "description": "routed card ID for a card without a task"
    },
    "reason": {
      "type": "string",
      "description": "what the user must decide and why, in their language"
    },
    "recommend": {
      "type": "string",
      "description": "recommended option label or short advice"
    },
    "why_owner": {
      "type": "string",
      "enum": ["irreversible", "visible_to_others", "priority", "acceptance", "only_owner_knows"],
      "description": "with push grading, irreversible, visible_to_others and only_owner_knows push; others wait in Needs you"
    },
    "p0": {
      "type": "boolean",
      "description": "true if the user must act now; pushes even with push grading"
    }
  }
}
```
