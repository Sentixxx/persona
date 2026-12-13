Plan work. Check machines_list, KB, agents_list and preferences. Main/lead, readonly, user_requested and preapproved start now. Others/owner_step need 开始. Queued means dispatched. Reuse via agent_send. Separate reminders and events.

Omit machine for auto placement. Main assigns leads (agent_transfer persists). Leads own tasks, escalate needs_user to main and can plan/review direct workers. Incompatible leads need supervision_policy. Overlap: task_scope then agent_send (restarts user_check). distinct_from requires separate scope/independent validation, not deployment/new requirements. Use todo_id for unassigned tasks.

Writes need done_when, readonly=false and write permission. Readonly needs goal. Claude/agy readonly uses bypassPermissions, Codex plan unless assistant.readonly_mode=prompt, pi/cursor refuse. Use completion_mode for drafts/review, continues + continues_why to resume, task_retry for failed starts, task_scope + scope_revision for changes.

An explicit repository URL or path takes precedence. Non-repository tasks need no lookup (not a mandatory dispatch preflight). Set machine and cwd separately from bindings. Saved backend/container operation_id needs todo_id. New containers need ready repos.

New isolates (branch defaults to task/<todo id>). Existing requires clean unused checkout. Queue waits FIFO if requested or owner waits. Scratch isolates (omit cwd). None creates nothing. Defaults: none if readonly, writable default otherwise (new if busy). Honor org readonly. Engine setup failure stops dispatch. Acceptance keeps workspaces. Only owners close terminals on acceptance.

