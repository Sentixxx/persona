Ask multiple-choice questions. Owners may type answers. Use task_review for task acceptance. decision_scope=internal wakes the supervisor for execution choices or recommendations. An unanswered internal question authorizes nothing. Owner decisions require why_owner or owner_action. For personal unlocks use owner_action=personal_unlock in the owner's app. Never request passwords or private keys. Wait up to two hours or until deadline. A user message withdraws a waiting question. A queued message can release the turn after two minutes. Only reversible=true permits owner defaults. Outward, spending, personal and irreversible actions never default.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["questions"],
  "properties": {
    "todo_id": {"type": "string"},
    "decision_scope": {
      "type": "string",
      "enum": ["internal", "owner"],
      "description": "Who decides"
    },
    "why_owner": {
      "type": "string",
      "enum": ["priority", "acceptance", "only_owner_knows", "visible_to_others", "irreversible"],
      "description": "Owner reason. Omit for internal."
    },
    "owner_action": {
      "type": "string",
      "enum": ["personal_unlock", "login", "second_factor", "experience_check", "spending"],
      "description": "Owner only. No credentials."
    },
    "wait": {
      "type": "boolean",
      "description": "True holds the turn. False returns now. End without guessing. One later message gives the answer, cancellation or expiry even after restart."
    },
    "deadline": {
      "type": "string",
      "description": "Duration or RFC 3339, 1m–30d. Requires reversible and recommend for each question."
    },
    "reversible": {
      "type": "boolean",
      "description": "False for deletion, sending to others, spending or production changes."
    },
    "questions": {
      "type": "array",
      "minItems": 1,
      "maxItems": 4,
      "items": {
        "type": "object",
        "required": ["question", "options"],
        "properties": {
          "question": {
            "type": "string"
          },
          "header": {
            "type": "string",
            "description": "short label, ≤12 chars"
          },
          "multiSelect": {
            "type": "boolean"
          },
          "recommend": {
            "type": "string",
            "description": "the label of the option you recommend; required with deadline"
          },
          "options": {
            "type": "array",
            "minItems": 2,
            "maxItems": 4,
            "items": {
              "type": "object",
              "required": ["label"],
              "properties": {
                "label": {
                  "type": "string"
                },
                "description": {
                  "type": "string"
                }
              }
            }
          }
        }
      }
    }
  }
}
```
