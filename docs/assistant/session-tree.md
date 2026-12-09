# Session Tree Runtime

For people coordinating several Agents, the session tree organizes parent and child sessions in the assistant manager (`server/internal/assistant/session_tree.go`, `server/internal/assistant/session_tree_runtime.go`, `server/internal/assistant/session_tree_tools.go`) backed by pure domain state machines in `server/internal/sessiontree/` and contract types in `server/internal/proto/session_tree.go`. The Hub remains communication-only and carries no session-tree state or business logic.

## 1. Spawn Launch, Brief Queueing, and MCP Tools

`SessionTreeSpawnChild` enforces every `sessiontree.ValidateSpawn` gate before allocating side effects:

- **Depth ceiling**: child depth must not exceed parent `max_depth` or `sessiontree.HardMaxDepth`.
- **Concurrency budgets**: The manager reserves a direct child slot, a tree-wide slot, and a machine slot before dispatching a launch. Terminal nodes release their tree slots. A launched child holds its machine slot until the node confirms its process stopped, including after a completion report.
- **Monotonic capability attenuation**: a child can tighten depth/concurrency ceilings or drop `allow_write` / `allow_outbound`, but can never widen them beyond its parent.
- **Workspace isolation**: The manager starts a write-enabled child in a linked, Persona-managed checkout verified by the node, with `auto_commit: false`. The node rechecks the worktree before start, Resume, or continuation, including ordinary Resume for legacy writers. A legacy writer without a verified worktree needs a new isolated child. The supplied directory identifies the source checkout. Compatible direct Codex terminal launchers on Linux and macOS use Codex's workspace-write mode with additional writable roots disabled. Read-only children use `shared_ro` with `plan` mode, including when their pool specifies another mode.

Execution pool resolution (`sessiontree.ResolveEffectivePool`) picks the node's requested `default_pool` (or legacy `pool` alias) and falls back up the parent-to-root ancestor chain. When the pool is configured in `server/internal/assistant/execution_pools_resolve.go`, spawn resolves the target machine, launcher, model, effort, and speed, rejecting saturated or blocked pools before launch.

The manager saves the resolved launch request and startup brief before dispatch. A repeated `tree_spawn` with the same caller and arguments returns the existing launch result. The web spawn form stores the submitted draft and its idempotency key for retries after reload. The hub assigns the child session ID, and chat and sends follow the current runtime handle. If Codex replaces a waiting row with a thread, the manager updates the handle and any pending startup brief. After a missing reply or manager restart, the node reports whether the operation started, was refused, is absent, or still needs confirmation. The manager replays an absent start using the original request and operation ID. A pending receipt continues to hold capacity. Startup text stays in PostgreSQL until the node accepts it while the child is active and idle. Compatible nodes can deliver it without adding it to a runtime queue. On older nodes, ordinary Claude terminals can use the existing idle delivery method. Other startup briefs stay pending until the node supports idle delivery.

### To-do execution bindings

`tree_spawn` accepts an optional `todo_id`; the web spawn API uses the same request field. The manager creates the
node, calls the shared assistant binding writer, and mirror-writes `todo_agents` inside the node transaction.
Other dispatch and manual-link paths find the persistent node or create an observed node before binding it.
The writer lives in `server/internal/assistant/task/links/linksstore/bindings.go` and takes a transaction-bound `Host`.

Bindings use `task_links` kind `session_tree_node`, external reference `<machine>/<session>`, role `delivery`, and
source kind `binding`. The key remains the durable node key when its runtime handle changes. A node can work on
several to-dos over time, with at most one unreleased delivery at once, excluding rejected links. Releasing a binding keeps its
history in `meta_json`; an owner unlink also records a rejected tombstone. Automatic registration cannot restore
that pair. Current tree projections and graph edges omit released and rejected bindings. `Todo.Agents` reads
governed delivery links, their display/history snapshots and node information. All cache reconciliation uses the
same projection; `todo_agents` remains a written mirror with a counted, logged fallback for missing links.
Workspace removal retains its audit snapshots with `projection_removed` and omits those identities from the agent
list. A release alone keeps the historical row visible, matching the compatibility reader.
Scoped reads fetch full projections only for the requested tasks and check competing owners of their node
references across all tasks. Old annotations using the newly reserved projection fields are archived during import.
Malformed display/history degrades only display and increments a logged counter; execution identity and lifecycle
are decoded independently so owner holds, parking and completion still protect automatic wakes. An undecodable
execution binding quarantines its task from automatic sends until repaired. Healthy reads avoid per-row alias
resolution and keep the compatibility query's observed order for tied agent timestamps.
Runtime resume handles do not rewrite a saved agent identity. Project and supervisor rules keep their existing behavior.

