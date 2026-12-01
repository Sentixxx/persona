accepted closes after delivery_gate (default merged: park verified open PRs/issues). user_check keeps task and Agent open until owner Pass. Active-work closure: accepted+user_check makes Pass confirm; needs_user never releases it. Start may opt into idle-tab cleanup after accepted done unless user_check; report closed/skipped/pending, never close tabs. Rework caps: stalled/low-ROI 2; external_input/substantive_new 10 total. Replace stopped Agents with agent_start. Park external waits with evidence.

For accepted (outcome=done), list each done_when once in checks (met=true, nonblank evidence); put extra work in also_done. Outcome=cannot, cancelled and criteria-free tasks keep prior rules. For uncovered scope or Closeout Missing/Waiting, use needs_user or deferred_scope + open linked follow_up_todo_id. Before acceptance (including user_check), confirm findings via verdict=findings.

Give accepted outcome/reason/link. Bare acceptance of read-only work needs a visible reply after the latest Agent turn or the result in reason/note in its original chat. Give a direct PR/MR/doc link when available. Hub passes verification unless user_check. Reversible needs_user defaults to recommend at 24h/deadline; recheck at 24h. can_wait needs low cost, nobody blocked today, no deadline <12h. Clarify owner replies without repeating or acting irreversibly/externally.

Non-main reviewers of another supervisor's task may only accept/cancel; send gaps via agent_send. A leader's needs_user reaches main too. Cancel duplicates/unwanted tasks. To cancel an investigation follow-up at the owner's explicit decision, pass owner_cancel_decision_id from that follow-up and explain the choice in note; the same supervisor must own its source findings. The source retains the binding and owner-abandonment record; no completion is fabricated. Viewing alone permits untouched cancellation.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["todo_id", "verdict"],
  "properties": {
    "todo_id": {
      "type": "string",
      "description": "task todo id (todo_…) from 督办 message or context snapshot"
    },
    "verdict": {
      "type": "string",
      "enum": ["accepted", "rework", "needs_user", "parked", "cancelled", "findings"]
    },
    "owner_cancel_decision_id": {
      "type":"string",
      "description":"cancelled only: exact current owner-answer decision ID on this follow-up, interpreted by its supervisor as cancelling it. Requires note. Records owner abandonment on source findings before closing; never counts as completion."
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
      "description": "rework: external_input (review/conflict/owner; skips 2-stalled cap), substantive_new (prior fixed, new defect; resets stalled cap), repeated_error/low_roi_edge (default; cap 2 stalled, 10 total)"
    },
    "checks": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["criterion", "met"],
        "properties": {
          "criterion": {"type": "string", "description": "done_when criterion (or goal if none)"},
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
      "description": "needs_user (preferred): concise <=120-char core question for first screen; put long rationale/metrics in evidence_detail"
    },
    "reason": {
      "type": "string",
      "description": "one sentence in user's language: accepted (why; default note line 1), needs_user (legacy alias for headline; >120 chars splits to collapsed panel), parked (req: wait cause + PR link)"
    },
    "evidence_detail": {
      "type": "string",
      "maxLength": 2000,
      "description": "needs_user (optional): detailed justification, verification metrics, or raw URLs shown inside a collapsed panel"
    },
    "waiting_on": {
      "type": "string",
      "enum": ["someone_else", "external_event", "date"],
      "description": "parked (req): someone_else, external_event, or date. Owner decisions use needs_user"
    },
    "until": {
      "type": "string",
      "description": "parked: duration (\"3d\",\"36h\",\"90m\") or RFC 3339, 1m–30d; default 24h. date requires RFC 3339"
    },
    "link": {
      "type": "string",
      "description": "accepted/needs_user: direct PR/MR/doc URL; defaults to task PR/MR, note/checks URL, or chat"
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
      "description": "needs_user: defer to next briefing (low cost, no deadline <12h); ignored if irreversible/visible_to_others, reversible=false, or no briefing in window; default false"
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
    "user_check": {
      "type": "boolean",
      "description": "accepted only: owner verifies result or active-work closure (\"Please verify\" until \"Pass\"); default false"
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
        "url": {"type": "string", "maxLength": 2000, "description": "Req for merge_review (ready PR/MR); external_event unless deploy_contains"},
        "interaction_id": {"type": "string", "maxLength": 200, "description": "external_event only: worker pending owner request ID from agents_list"},
        "pr_event": {
          "type": "string",
          "enum": ["merged", "terminal", "terminal_or_review"],
          "description": "GitHub PR: merged, or external_event terminal/terminal_or_review"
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
