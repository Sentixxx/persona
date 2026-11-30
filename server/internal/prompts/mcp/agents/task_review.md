accepted closes after delivery_gate (default merged: park verified open PRs and issues). user_check keeps the task and Agent open until owner Pass. Active-work closure: accepted+user_check makes Pass confirm; needs_user never releases it. Start may opt in to idle-tab cleanup after accepted done unless user_check; report closed/skipped/pending, never close tabs. Rework: stalled/low-ROI cap 2; external_input/substantive_new cap 10 total. Replace stopped Agents with agent_start. Park external waits with evidence.

For accepted (outcome=done), list each done_when once in checks (met=true, nonblank evidence); put extra work in also_done. Outcome=cannot, cancelled and criteria-free tasks keep prior rules. For uncovered scope or outstanding Closeout Missing/Waiting, use needs_user, or record the outstanding text in deferred_scope with an open linked follow_up_todo_id. Before acceptance, including user_check, confirm each finding disposition with verdict=findings.

Give accepted outcome/reason/link. Bare acceptance of requested read-only work needs a visible assistant reply after the latest Agent turn or the result in reason/note during supervision in its original chat. Give a direct PR/MR/doc link when available. The hub passes verification unless user_check. Reversible needs_user can default to recommend at 24h/deadline. Recheck at 24h. can_wait needs low cost, nobody blocked today and no deadline within 12h. Clarify owner replies without repeating or acting irreversibly/externally.