The supervisor migration's first phase is a shadow comparison. Its pure tree resolver selects the nearest assistant
ancestor shared by every currently bound node, with no Main fallback when topology cannot establish an owner.
Hibernated ancestors remain eligible; archived ones are traversed but skipped. Unique runtime/resume aliases resolve
to durable keys; scoped and full shadow snapshots use the same complete alias evidence, including competitors
outside the sampled ancestry. Routing still returns the recorded supervisor, and registration still uses its existing parent
evidence. The [shadow inventory](../archive/assistant/todo-supervisor-shadow-inventory.md) documents every field reader/writer,
the reverse registration dependency, bounded telemetry and an explicitly enabled read-only database audit.

A binding also records the runtime projection identity and generation. Generic link edits retain that metadata,
including existing releases; explicit confirmation or rebinding restores execution. Maintenance of an older
runtime alias or workspace association cannot release or replace the current binding. Tree unlink and rebind
reconcile every affected task's committed memberships, including aliases, under the to-do writing lock before
publishing success; they do not issue a second binding write using only the durable node key. The backfill resolves
identities once with exact node keys taking precedence and never clears an existing release.

### Trust model

The trust boundary is the operating-system user, as for hooks, MCP and the node socket ([script-cli.md](../integrations/script-cli.md)). Every Agent of that user can read the others' environment, files and sockets, so the manager cannot prove which session made a call. Session-tree policies (`allow_write`, `allow_outbound`, depth and budgets) are guardrails against an Agent's mistakes, not protection against an Agent acting in bad faith. The node injects `PERSONA_TREE_SESSION_ID` when it launches a tree terminal; MCP uses the session ID it receives or finds in the pane, and the CLI uses its existing Codex thread or pane lookup with fallback to a `PERSONA_TREE_SESSION_ID` hint that resolves to a recorded tree child. A caller the manager cannot place in a tree is treated as outside any tree. The write policy selects a verified worktree and a runtime sandbox where available; Claude Code and other launchers without a compatible sandbox still start in the worktree with an advisory boundary reported in the tree UI and node log.

### Agent-Callable MCP Tools

Registered in `assistantwire.AgentToolNames` (`server/internal/assistantwire/agents.go`) and dispatched alongside `report_to_supervisor` in `server/internal/assistant/agent_control.go`:

- `tree_spawn` (`server/internal/prompts/mcp/supervisor/tree_spawn.md`) applies the launch checks of `agent_start` (tool visibility, guards, dispatch policy, task-worker refusal) and spawns a governed child beneath itself or one of its descendants. It needs no permission observation or attestation from the node. Whether a child may write is decided by the tree: a child never gets a permission its parent lacks. The manager inserts an implicit root only if absent; it may write unless the calling session reports `plan` as its permission mode, and it never allows outbound writes.
- `tree_report` (`server/internal/prompts/mcp/supervisor/tree_report.md`) records `progress`, `question`, `blocked`, and `done` with optional evidence. PostgreSQL commits the report alongside its state change. A parent can read the report and evidence through `GET /api/v1/sessions/tree/events` (paginated with `limit` and `after_id`, default 200, max 1000), including after manager restart. Assistant parents also receive the report on their conversation feed. Terminal children cannot change state through a late report.
- `tree_allow_siblings` (`server/internal/prompts/mcp/supervisor/tree_allow_siblings.md`) lets a parent replace one direct child's sibling allowlist.

## 2. Diff Summary on Completion

When an `isolated_worktree` child completes a turn cleanly (`sessionTreeTurnSettled`) or submits `tree_report(kind="done")`, the manager queries the node's read-only `git.status` RPC (`server/internal/node/git.go`, `server/internal/node/handle_git.go`) to compute files changed and `+N/-M` line stats via `sessiontree.SummarizeDiffFiles` (`server/internal/sessiontree/diff.go`). For an untracked file, the manager uses an available complete `git.diff` response to count added lines. Each new summary replaces the previous generated summary.

