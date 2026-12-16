# Projects

A Project gives one effort a place in Assistant. It can have a name, aliases, a description, a scope, and a link to a
knowledge base page. Open the Project to talk with its manager or browse the sessions, to-dos, and Inbox items that
belong there.

## The project tree

The main Assistant conversation is the root. Projects are its children. A Project can have sub-projects, ordinary
sessions, or workers, and each sub-project can have its own manager. The same [session tree](session-tree.md) holds
every level. Each move and each new level must fit the parent’s depth limit. The default limit is three levels below
the root, with a hard limit of sixteen.

## Project managers

A project manager is an Assistant leader named after its project. It uses the same leader settings and conversation
startup as an existing routing leader and the General Master for Unsorted. The project binding and routing rules
determine which work the leader receives.

Creating a project registers one dormant leader. It appears in the leaders list immediately. Opening it, messaging it,
or delivering a worker report starts its Assistant conversation. The running conversation appears in session lists and
uses the project node's runtime address. Details, background refreshes, and private app-only permission cards can
leave the leader dormant. Idle headless processes can hibernate. For a conversation hosted by a runtime, Persona
waits for the runtime to report it offline before marking it hibernated. The next open, message, or report resumes
the conversation within the session tree's capacity limits. The project keeps its direction, children, and history.
A dormant leader can be included when editing the Assistant's leaders list.

The Manager section on the project page opens the leader's conversation and edits its execution pool, computer, and
working directory. Unsorted offers the same editor when a General Master is configured.

- **Pool.** The leader runs the launcher, model, and effort its node pool picks. With none it runs as the main
  Assistant does: the main chat pool (`assistant.main`), then the main chat model settings (which follow `assistant`).
  The background supervision settings (`assistant.supervise`) do not apply to leaders. The option a conversation
  starts on is pinned on the leader (`launch_pin`) for that conversation's life, so a later resolve of the pool never
  moves it to another agent kind; a change of the leader's pool resolves again. A pool the leader names that cannot run
  on its computer, or is full, refuses the start; an inherited one falls back to the model settings.
- **Runnable launcher.** Before a leader conversation starts, its launcher must be able to host an interactive
  conversation on that computer: present there and in scope, and, for a Messages API provider, with the agent CLI it
  launches through (Claude Code) installed. An inherited pool option that fails this falls back to the main chat model
  settings, and the reason is logged. A launcher of the leader's own (its pool, or a launcher saved before pools)
  that fails it, or main chat settings that fail it too, refuse the open with state `needs_device` and a message
  naming the launcher. Nothing is started.
- **Computer.** Optional. A leader conversation stays on the computer it runs on: a pool never splits it across
  computers. With no computer set and no conversation yet, the pool picks where it starts; with no pool, the
  Assistant's computer.
- **Working directory.** Defaults to the first enabled rule's concrete folder for that computer, then the computer's
  home. The manager has the Assistant's tools there as well: the computer records that it started the conversation as
  an Assistant conversation (its start identity, or for an agent runtime such as Antigravity, the Assistant start),
  and keeps that record across restarts. The folder grants nothing, so another session in the same folder stays an
  ordinary agent session, and a session in a user's terminal is never the Assistant.

A manager's reach is the Assistant's. It starts work with `task_plan` and `agent_start`, sends to Main and to other
projects' sessions, and is not held to the session tree's reference limits, which apply to the sessions below it. A
session that only shares the project node's address, without being its leader conversation, stays fenced.

The project's default execution pool applies to the project's tasks and worker sessions, not to its manager.
Placement changes take effect at the leader's next start. If a different computer, working directory, or agent
requires a new session, the previous conversation remains available in history.