`wait_seconds` observes up to 50s after dispatch. Inline observation gives `completed` (this input's `reply`), `question` (pending `interaction_id`), `timeout`, `cancelled`, `unavailable`, `interrupted` or `failed`. Records known input and session IDs. Never answers questions, accepts tasks, resends or cancels. Normal supervision and `task_review` apply. Older nodes time out to avoid an unrelated reply. Only one immediately dispatchable task waits.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": [
    "tasks"
  ],
  "properties": {
    "wait_seconds": {
      "type": "integer",
      "minimum": 0,
      "description": "0/omitted: normal receipt"
    },
    "supervisor": {
      "type": "string",
      "description": "optional leader id (assistant.leaders), selected by main; omitted: planning lead or main"
    },
    "tasks": {
      "type": "array",
      "minItems": 1,
      "maxItems": 8,
      "items": {
        "type": "object",
        "required": [
          "title",
          "prompt",
          "role",
          "readonly",
          "user_requested",
          "why"
        ],
        "properties": {
          "title": {
            "type": "string",
            "description": "{{if eq .Lang "en"}}Card title in English, under 20 characters.{{else if eq .Lang "ja"}}カードに表示する日本語のタイトル（20文字未満）。{{else}}Card title in Chinese, under 20 characters.{{end}}"
          },
          "context": {"type": "string", "description": "extra facts; no project background"},
          "prompt": {
            "type": "string",
            "description": "goal, bounds and facts; manager adds context, criteria and rules"
          },
          "skip_project_memory": {
            "type": "boolean",
            "description": "default false; true skips project/direction memory in prompt"
          },
          "pool": {
            "type": "string",
            "description": "pool id or alias; it picks the computer"
          },
          "machine": {
            "type": "string",
            "description": "Machine id."
          },
          "machine_policy": {
            "type": "string",
            "enum": ["fixed", "flexible"],
            "description": "fixed (default) or flexible (health-based moves for portable work)"
          },
          "placement_constraints": {
            "type": "object",
            "additionalProperties": false,
            "description": "Auto-placement constraints when machine is omitted.",
            "properties": {
              "os": {"type": "string", "enum": ["linux", "darwin", "windows"]},
              "capabilities": {"type": "array", "maxItems": 16, "items": {"type": "string"}},
              "require_hub": {"type": "boolean", "description": "default false (excludes hub)"},
              "workload": {"type": "string", "enum": ["light", "standard", "heavy"]},
              "candidate_machines": {"type": "array", "maxItems": 32, "items": {"type": "string"}}
            }
          },
          "cwd": {
            "type": "string",
            "description": "Abs or ~/ dir; omit for scratch/backend/container."
          },
          "workspace": {
            "type": ["string", "object"],
            "description": "policy; existing: path/id",
            "oneOf": [
              { "type": "string", "enum": ["new", "none", "scratch"] },
              { "type": "object", "required": ["none"], "additionalProperties": false, "properties": { "none": { "type": "boolean", "const": true } } },
              { "type": "object", "required": ["scratch"], "additionalProperties": false, "properties": { "scratch": { "type": "boolean", "const": true } } },
              { "type": "object", "required": ["backend"], "additionalProperties": false, "properties": { "backend": { "type": "object", "required": ["operation_id"], "additionalProperties": false, "properties": { "operation_id": { "type": "string", "minLength": 1 }, "host": { "type": "string" } } } } },
              { "type": "object", "required": ["container"], "additionalProperties": false, "properties": { "container": { "type": "object", "additionalProperties": false, "properties": { "selected_repo_ids": { "type": "array", "minItems": 1, "items": { "type": "string", "minLength": 1 } }, "operation_id": { "type": "string", "minLength": 1 }, "host": { "type": "string" } } } } },
              { "type": "object", "required": ["existing"], "additionalProperties": false, "properties": { "existing": { "type": "string", "minLength": 1 }, "queue": { "type": "boolean" } } },
              { "type": "object", "required": ["new"], "additionalProperties": false, "properties": { "new": { "type": "object", "additionalProperties": false, "properties": { "branch": { "type": "string" } } } } }
            ]
          },
          "launcher": {
            "type": "string",
            "description": "listed launcher; omit for Coding default"
          },
          "host": {
            "type": "string",
            "description": "agy (companion) or enabled engine"
          },
          "model": {
            "type": "string",
            "description": "model id/alias; empty: launcher default"
          },
          "model_aliases": {"type":"object","description":"Claude Code IDs: sonnet_model, haiku_model, opus_model, fable_model, subagent_model.","additionalProperties":{"type":"string"}},
          "permission": {
            "type": "string",
            "enum": [
              "default",
              "acceptEdits",
              "plan",
              "auto",
              "bypassPermissions"
            ],
            "description": "mode; empty: writable default; TRAE/omp take none"
          },
          "role": {
            "type": "string",
            "enum": ["worker", "leader"],
            "description": "worker or leader (starts/reviews direct workers)"
          },
          "ultracode": {
            "type": "boolean",
            "description": "large tasks only (Claude Code 2.1.284+ multi-agent); small: false; never in prompt/title"
          },
          "multi_issue_report": {"type":"boolean","description":"Only for a report investigating several issues; requires a findings list before park or close."},
          "readonly": {
            "type": "boolean",
            "description": "true only for read-only tasks; false for authorized edits. Adds「本任务只读：不改项目文件、不提交、不对外写入」when true"
          },
          "work_mode": {
            "type": "string",
            "enum": ["execute", "research", "coordinate"],
            "description": "New task only. Defaults to research for readonly and execute otherwise."
          },
          "completion_mode": {
            "type": "string",
            "enum": ["inherit", "draft", "ready", "landed", "verified"],
            "description": "New task. Inherit uses assistant settings. Draft is a draft artifact, ready is for review, landed is merged or published, verified is confirmed live."
          },
          "user_requested": {
            "type": "boolean",
            "description": "True only if user's latest message asked for it."
          },
          "owner_step": {"type": "string", "enum": ["money", "outward", "irreversible"], "description": "money, outward speech, or unagreed irreversible step"},
          "why": {
            "type": "string",
            "description": "{{if eq .Lang "en"}}One-line reason in English for the machine, directory and model.{{else if eq .Lang "ja"}}コンピュータ、ディレクトリ、モデルを選ぶ理由を日本語で一行に記述します。{{else}}Chinese one-line reason for machine, directory and model.{{end}}"
          },
          "done_when": {
            "type": "array",
            "maxItems": 6,
            "items": {
              "type": "string"
            },
            "description": "{{if eq .Lang "en"}}Checkable acceptance results in English, one per entry, shared with the Agent. Nonempty for writable tasks; ignored with continues.{{else if eq .Lang "ja"}}Agent に伝える確認可能な完了条件を日本語で一項目ずつ記述します。書き込み可能なタスクは一つ以上必須です。continues 指定時は無視されます。{{else}}Chinese checkable acceptance results told to Agent, one per entry. Nonempty for writable tasks; ignored with continues.{{end}}"
          },
          "goal": {
            "type": "string",
            "description": "{{if eq .Lang "en"}}Owner's one-line outcome in English. Required for read-only tasks; writable tasks default to the title.{{else if eq .Lang "ja"}}ユーザーが得る結果を日本語で一行に記述します。読み取り専用タスクでは必須です。書き込み可能なタスクで省略した場合はタイトルを使います。{{else}}Owner's one-line Chinese outcome. Required read-only; writable defaults to title.{{end}}"
          },
          "out_of_bounds": {
            "type": "array",
            "maxItems": 6,
            "items": {
              "type": "string"
            },
            "description": "{{if eq .Lang "en"}}Optional forbidden actions or areas in English, one per entry.{{else if eq .Lang "ja"}}任意の禁止事項や対象外の範囲を日本語で一項目ずつ記述します。{{else}}Optional forbidden actions/areas, in Chinese, one per entry.{{end}}"
          },
          "due": {"type": "string", "description": "date/RFC3339 or 2h/3d; omit: kept/auto"},
          "continues": {
            "type": "string",
            "description": "Original todo id (needs continues_why); reuses todo/brief, stops prior Agents, reopens if closed."
          },
          "scope_revision": {
            "type": "string",
            "description": "With continues after scope change: exact task_scope scope_revision."
          },
          "continues_why": {
            "type": "string",
            "description": "With continues: one-line replacement reason."
          },
          "distinct_from": {
            "type": "array",
            "items": {
              "type": "object",
              "required": [
                "todo_id",
                "reason"
              ],
              "additionalProperties": false,
              "properties": {
                "todo_id": {
                  "type": "string"
                },
                "reason": {
                  "type": "string",
                  "minLength": 1
                }
              }
            },
            "description": "new tasks only: explain each conflicting open todo. Reasons stay in the brief"
          },
          "started_why": {
            "type": "string",
            "description": "Non-owner-requested start reason saved in brief."
          },
          "attachments": {
            "type": "array",
            "maxItems": 8,
            "items": {
              "type": "string"
            },
            "description": "Abs paths of chat files (Claude/app); copied with updated mentions."
          },
          "expect_minutes": {
            "type": "integer",
            "minimum": 0,
            "description": "Optional minutes override (0/omit: auto or 60m)."
          },
          "project": {
            "type": "string",
            "description": "Existing kb_list projects slug/name; no near-duplicates."
          },
          "audience": {
            "type": "string",
            "enum": [
              "human",
              "autonomous"
            ],
            "description": "Optional to-do audience."
          },
          "direction_id": {
            "type": "string",
            "description": "Direction id."
          },
          "part_of": {
            "type": "string",
            "description": "Request todo this is a piece of."
          },
          "after": {
            "type": "array",
            "items": {
              "type": "string"
            },
            "description": "With part_of: prerequisite pieces."
          },
          "todo_id": {
            "type": "string",
            "description": "Caller's open/failed-start todo with no live Agent; equals continues if both set."
          },
          "inbox_item": {
            "type": "string",
            "description": "Inbox ID or 'none' to skip. Omit for strong-match inference outside continuations. Never files or replies."
          },
          "tier": {
            "type": "string",
            "description": "Agent preset from 模型档位; explicit launcher/model/effort/speed override."
          },
          "speed": {
            "type": "string",
            "enum": ["standard", "fast", "ultrafast"],
            "description": "new-start speed; standard/omitted: default; Codex: fast/ultrafast; Claude Code: fast"
          },
          "effort": {
            "type": "string",
            "description": "Explicit effort; omit for tier/purpose default."
          }
        }
      }
    }
  }
}
```