- Never auto-commits (`auto_commit` remains `false`).
- Writes the formatted diff summary into `ArtifactSummary` and sets `Workspace.Dirty`.
- Attaches the structured `SessionTreeDiffSummary` to the parent's `tree_report` event and transitions dirty worktrees to `in_review`.

## 3. Hibernate and Resume

The runtime distinguishes logically active nodes (`state` non-terminal) from live processes (`hibernated == false`).

- **Per-machine background pass** (`RunSessionTreeHibernatePass`, `sessiontree.SelectHibernateCandidates` in `server/internal/sessiontree/hibernate.go`) reclaims children (`depth > 0`) per machine in strict priority order, capped at `max_reclaim_per_pass` (default `2`) per pass:
  1. `startup_no_output`: started children that never produced output for `>= startup_no_output_minutes` (default `30` min).
  2. `idle_timeout`: idle children inactive for `> idle_hibernate_minutes` (default `120` min).
  3. `machine_live_cap_lru`: when live children on the machine exceed `max_live_children_per_machine` (default `6`), the least recently used idle children inactive for `> lru_hibernate_idle_minutes` (default `15` min).
- **Activity checks** use the node’s screen `status`, transcript `to_seq`, and session activity. The node records terminal input on arrival and writes events in order. A live terminal is eligible for automatic hibernation only if the host can atomically confirm that it is idle and has received no input during the quiet period. Current terminal hosts lack that operation, so Persona skips their live sessions and can still recognize a confirmed stop.
- **Stop confirmation** is recorded in two steps. The manager saves the in-progress transition, waits for the node’s confirmation and then releases the machine slot. An offline node leaves the transition pending. The new automatic transitions require node support. When an older node reconnects, the manager can reconcile legacy stop claims using a matching live or stopped session publication. An unconfirmed absence leaves capacity reserved.
- **Resume** resolves the durable node from the machine and session before checking access. A project manager must belong to an active project. Resume also checks for an unfinished stop or handover and reserves capacity under the current parent, tree and machine budgets. It uses the saved `resume_handle`, workspace and transcript. On compatible nodes, the reservation includes the resume request and operation ID, so the manager can recover if it stopped before dispatch. Older nodes can resume a confirmed stopped child through the supported start path. A definitive refusal returns the child to its hibernated state. If an ordinary Resume starts a child outside the tree, its next session publication triggers node verification and restores its live machine count.

## 4. Structured Turn Errors Back to the Tree

`sessionTreeTurnSettled` always inspects structured turn errors (`server/internal/transcript/turnerror.go`, `server/internal/modelretry/retry.go`) **before** marking a turn done or collecting worktree diffs so an errored turn never flashes done or `in_review`.

- **Classification** (`sessiontree.ClassifyTurnError` in `server/internal/sessiontree/errors.go`):
  - Retryable (`429`, `5xx`, `overloaded`, `TurnErrorTransient`, `modelretry.Temporary` / `UpstreamServerError`): transitions to `retrying` with bounded backoff (`15s`, `45s`, max `2` retries), then transitions to terminal `error`.
  - Non-retryable (auth `401`/`403`, quota / `TurnErrorUsageLimit`, invalid model, other client `4xx`, `modelretry.Permanent`): transitions immediately to terminal `error`.
- **Retry anchor deduplication**: each error observation computes a transcript anchor (`rev`, timestamp, error kind/code/text). Re-observing the same `RetryAnchor` is a no-op so old transcript errors never re-trigger.
- A due retry claims the observed row version and clears its due time before sending. Checks and delivery use the machine running the session, which can differ from the machine in a project manager's tree address. The manager serializes retries, startup briefs and handover prompts with cancellation and completion reports. These automatic messages require a live, idle session. Before sending to a terminal, the node checks the live composer and refuses delivery if competing input is pending or recent. A busy Codex App thread cannot queue these prompts. A temporary `agent_busy` refusal reschedules the same retry. Other node refusals end the retry and record a single durable `error_final` event for the parent.

## 5. Handover for Long-Lived Parents

`RunSessionTreeHandoverPass` evaluates parent nodes (`sessiontree.ShouldHandover` in `server/internal/sessiontree/handover.go`):