The project API accepts an optional `manager_settings` object on create and update with `pool_id`, `machine_id`, and
`cwd`. An omitted object preserves saved overrides on update. An empty object restores the defaults. The Unsorted page
uses `PUT /api/v1/projects/unsorted` to save the same object. `launcher`, `model`, and `effort`, saved before pools,
are read only: still honored (the model and effort as the pool's override, the launcher while no pool applies), kept
by a save that leaves `pool_id` as it was, and dropped by one that changes it. A save never sets them.
The configured computer must be reachable to open a leader.

A manager is reported `running` only when its conversation is on its computer. A start is given a short grace while
it comes up. After that, a handle whose conversation the computer does not list (it exited right after starting, or
it is gone) reads as `not_started`. The next open clears that handle, records it in the project's history, and starts
a new conversation on the current settings, so a changed pool takes effect. A start whose conversation does not show
up within a few seconds fails the open with state `not_started` instead of returning a dead session. The General
Master for Unsorted follows the same rules.

On startup, Persona replaces a placeholder binding with a dormant leader and records an old runtime handle in the
project's history before clearing it. Registered legacy leaders keep their existing bindings. Archiving or merging a
project ends its direction and preserves its history. Open supervision assignments go to the active parent project's
leader, the General Master, or Main, in that order. New internal cards use that destination while the handoff saves.

## Directions and Issue intake

A project's **directions** (project streams, `projects/streams.go`) are second-level topic groups inside one project,
such as "Sidebar experience" or "Permissions". The project's manager keeps them; each Issue (a to-do) may be filed
under one through the nullable `todos.project_stream_id`. They are not leader conversations: a project's
`master_direction_id` and a to-do's `direction_id` keep naming those. An active direction's name is unique in its
project; archiving a direction keeps its Issues' filing, and the board shows them as unfiled until they are filed
again. A project keeps at most 64 directions, archived ones included.

Owner routes: `GET|POST /api/v1/projects/{id}/streams`, `PATCH /api/v1/projects/{id}/streams/{stream_id}`,
`POST /api/v1/projects/{id}/streams/{stream_id}/archive` and `PUT /api/v1/projects/{id}/issues/{issue_id}/stream`
(`{"stream_id": ""}` clears it). `GET /api/v1/projects/{id}/board` is the project → direction → Issue projection:
each active direction and the unfiled group with its Issues, each Issue in one of four lanes (`intake`,
`in_progress`, `needs_user`, `done`; a question that can wait counts as `needs_user`), a one-line summary (the
work's wait reason, then the owner's latest comment, then its stage, then its description), and its active Agents
(count and up to three labels; released, offline or finished runs are only counted as dormant). `done_limit`
(default 20) bounds the done Issues kept per group; the counts include all of them. The main assistant and active
project leaders manage directions with `project_stream_list`, `project_stream_create`, `project_stream_update`, and
file Issues with the `project_stream_id` argument of `todo_create` and `todo_update`.

On the web, a project page opens on its **Directions** tab (`web/src/modules/projects/ProjectDirectionsBoard.tsx`), which
draws the board as returned: Unfiled first, then active directions, each with its lane counts and Issues (title, state,
one-line summary, active Agent count and labels). Filter chips narrow it to one state, with Needs you highlighted and
a Decide shortcut to the Issue. The sessions behind an Issue stay folded until opened, and only then read from the
project workspace. The owner adds an Issue from the top of the tab (unassigned, so the intake patrol files it, or
filed at once under a chosen direction), creates, edits, archives and restores directions, moves Issues between
directions, loads more delivered Issues, and switches the intake patrol on or off.

The **intake patrol** (`projects/intake.go`) lets the owner only file Issues. Every few minutes (default 5) it tells
each live project's manager about the project's unclaimed Issues: open, in the to-do section (not someday, not a
question that can wait), with no active Agent and no hand-off sent or pending. The message lists up to 8 of them,
oldest first, with the project's active directions, and asks the manager only to assess and delegate: file each
Issue under a direction (creating one when none fits), judge its difficulty, pick a pool or model, machine and
directory, and hand it to an independent Agent with `task_plan`, leaving merges, deploys and outward actions to the
owner. The ledger `project_intake_wakes` keeps one Issue quiet for the cooldown (default 120 minutes) whatever
happens to it meanwhile, so a manager that edits an Issue it cannot take yet does not wake itself again; a failed
delivery is retried after a quarter of the cooldown. A new Issue created without an assignee runs the patrol at
once; a mesh member leaves it to the center. `GET|PUT /api/v1/projects/intake-settings` reads and changes
`disabled`, `interval_minutes`, `cooldown_minutes` and `max_issues_per_wake`.

## Filing and Unsorted

Filing a session moves its subtree below the Project. The manager registers live and historical sessions in the tree.
The move narrows its depth, concurrency, write, and outbound permissions to those of its new parent. Filing the session
out moves it directly under Main. Unsorted shows top-level sessions, to-dos, and Inbox items with their related items
nested below them. Expand a row to see its subtree. Live and recent sessions appear first. Standalone sessions that
are offline and have had no activity for at least seven days appear in the collapsed Older group. To-dos and Inbox
items can have attachments to tree nodes.
A session’s filing record keeps its lock and history while the parent edge carries its membership. The live session
ID and the durable tree ID address the same filing. Moving a subtree across projects updates its recorded membership
and parent edge together.

An owner filing stays locked, including a choice to keep an item outside Projects. Repeating an identical filing preserves
its timestamp. A held-out session and descendants below it cannot inherit a Project through that session. A descendant can
still be filed explicitly. A held-out session can still route messages through its folder rule or the Unsorted fallback.

### Effective Projects

A registered session’s effective Project comes from its parent chain. A session directly below a Project has its
own membership there. A deeper session inherits the nearest Project. To-dos and Inbox items start from their
attachments. An Inbox item can also inherit through its linked to-do. A hold-out stops inheritance.

Only the owner can read project definitions and filings through the Project API. Agents within a project can use the
manager’s agent tools for their own subtree. Reports flow up to the project manager and are kept as tree events.
For supervised work, Persona records the reported to-do updates before delivering the report. The
guardrails share the [session tree’s trust model](session-tree.md#trust-model).

Projects can be `active`, `paused`, `archived`, or `merged`. New filings and manager starts require an active Project.
Existing attachments and locks survive status changes. The merged status records the destination Project.

## Automatic sorting

One ordered ruleset covers sessions, to-dos, and Inbox items. Each rule names a project node and one or more subject
kinds. Lower priority numbers run first. A rule must have at least one condition. Every populated condition must match,
with any listed value enough to satisfy one condition.

| Condition | What the rule checks |
| --- | --- |
| Folder | A session’s working folder on the named computer, or on any computer with `*`. The matcher recognizes both names of a linked home directory. |
| Repository | A session’s repository root or saved Git remote, or a to-do’s repository. SSH and HTTPS forms of the same remote match. A failed lookup keeps the last saved remote. A confirmed missing origin clears it. |
| Keywords | Whole words or phrases in the item’s title or summary, ignoring case. |
| Source channel | An Inbox source or the item’s stored external reference, such as a repository, pull request, chat, mail sender, or subscription. |

An owner or imported lock wins. Otherwise the first enabled rule that matches and targets an active project files the
item. The manager records the rule and matched conditions. When a rule no longer matches, its automatic filing clears.
Items without enough saved attributes keep their current filing until the attributes are available.

The manager sorts when sessions publish, to-dos change, or Inbox items are saved or triaged. Rule edits and project
status changes rescan unlocked roots in batches. From Unsorted, choose **Re-sort everything** to preview how many
roots were checked and what the rules would move. Applying the moves rechecks the rules and lock state before saving
each filing and its event. A moved session carries its subtree.

The owner-only `POST /api/v1/projects/sort-all` takes `{"dry_run":true}` for a preview or `{"dry_run":false}` to
apply the current rules. The response has `scanned`, `moved`, and `moves`. Each move identifies the subject,
its previous and destination Projects, and the rule or reason. An empty Project ID represents Unsorted. On the hub, `personad projects sort-all --dry-run` prints the preview as
JSON. Omit `--dry-run` to apply the rules.
Previewing individual rules and inspecting rule conflicts remain available on the Rules page.

### Model sorting

When no rule matches, Persona can ask the model used for triage to find a project for an item. The model sees each
active project's name, aliases, description, and scope, plus up to eight recent examples from the owner's filing
history. Sessions contribute their title, the first 300 characters of the first user prompt when available, working
folder, repository, branch, and latest summary. To-dos contribute their title and notes. Inbox items contribute their
source, sender, title, summary, and preview. A locked choice or hold-out takes precedence. An item that already belongs
to a project through its parent or linked to-do keeps that membership.

By default, a score of 0.78 or higher files the item automatically. A score from 0.45 up to 0.78 shows a suggestion
in Unsorted with its reason. A suggestion keeps an unfiled session in its current place. If a suggestion replaces an
automatic filing, Persona clears the old attachment. Lower scores, unavailable models, and invalid responses leave the
item unassigned. Paused, archived, and merged projects are excluded.

In Unsorted, **Confirm** files the item and locks the choice. **Dismiss suggestion** in the row's Move to menu leaves
the item in Unsorted. The dismissed suggestion stays gone while the sorter inputs are unchanged. Choose **No project**
to keep the item outside Projects with an owner lock.

Sorting runs in the background alongside the rule triggers. Each request includes up to 20 Inbox items and shares
one project list. The sorter skips unchanged evidence and makes at most two calls for each item per revision of the
rules and project catalog. The default budget is 60 requests in a rolling hour per manager. Session Routing settings
can change both thresholds and the hourly budget. Set the budget to 0 to turn off model sorting. The sorter uses the
configured triage pool or the standard Agent triage model.

The owner's Unsorted response exposes a model suggestion as an assignment with `state: "suggested"`, `source: "model"`,
and `suggestion_actions: true`. The owner can send a POST to
`/api/v1/projects/suggestions/{subject_kind}/{subject_id}/confirm` or
`/api/v1/projects/suggestions/{subject_kind}/{subject_id}/dismiss`. Both return the resulting assignment. Send the
displayed `project_id` and `updated_at` to detect a suggestion that changed before the action reached the manager.

## Session Routing settings

Session Routing settings list projects and their manager states from the project tree. Each row links to its project
page. The web settings page saves the routing preferences without submitting projects or rules. Clients replacing projects
or rules through `PUT /api/v1/assistant/routing` send both `project_tree_revision` and `ruleset_revision` from the
latest routing config. A missing or stale revision returns HTTP 409. A project removed by an accepted replacement
is archived.

Inbox handoffs, internal cards, reports, to-do supervision signals, and reply reminders share the same recipient
resolver. The nearest active project's leader receives the delivery. Held-out work goes to the General Master for
Unsorted, or Main if none is configured. Retained standalone routes and migrated folder rules can supply a leader
for sessions without a project assignment. Existing explicit replays, owner-decision escalations, and task receipts
keep their recorded recipients. Owner-only cards stay on the owner's approval surfaces.

## Compatibility and upgrade

The [Project API](../protocol/protocol.md#project-api) keeps its existing Project IDs, routes, and response fields.
Projects, filings, effective memberships, and rule targets include a `node_key` when one applies. Existing clients
can still send `project_id` when filing or editing a rule. Member pages show recorded direct decisions. Unsorted pages return roots with their `children` and mark collapsed
history with `older`. Session tree projections include inherited membership.

### Initial import

On upgrade, the manager registers Main, imports project definitions parent-first, and copies session, to-do, and Inbox
filings. When a project’s saved parent exceeds the depth limit, the project remains under Main and its original
parent is shown as `pending_parent_id`. If a session subtree cannot fit or its old ID cannot be used as a tree node,
its saved filing and lock stay visible with `pending_move`. The sorter respects those locks. Startup compares a saved decision with the current attachment. An owner lock
wins over an import lock, either lock wins over an automatic filing, and a later decision wins between locks with
the same precedence. The winning decision stays visible with `pending_move` when the edge still cannot move.
The repair saves its completion marker with the filing changes. After that repair, a separate startup backfill
adds missing nodes from saved history and the fleet. It reruns sorting for the registered roots and saves its
completion marker after the sort succeeds.

The studio reads the legacy routing settings before activating the new routing configuration. It imports explicit
legacy routing projects and projects previously derived from folder rules and their leads. It preserves project IDs
and rule targets when projects shared a lead. One project keeps the lead and the others use their own managers.
When a lead-bound project previously opened a separate runtime, the repair uses the lead for new delivery and
records the previous runtime’s address in the tree’s history. The previous conversation keeps its transcript.
Folder order and computer, default pool, escalation targets, and report recipients carry forward. The legacy
settings remain readable for compatibility.

Project-specific metadata lives in a one-to-one table keyed by the tree node. This keeps project fields and compatibility
revisions out of ordinary session rows while committing topology and metadata together. Session-tree data supplies the
parent relationship, runtime lifecycle, and policy. Project IDs remain stable as compatibility identifiers.
