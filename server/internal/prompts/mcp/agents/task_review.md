accepted closes after delivery_gate (default merged). Park verified open PRs/issues. user_check keeps task and Agent open until owner Pass confirms active work. needs_user never releases it. Report opt-in idle cleanup (closed/skipped/pending) after accepted done unless user_check. Never close tabs. Replace stopped Agents with agent_start.

For accepted done, list each done_when once in checks (met=true, nonblank evidence). Extras go in also_done. For uncovered scope or Closeout Missing/Waiting, use needs_user or deferred_scope + open linked follow_up_todo_id. Confirm findings via verdict=findings before acceptance (including user_check).

Give accepted outcome/reason/link. Bare read-only acceptance needs a visible reply after the last Agent turn or the result in reason/note in the original chat. Hub passes verification unless user_check. Reversible needs_user defaults to recommend at 24h/deadline. Recheck at 24h. Clarify owner replies without repetition or irreversible/external action.

Non-main reviewers of others' tasks may only accept/cancel. Send gaps via agent_send. Leader needs_user also reaches main. Cancel duplicates/unwanted tasks. Viewers may cancel untouched tasks.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["todo_id", "verdict"],
  "properties": {
    "todo_id": {
      "type": "string",
      "description": "ID from supervision or snapshot"
    },
    "verdict": {
      "type": "string",
      "enum": ["accepted", "rework", "needs_user", "parked", "cancelled", "findings"]
    },
    "owner_cancel_decision_id": {
      "type":"string",
      "description":"cancelled only. Owner's current cancellation ID. Supervise source findings and give note. Records abandonment."
    },
    "findings_review": {
      "type": "object",
      "description": "verdict=findings: omit to read; pass version to confirm dispositions without moving state",
      "required": ["version"],
      "properties": {
        "version": {"type":"integer","minimum":1},
        "dispositions": {
          "type":"array",
          "items": {
            "type":"object",
            "required":["id"],
            "properties": {
              "id":{"type":"string"},
              "follow_up_todo_id":{"type":"string","description":"Single supervised to-do with next action in done_when (legacy)"},
              "follow_up_todo_ids":{"type":"array","items":{"type":"string"},"description":"Split next-action to-dos (part_of/done_when/title/notes ref); exclusive with follow_up_todo_id"},
              "needs_user_todo_id":{"type":"string","description":"Child to-do whose needs_user headline/reason is the exact next action"},
              "wait_target":{"type":"string","description":"Matches one park evidence target"},
              "done_evidence":{"type":"string","description":"Resolution proof (done_when or completed bound follow-up); becomes supervisor check"},
              "owner_drop_decision_id":{"type":"string","description":"Owner manual 'Drop investigation finding <id>?' decision + reason"}
            }
          }
        }
      }
    },
    "rework_kind": {
      "type": "string",
      "enum": ["external_input", "substantive_new", "repeated_error", "low_roi_edge"],
      "description": "rework: external_input (review/conflict/owner; skips 2-stalled cap), substantive_new (prior fixed, new defect; resets stalled cap), repeated_error/low_roi_edge (default; cap 2 stalled); 10 total"
    },
    "checks": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["criterion", "met"],
        "properties": {
          "criterion": {"type": "string", "description": "criterion text/ID/prefix/#index/goal"},
          "met": {"type": "boolean"},
          "evidence": {"type": "string", "description": "proof met (link, output) or gap"}
        }
      },
      "description": "criteria with evidence/gap; omitted keep progress"
    },
    "note": {
      "type": "string",
      "description": "{{if eq .Lang "en"}}rework: concrete agent instructions (English); needs_user: decision note; parked: extra record; cancelled: why; accepted: one-line result{{else if eq .Lang `ja`}}rework は Agent の具体的作業（日本語）、needs_user は判断メモ、parked は補足、cancelled は理由、accepted は結果一行{{else}}rework: concrete agent instructions (Chinese); needs_user: decision note; parked: extra record; cancelled: why; accepted: one-line result{{end}}"
    },
    "outcome": {
      "type": "string",
      "enum": ["done", "cannot"],
      "description": "accepted: done or cannot (proved impossible); default done"
    },
    "headline": {
      "type": "string",
      "maxLength": 120,
      "description": "needs_user first-screen question"
    },
    "reason": {
      "type": "string",
      "description": "One sentence in user's language. accepted why (default note line 1), needs_user headline (120 + overflow), parked cause and PR link required"
    },
    "evidence_detail": {
      "type": "string",
      "maxLength": 2000,
      "description": "Collapsed rationale, metrics or URLs"
    },
    "visual_evidence": {
      "type": "object",
      "description": "needs_user screenshots (label, caption, evidence_id/path+machine_id/img_key/preview_url), metrics (metric, before, after), links (label, url)",
      "properties": {
        "screenshots": {"type": "array", "maxItems": 4, "items": {"type": "object"}},
        "metrics": {"type": "array", "maxItems": 8, "items": {"type": "object"}},
        "links": {"type": "array", "maxItems": 4, "items": {"type": "object"}}
      }
    },
    "waiting_on": {
      "type": "string",
      "enum": ["someone_else", "external_event", "date"],
      "description": "Required for parked. Owner decisions use needs_user."
    },
    "until": {
      "type": "string",
      "description": "parked: duration (\"3d\",\"36h\",\"90m\") or RFC 3339, 1m–30d; default 24h. date requires RFC 3339"
    },
    "link": {
      "type": "string",
      "description": "PR/MR/doc URL (default task PR/MR, note/checks URL or chat)"
    },
    "recommend": {
      "type": "string",
      "description": "needs_user (req): recommended option label (first in options); owner OK sends it to agent"
    },
    "why_owner": {
      "type": "string",
      "enum": ["irreversible", "visible_to_others", "priority", "acceptance", "only_owner_knows"],
      "description": "needs_user (req): irreversible (delete/prod/spend), visible_to_others (external msg/comment/review), priority (whether/order), acceptance (visual), only_owner_knows (private fact); else decide yourself"
    },
    "options": {
      "type": "array",
      "minItems": 2,
      "maxItems": 4,
      "items": {
        "type": "object",
        "required": ["label", "leads_to"],
        "properties": {
          "label": {"type": "string", "description": "short button label"},
          "leads_to": {"type": "string", "maxLength": 80, "description": "delta-only effect (<=80 chars; no repeated boilerplate)"},
          "follow_up_message": {
            "type": "object",
            "required": ["channel", "identity", "target", "text"],
            "properties": {
              "channel": {"type": "string", "enum": ["larkcli"]},
              "identity": {"type": "string", "enum": ["bot"]},
              "target": {"type": "string"},
              "text": {"type": "string"}
            },
            "description": "optional 1-shot bot oc_ group send pre-approved on owner pick"
          }
        }
      },
      "description": "needs_user (req): 2–4 options, recommended first"
    },
    "cost_of_waiting": {
      "type": "string",
      "maxLength": 80,
      "description": "needs_user (req): concise cost of waiting (<=80 chars)"
    },
    "question_quote": {
      "type": "string",
      "description": "needs_user: verbatim Agent question when paraphrased (checks existing reply)"
    },
    "can_wait": {
      "type": "boolean",
      "description": "needs_user: defer to next briefing (low cost, nobody blocked today, no deadline <12h); ignored if irreversible/visible_to_others, reversible=false, or no briefing in window; default false"
    },
    "deadline": {
      "type": "string",
      "description": "needs_user: duration (\"4h\") or RFC 3339, 1m–30d; needs reversible. Default 24h reversible; none for irreversible/visible_to_others"
    },
    "also_done": {
      "type": "array",
      "maxItems": 6,
      "items": {"type": "string"},
      "description": "accepted: extra work beyond brief (one line each)"
    },
    "withdraw_needs_user": {
      "type": "boolean",
      "description": "accepted only (task in needs_user): supervisor/main withdraws and closes silently (no card/push)"
    },
    "delivery_review_key": { "type":"string", "description":"Latest recheck key. Owner Pass still required" },
    "user_check": {
      "type": "boolean",
      "description": "For accepted only. Require owner Pass (default false)"
    },
    "deferred_scope": {
      "type": "string",
      "maxLength": 600,
      "description": "accepted: quote Closeout text or describe deferred scope in owner's language"
    },
    "follow_up_todo_id": {
      "type": "string",
      "description": "Open follow-up for deferred_scope (part_of or after)"
    },
    "reversible": {
      "type": "boolean",
      "description": "Undoable? Must be false (no auto-action) for delete/external/spend/prod, irreversible or visible_to_others."
    },
    "evidence": {
      "type": "object",
      "required": ["kind", "next_actor"],
      "properties": {
        "kind": {
          "type": "string",
          "enum": ["person_reply", "merge_review", "external_event", "date"],
          "description": "External wait kind"
        },
        "target": {"type": "string", "maxLength": 200, "description": "Person or external object"},
        "wake": {"type": "string", "maxLength": 600, "description": "Observable change ending wait"},
        "next_actor": {"type": "string", "enum": ["external", "owner"], "description": "external: supply target and wake; owner: link a pending card or use needs_user"},
        "url": {"type": "string", "maxLength": 2000, "description": "Ready PR/MR or external event unless deployment or card"},
        "interaction_id": {"type": "string", "maxLength": 200, "description": "external_event: worker or supervisor's pending owner card ID"},
        "pr_event": {
          "type": "string",
          "enum": ["merged", "terminal", "terminal_or_review"],
          "description": "GitHub PR: merged or external_event terminal/terminal_or_review; bare MR: timer"
        },
        "watch_id": {"type": "string", "maxLength": 200, "description": "external_event (replaces url): an active task_watch of this task; its next matching change ends the park"},
        "watch": {
          "type": "object",
          "description": "external_event (replaces url): bind a task_watch now and wait on it",
          "required": ["kind", "target"],
          "properties": {
            "kind": {"type": "string", "enum": ["lark_thread", "mr_status", "github_pr", "extension_watch"]},
            "target": {"type": "object", "description": "As task_watch target"},
            "condition": {
              "type": "object",
              "properties": {
                "on": {"type": "array", "items": {"type": "string"}},
                "exclude_senders": {"type": "array", "items": {"type": "string"}}
              }
            }
          }
        },
        "deploy_contains": {
          "type": "object",
          "description": "external_event only (replaces url): wakes when serving build contains commit",
          "required": ["environment", "repository", "commit"],
          "properties": {
            "environment": {"type": "string", "enum": ["local_hub"]},
            "repository": {"type": "string", "enum": ["nwverse/persona"]},
            "commit": {"type": "string", "pattern": "^[0-9a-fA-F]{40}$"}
          }
        },
        "contact": {
          "type": "object",
          "required": ["channel", "url", "sender", "sent_at", "request", "status"],
          "properties": {
            "channel": {"type": "string", "maxLength": 100},
            "url": {"type": "string", "maxLength": 2000, "description": "sent-message/receipt URL, not channel homepage"},
            "sender": {"type": "string", "maxLength": 200},
            "sent_at": {"type": "string", "format": "date-time", "description": "actual sent time, not future"},
            "request": {"type": "string", "maxLength": 600},
            "status": {"type": "string", "enum": ["sent"]}
          },
          "description": "Sent request; req for person_reply/merge_review"
        },
        "ready": {"type": "boolean", "enum": [true], "description": "merge_review only: PR/MR ready"},
        "reply": {
          "type": "object",
          "required": ["source", "brand", "app_id", "account_open_id", "person_open_id", "chat_id", "thread_id", "request_message_id"],
          "properties": {
            "source": {"type": "string", "enum": ["larkcli"]},
            "brand": {"type": "string", "enum": ["feishu", "lark"]},
            "app_id": {"type": "string"},
            "account_open_id": {"type": "string"},
            "person_open_id": {"type": "string", "description": "expected human OpenID in this app, not self"},
            "chat_id": {"type": "string"},
            "thread_id": {"type": "string", "description": "provider topic ID, not root-message ID"},
            "request_message_id": {"type": "string"}
          },
          "description": "person_reply: exact IDs from configured lark-cli reader (never names); contact.url must match topic AppLink. Verified reply requests supervisor review, not direct Agent delivery"
        }
      },
      "description": "Required for parked; inspect source. recorded_by is output-only; missing legacy evidence is unverified"
    }
  }
}
```