- Triggers when context usage reaches `handover_context_pct` (default `60%`) while the parent is idle with nothing queued (`len(Queued) == 0` and no pending briefs).
- Requests a snapshot covering **State**, **Decisions**, **Open Children**, and **Next Steps**. Automatic completion requires the reply to identify the current snapshot request. The prompt uses a stable message ID across retries.
- `SessionTreeCompleteHandover` saves the snapshot and reserves the predecessor for handover. The snapshot and any recovery notes fit within `handover_budget_bytes` (default `10240`). A handover waits for the predecessor's launch receipt to settle. After the node confirms the predecessor has stopped and saves a Resume fence, the manager reserves and starts the continuation. Reparenting an endpoint or its ancestors waits for handover to settle. The receipt verifies both endpoints' lineage before moving existing children in one transaction. A repeated handover returns the same pending or confirmed continuation. If the node refuses the continuation, the predecessor keeps its children and can resume or attempt handover again.
- After an upgrade, a pending handover can already have a completed predecessor and children linked to its continuation. The manager keeps those links and recovers the reserved or dispatched launch. The launch receipt queues the saved snapshot for delivery to the continuation.

## Registering existing sessions

The manager records sessions as they publish and backfills saved runtime, conversation, to-do worker, and archive
history at startup. Registration records topology. It sends no runtime commands, changes no owner filing locks,
and reserves no launch or hibernation capacity. It does not file existing sessions into Projects; the owner runs
`sort-all` (preview first with `dry_run`) to apply the ruleset to them. Observed sessions stay outside automatic tree runtime management.

A saved tree parent wins, including an explicit tree spawn or filing. For a missing node or a session still in its
automatic Unsorted placement, the manager looks for the direct herdr parent, the published subagent parent or thread
parent, the fleet's recorded A2A, dispatch, or task-spawn link, a recorded asking parent, the runtime's folded or root parent, and the recorded
to-do supervisor, in that order. It uses the first resolvable relation. A session without one is a standalone root
in Unsorted, attached only to the hidden Main node. The manager leaves that placement available for a later explicit
relation. Observed paths can reach the hard tree depth limit even when execution policy allows fewer levels.

## Project membership and workspace labels

The main Assistant conversation is the hidden root of the [project tree](projects.md). Session views list its
children alongside ordinary session roots and omit Main from breadcrumbs. Parent references and depth describe
the full tree. Projects and sub-projects
are nodes with kind `project`. Their manager processes start on demand through the same launch reservation and
receipt path as other tree sessions. A dormant project reserves no runtime capacity. Opening it or routing work to it
starts or resumes its manager. The idle pass reclaims that process while leaving the node and its children in place.

Filing a session changes its parent edge. The entire subtree keeps the tighter policy ceilings, and its root and depth
are updated together. Reparenting across a project boundary commits the direct filing and tree move together.
Unsorted lives directly below Main. A locked hold-out at that position stops Project inheritance.
To-dos and Inbox items use attachments to nodes. The nearest project node above the session or attachment determines
effective membership.

For full-access clients, the session-tree response includes `project_id`, `project_name`, and `project_node_key` for
sessions with an effective Project. `place_label` is the workspace, repository folder, or directory label.
Both the Project and place names can be searched.

## Configuration and HTTP Endpoints

All thresholds are configurable via `Settings.SessionTreeRuntime` (`server/internal/assistant/session_tree_settings.go`, patterned after `server/internal/assistant/idle_compact_settings.go`) and exposed on `GET/PUT /api/v1/sessions/tree/settings`:

| Setting | Default | Purpose |
| --- | --- | --- |
| `startup_no_output_minutes` | `30` | Priority (a) hibernation threshold for silent children |
| `idle_hibernate_minutes` | `120` | Priority (b) idle hibernation threshold |
| `lru_hibernate_idle_minutes` | `15` | Priority (c) LRU idle floor above machine live cap |
| `max_live_children_per_machine` | `6` | Separate per-machine live child process cap |
| `max_reclaim_per_pass` | `2` | Maximum children reclaimed per machine per pass |
| `max_retries` | `2` | Maximum bounded retries for retryable turn errors |
| `retry_backoff_seconds` | `[15, 45]` | Per-attempt retry backoff schedule in seconds |
| `handover_context_pct` | `60` | Context percentage threshold for idle parent handover |
| `handover_budget_bytes` | `10240` | Hard UTF-8 byte ceiling (10 KB) for handover startup snapshot |

