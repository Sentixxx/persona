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
| `outward` | outward-facing or irreversible actions | `message_send`, `inbox_post`, `mail_send`, `agent_communication`, `computer_run`, `machine_redeploy` |
| `report` | the caller's own reports and questions | `report_to_supervisor`, `tree_report`, `ask_user` |

A tool no rule names (an extension's or a connector's) is `outward`: the strictest domain. A tool with several actions
takes the domain of its widest one (`agent_communication` reads and sends, so it is `outward`).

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
| `deployer` | allow | deny | deny | deny | deny | ask_owner | allow | isolated_write |

Every preset is at most `global_assistant`; `frontline` is at most every preset.

### The deployer

`deployer` deploys Persona and nothing else: it integrates a branch that was already accepted, runs the standard build
and deployment scripts, checks the service's health and logs, and rolls back when something is wrong. It does no
ordinary development and no everyday work across projects.

- It reads work and its state (`observe`) and reports what it did (`report`): the to-do, the task, the project, the
  machines and resource status it needs to check before and after a deployment.
- It manages no records (`issue_manage`), projects (`project_admin`) or Agents (`dispatch`), and never touches the
  owner's personal data, messages, calendar, mail or phone (`personal_io`).
- Outward or irreversible actions (`outward`: `machine_redeploy`, sending a message, an extension's tool) wait for the
  owner's approval card.
- Its execution level is `isolated_write`: building and deploying run scripts through the shell, which `readonly`
  takes away.
- It runs only on the hub's own machine (see [Machine bound](#machine-bound)).

## Machine bound

A preset may be bound to machines. Every preset runs anywhere except `deployer`, which runs only on `local`: the hub's
own machine. The core holds the bound (`rolecap.Preset.AllowsMachine`, `rolecap.Policy.AllowsMachine`,
`rolecap.MachineIDLocal`); the adapter renders it (`rolecapadapt.MachineEffect`, `rolecapadapt.MachineWords`: no words
means any machine). The manager resolves a machine to `local` from the kind the hub lists it with, never from its
configured id, so a remote computer whose id is `local` is not the hub's own, and a machine the hub does not list
passes no bound. Domain and level overrides never lift a bound, and it is inherited rather than compared: every role
is met with the main chat's policy, so under a `deployer` main chat every other role runs only on `local` too.

The bound holds at four points (`server/internal/assistant/role_policy.go`):

- **Saving the settings**: a preset the main chat's or the background supervisor's machine cannot run is refused (400).
  Leaders and ordinary conversations are held when they run.
- **Starting or sending**: a send to a node (a new conversation by the role it starts as, an existing one by its
  resolved role) is refused before it leaves when the machine is outside the bound.
- **Every Persona tool call**: a conversation running off its bound has every Persona tool refused, even the ones its
  matrix allows, and discovers none. A call that names another machine (`machine`, `machine_id`, `target_machine`,
  such as `agent_start` or `tree_spawn`) outside the bound is refused whatever its domain allows; its own reports
  (`report`) stay open.
- **The local execution level**: off its bound the conversation starts at `none`.

Each refusal says the role may run only on the hub's own machine and names the machine it was asked to use.

## Scope

A policy is global or scoped to one project. A leader's assignment is scoped to the project it manages; a leader whose
project cannot be told is refused rather than treated as global. A call is decided for every project it names
(`project_id`, `project`, `parent_id`, and `id` for `project_update`), and the strictest effect wins: naming another
project is denied, except `report`.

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
wider. A project's override must also fit inside the leader assignment. At runtime the resolved policy is met with
the same ceilings, so a stored value that got past the check still grants no more. An `ask_owner` call is decided again
once the owner answers, so a policy narrowed while the card waited still holds.

## Enforcement

- **Persona tools, every runtime**: the manager decides each call (`roleToolRefusal`, on both the assistant's and an
  Agent's call path, before the project rules every conversation keeps; an Agent call the node attributes to a
  conversation only for visibility, and the attachment fetch behind `mail_save_attachment`, are held too) and drops
  denied tools from discovery. A
  refusal names the tool, its domain and the role so the model can correct course once instead of retrying.
- **Local tools, Claude Code only**: the manager sends the level with each send (`workspace_exec`); for `readonly` and
  `none` the node narrows Claude Code's built-in allow-list (`--tools`): `readonly` keeps reading and web tools without
  the shell, `none` keeps only `ToolSearch`, and a list that already lacks a tool (a supervision round's) never gains
  it. The level is part of the execution fingerprint, so a restricted conversation never adopts the warm spare or
  keeps a process started with more tools; a busy process with more tools than a newly narrowed level refuses the send
  until it is idle, and a cold compaction starts with the manager's current level when it is narrower. MCP servers are
  unchanged.
- Codex, the TRAE CLI and external adapters cannot take their shell away through a flag, so they start as before; the
  per-call Persona gate is their limit. Actions done through a shell (merging, deploying) are outside the Persona tool
  domains: only the execution level limits them.

A brand-new conversation starts at the `main` assignment's level when it starts as the main chat, else at the
`ordinary` assignment's level.

## Not covered yet

These gaps only matter once the owner assigns a preset; with none, every role keeps its earlier checks.

- **Project scope by resource.** A call is held to the projects its arguments name. A tool that addresses a record by
  its own id (`todo_update` with a to-do id) or lists across projects when no project is named (`todo_list`,
  `project_list`) is not resolved to the record's project first, so a project-scoped role can reach another project's
  records that way.
- **Direct attachment fetches.** The attachment fetch behind `mail_save_attachment` holds `deny`, but a node that
  fetches it directly (not through a hub tool call) is not asked for `ask_owner`, and an Agent's fetch without a
  conversation identity is not held.
- **Guest, room and proxy-reply calls.** A meeting room's, a group guest's and a proxy reply's tools are answered
  before the role gate; their own guest allow-lists hold them.
- **A settings save that cannot read the store.** While the owner saves the settings, a send takes its level from the
  stored settings; if the store cannot be read at that moment either, the process starts with its usual built-ins (its
  Persona tool calls are still refused).
- **Machines named inside nested arguments.** The machine bound reads a call's top-level `machine`, `machine_id` and
  `target_machine`; a machine named deeper in a call's arguments (inside a plan's steps) is not resolved.
- **A leader whose project cannot be told.** Its Persona tool calls are refused, but no execution level is sent, so its
  process starts with its usual built-ins.