A non-main reviewer of another supervisor's task may only accept/cancel; send gaps via agent_send. A leader's needs_user reaches main too. Cancel duplicates/unwanted tasks. Viewing alone permits untouched cancellation.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["todo_id", "verdict"],
  "properties": {
    "todo_id": {
      "type": "string",
      "description": "the task's todo id (todo_…), from the 督办 message or the context snapshot"
    },
    "verdict": {
      "type": "string",
      "enum": ["accepted", "rework", "needs_user", "parked", "cancelled", "findings"]
    },
    "findings_review": {
      "type": "object",
      "description": "verdict=findings: omit to read; pass displayed version to confirm dispositions without moving task state.",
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
              "follow_up_todo_id":{"type":"string","description":"Single supervised to-do with next action in done_when (legacy)."},
              "follow_up_todo_ids":{"type":"array","items":{"type":"string"},"description":"To-dos splitting next action; bind via part_of, done_when, or explicit title/notes ref. Exclusive with follow_up_todo_id."},
              "needs_user_todo_id":{"type":"string","description":"Child to-do whose needs_user card reason is the exact next action."},
              "wait_target":{"type":"string","description":"May match one park evidence target."},
              "done_evidence":{"type":"string","description":"Resolution proof (next action in done_when or completed bound follow-up); becomes supervisor check."},
              "owner_drop_decision_id":{"type":"string","description":"Owner's manual 'Drop investigation finding <id>?' decision + reason."}
            }
          }
        }
      }
    },
    "rework_kind": {
      "type": "string",
      "enum": ["external_input", "substantive_new", "repeated_error", "low_roi_edge"],
      "description": "rework: external_input (review/conflict/owner; skips 2-stalled cap), substantive_new (prior fixed, new defect; resets stalled cap), repeated_error/low_roi_edge (default; cap 2 stalled, 10 total)"
    },
    "checks": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["criterion", "met"],
        "properties": {
          "criterion": {"type": "string", "description": "one done_when criterion (or task goal if none)"},
          "met": {"type": "boolean"},
          "evidence": {"type": "string", "description": "proof met (link, output) or gap"}
        }
      },
      "description": "criteria with evidence/gap; updates state/evidence/time/supervisor. Omitted keep progress"
    },
    "note": {
      "type": "string",
      "description": "{{if eq .Lang "en"}}rework: what the agent is to do (English, concrete); needs_user: what the user is to decide; parked: anything more than reason, for your own record; cancelled: why; accepted: the result in a line{{else if eq .Lang `ja`}}rework は Agent が行う具体的な作業を日本語で記述します。needs_user はユーザーが決めること、parked は reason 以外に記録する補足、cancelled は理由、accepted は結果を一行で記述します{{else}}rework: what the agent is to do (Chinese, concrete); needs_user: what the user is to decide; parked: anything more than reason, for your own record; cancelled: why; accepted: the result in a line{{end}}"
    },
    "outcome": {
      "type": "string",
      "enum": ["done", "cannot"],
      "description": "accepted: done (work complete or answer yes) or cannot (proved impossible); default done"
    },
    "reason": {
      "type": "string",
      "description": "one sentence in the user's language: accepted (why; default note's first line), needs_user (required: what to decide), or parked (required: what it waits for; include PR link if waiting on a PR)"
    },
    "waiting_on": {
      "type": "string",
      "enum": ["someone_else", "external_event", "date"],
      "description": "parked (req): someone_else (person acts/replies), external_event, or date. Owner decisions use needs_user (legacy owner_priority stays readable)"
    },
    "until": {
      "type": "string",
      "description": "parked: duration (\"3d\",\"36h\",\"90m\") or RFC 3339, 1m–30d; default 24h. date requires RFC 3339"
    },
    "link": {
      "type": "string",
      "description": "accepted/needs_user: direct PR/MR/doc URL when available (shown on decision card); defaults to task PR/MR, note/checks URL, or chat"
    },
    "recommend": {
      "type": "string",
      "description": "needs_user (required): recommended option label (first in options); owner OK sends it to the agent"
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
          "leads_to": {"type": "string", "description": "one sentence: what choosing it leads to"}
        }
      },
      "description": "needs_user (required): 2–4 options, recommended first"
    },
    "cost_of_waiting": {
      "type": "string",
      "description": "needs_user (required): one sentence on the cost of waiting"
    },
    "question_quote": {
      "type": "string",
      "description": "needs_user: the Agent's question verbatim when reason paraphrases it (hub checks for an existing reply)"
    },
    "can_wait": {
      "type": "boolean",
      "description": "needs_user: defer to next briefing (low cost, none blocked today, no deadline <12h); no push/card, in Needs you. Ignored if irreversible/visible_to_others, deadline <12h, reversible=false, or no facts briefing within 24h & >=12h before deadline; default false"
    },
    "deadline": {
      "type": "string",
      "description": "needs_user: wait duration (\"4h\") or RFC 3339, 1m–30d; needs reversible. Default 24h reversible; none for irreversible/visible_to_others"
    },
    "also_done": {
      "type": "array",
      "maxItems": 6,
      "items": {"type": "string"},
      "description": "accepted: extra work beyond brief (one line each), listed after criteria"
    },
    "withdraw_needs_user": {
      "type": "boolean",
      "description": "accepted only, task in needs_user: its supervisor or main takes it back and closes it silently (no card/push)"
    },
    "user_check": {
      "type": "boolean",
      "description": "accepted only: owner verifies the result or active-work closure; shows \"Please verify\" until \"Pass\"; default false"
    },
    "deferred_scope": {
      "type": "string",
      "maxLength": 600,
      "description": "accepted: quote outstanding Closeout text or describe deferred scope in the owner's language"
    },
    "follow_up_todo_id": {
      "type": "string",
      "description": "Open follow-up for deferred_scope, linked through part_of or after"
    },
    "reversible": {
      "type": "boolean",
      "description": "with deadline: whether recommend is undoable; false for delete/external/spend/prod (never auto-taken; required false for irreversible/visible_to_others)"
    },
    "evidence": {
      "type": "object",
      "required": ["kind", "target", "wake", "next_actor"],
      "properties": {
        "kind": {
          "type": "string",
          "enum": ["person_reply", "merge_review", "external_event", "date"],
          "description": "External wait kind"
        },
        "target": {"type": "string", "maxLength": 200, "description": "Person or external object"},
        "wake": {"type": "string", "maxLength": 600, "description": "Observable change ending wait"},
        "next_actor": {"type": "string", "enum": ["external", "owner"], "description": "external: third party/system/time, no prior owner step; owner: use needs_user"},
        "url": {"type": "string", "maxLength": 2000, "description": "Required for merge_review (ready PR/MR); external_event unless deploy_contains"},
        "interaction_id": {"type": "string", "maxLength": 200, "description": "external_event only: this worker's pending owner request ID from agents_list"},
        "pr_event": {
          "type": "string",
          "enum": ["merged", "terminal", "terminal_or_review"],
          "description": "GitHub PR only: merged (this PR merges), external_event also terminal (merge/close) or terminal_or_review (+new reviews)"
        },
        "deploy_contains": {
          "type": "object",
          "description": "external_event only, replacing url; wakes when serving build contains commit",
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
          "description": "Sent request; required for person_reply/merge_review"
        },
        "ready": {"type": "boolean", "enum": [true], "description": "merge_review only: PR/MR ready for review"},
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