The hub forwards resume, handover, events and settings to the owning manager. When an extension calls these routes, event and settings reads require `agents.read`. Resume, handover and settings writes require `agents.control`. The manager stores launch receipts, startup briefs and parent events in PostgreSQL. Services running without PostgreSQL use the in-memory session tree store.

## Reference model

For people coordinating Agents and the Agents doing that work, a session tree behaves like a folder. Each session
can read and message its descendants. Use `tree_spawn` to start a child beneath the current session or one of its
descendants, subject to the usual workspace and capacity rules. Use `tree_report` to send progress, questions, and
results to the direct parent. Other references to ancestors are restricted.

These rules are guardrails against accidental cross-session access. Agents running as the same operating-system
user share the same trust boundary. Spawned and resumed tree children receive `PERSONA_TREE_SESSION_ID` in their
launch environment; MCP and CLI (`personad tool`) forward that tree session ID as a fallback when no pane or Codex
thread resolves. Calls with no resolved session ID keep their existing out-of-tree behavior.

In the [project tree](projects.md), a project node is a parent whose live manager session resolves to the durable
project node. A project manager can read, message, spawn beneath, and allow-list its descendants (workers, filed
sessions, and sub-projects), while sibling projects and sessions outside its subtree stay hidden unless shared or
quoted with `@`. Direct children of a project report up to its project manager; grandchildren report to their direct
parent. The main Assistant conversation is the project tree's root: it can reference every project, descendant, and
unfiled session, while sessions below Main still treat Main as a restricted ancestor and report via `tree_report`.

Sibling sessions are hidden from agent listings until the parent shares them. A parent can replace a direct child's
sibling allowlist with `tree_allow_siblings`. The user can make the same change through
`PUT /api/v1/sessions/tree/references`. Supply the child as `machine_id` and `session_id`, and the `siblings` array
as pairs of `machine_id` and `session_id`. An empty array clears the list. An allowed sibling can be read or messaged.
The manager checks the current parent links on each reference. A session can only receive sibling permissions that
every ancestor already has, and only its direct parent or the user can change its list. Moving a session to a new
parent (including filing across projects) clears its prior sibling shares in both directions. Handover continuation
carries the predecessor's sibling allowlist (updating siblings' references to it) and durable user `@` read grants
forward to the successor in the same transaction, including grants saved under a merged computer ID or the old
runtime handle. Merging two entries for the same computer preserves the
session's tree membership and applies the same permissions through either computer ID. New children launched on
that computer use its current machine ID.

When the user picks a conversation with `@` in the message composer (including project messages), Persona records the reference in Postgres
for first prompts in both Agents and Assistant and for later messages. Each grant applies to that receiving session and
allows transcript reads of an otherwise hidden sibling, cousin, or unrelated session. Ancestor transcripts remain
restricted even when quoted. For a quote on
another computer, use the machine and session IDs from the quote with `a2a_read`, or use `machine_id/session_id` as
the ID in `conversation_read`. Persona verifies the author on the message's route, so a quote inside an agent's
tool call or a relayed message carries no grant. A start queued while a computer is offline keeps the admission
decision from the original request. Indirect inputs such as share-sheet starts and older queued starts without
an admission decision replay without creating grants. If an exact ID or alias is denied, the lookup ends there.

A task review checks the reviewer's access to the worker and to any session that would receive an escalation.
Every supervised question requires permission to message the source session. This applies to standalone
`ask_user` questions, native question cards, and terminal questions a supervisor can answer. A transcript grant
from `@` only grants read access. A task transfer requires message access to the sources of the questions that
would move with it. The manager checks access when routing or restoring a question, advancing it to another
supervisor, and delivering a relay or digest. If a reviewer loses message access while a question is pending,
the manager closes it unanswered, including after delivery or while the reviewer is offline. If access changes
after an unsent digest was rendered, the next attempt rebuilds it from the questions the recipient can still answer.

Reviewers outside a session tree keep ordinary question routing.

A `tree_report` updates
the child's state and summary only while its original recipient is still the direct parent. The same condition
applies when delivering a queued report, including when the linked task has a separate supervisor and when the
project manager has to start before receiving it. For older queued project reports, Persona recovers the original
child and parent from the stored tree event. Reports without a recoverable source are retired. System failure alerts
keep their existing route and delivery identity. Queued launcher
switches and conversation messages check the requester's access again before running. Revoking access ends those
queued requests. Older launcher switches with no record of who requested them are retired if they have yet to start.
