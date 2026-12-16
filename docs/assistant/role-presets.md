# Role presets and capability domains

One permission model for every assistant conversation. The main chat, a project's leader, the background supervisor and
an ordinary conversation are the same assistant: what tells them apart is the **preset** assigned to their role and the
**scope** it acts in. The model lives in `server/internal/rolecap` (a core: closed sets, the preset matrix, the tool
classification, delegation) and its adapter `rolecapadapt`; the manager applies it in `server/internal/assistant/role_policy.go`
and the node in `server/internal/node/role_exec.go`.

Who this serves: the owner, in advanced settings. Nothing changes for an owner who assigns no preset.

## Capability domains

Every Persona MCP tool belongs to exactly one domain (`rolecap.ClassifyTool`). A test holds every tool in
`prompts.ToolNames()` to an explicit entry, so a new built-in tool cannot fall through unclassified.

| Domain | What it covers | Examples |
|-|-|-|
| `observe` | read-only queries | `project_list`, `todo_get`, `kb_search`, `task_get`, `agents_list` |
| `issue_manage` | to-dos, tasks, directions and conversation bookkeeping | `todo_create`, `task_update`, `direction_name` |
| `project_admin` | projects and project-level configuration | `project_create`, `project_update`, `repository_add` |
| `dispatch` | starting, driving and supervising Agents | `task_plan`, `agent_start`, `task_review`, `interaction_answer`, `ask_escalate` |
| `personal_io` | the owner's personal data and settings | `phone_*`, `mail_*` (reads), `health_*`, `persona_settings`, `schedule_*` |
| `outward` | outward-facing or irreversible actions | `message_send`, `inbox_post`, `mail_send`, `computer_run`, `machine_redeploy` |
| `report` | the caller's own reports and questions | `report_to_supervisor`, `tree_report`, `ask_user` |

A tool no rule names (an extension's or a connector's) is `outward`: the strictest domain.

Each domain takes one effect: `allow`, `ask_owner` (the call waits for the owner's approval card on the phone, one card
per exact proposal) or `deny`. The local execution level `workspace_exec` is `none`, `readonly` or `isolated_write`.

## Presets

| Preset | observe | issue_manage | project_admin | dispatch | personal_io | outward | report | workspace_exec |
|-|-|-|-|-|-|-|-|-|
| `frontline` | deny | deny | deny | deny | deny | deny | deny | none |
| `global_assistant` | allow | allow | allow | allow | allow | ask_owner | allow | isolated_write |
| `project_master` | allow | allow | ask_owner | allow | deny | ask_owner | allow | readonly |
| `dispatcher` | allow | allow | deny | allow | deny | deny | allow | readonly |
| `verifier` | allow | deny | deny | deny | deny | deny | allow | readonly |
| `worker` | allow | deny | deny | deny | deny | deny | allow | isolated_write |
| `operator` | allow | allow | ask_owner | ask_owner | deny | ask_owner | allow | isolated_write |

Every preset is at most `global_assistant`; `frontline` is at most every preset.

## Scope

A policy is global or scoped to one project. A leader's assignment is scoped to the project it manages. A call that
names another project (`project_id` in its arguments) is denied, except `report`.

## Configuration

The assignments live in the tool visibility settings (`PUT /api/v1/assistant/tool-visibility`, stored with the other
visibility rules, owner-only):

```json
{"tool_visibility": {
  "role_presets": {
    "main": {"preset": "global_assistant"},
    "leader": {"preset": "project_master"},
    "background": {"preset": "dispatcher"},
    "ordinary": {"preset": "worker"}
  },
  "project_role_presets": {
    "<project id>": {"preset": "project_master", "domains": {"project_admin": "allow"}, "workspace_exec": "none"}
  }
}}
```

`domains` overrides single domains of the preset (a project's capability pool); `workspace_exec` overrides its level.
A role with no entry keeps the checks it had before presets existed.

## Children never exceed their parent

Every assignment other than the main chat's must fit inside the main chat's policy (or, without one, inside
`global_assistant`): the save is refused (`rolecap.Delegate`) when any domain, the execution level or the scope is
wider. At runtime the resolved policy is also met with that ceiling, so a stored value that got past the check still
grants no more.

## Enforcement

- **Persona tools, every runtime**: the manager decides each call (`roleToolRefusal`, on both the assistant's and an
  Agent's call path, before the project rules every conversation keeps) and drops denied tools from discovery. A
  refusal names the tool, its domain and the role so the model can correct course once instead of retrying.
- **Local tools, Claude Code only**: the manager sends the level with each send (`workspace_exec`); for `readonly` and
  `none` the node replaces Claude Code's built-in allow-list (`--tools`): `readonly` keeps reading and web tools without
  the shell, `none` keeps only `ToolSearch`. The level is part of the execution fingerprint, so a restricted
  conversation never adopts the warm spare or keeps a process started with more tools. Its MCP servers are unchanged.
- Codex, the TRAE CLI and external adapters cannot take their shell away through a flag, so they start as before; the
  per-call Persona gate is their limit. Actions done through a shell (merging, deploying) are outside the Persona tool
  domains: only the execution level limits them.

The assignment applies to an existing conversation's identity (the main chat, a leader); a brand-new conversation
gets its level from the next send that names it.
