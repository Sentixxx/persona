# Session Tree Runtime

The session tree organizes arbitrary-depth parent/child agent sessions in the assistant manager (`server/internal/assistant/session_tree.go`, `server/internal/assistant/session_tree_runtime.go`, `server/internal/assistant/session_tree_tools.go`) backed by pure domain state machines in `server/internal/sessiontree/` and contract types in `server/internal/proto/session_tree.go`. The Hub remains communication-only and carries no session-tree state or business logic.

## 1. Spawn Launch, Brief Queueing, and MCP Tools

`SessionTreeSpawnChild` enforces every `sessiontree.ValidateSpawn` gate before allocating side effects:

- **Depth ceiling**: child depth must not exceed parent `max_depth` or `sessiontree.HardMaxDepth`.
- **Concurrency budgets**: active direct children (`max_active_children`) and tree-wide active nodes (`max_tree_active`) exclude terminal and hibernated nodes; a separate per-machine live child cap (`max_live_children_per_machine`, default `6`) bounds live processes on each host.
- **Monotonic capability attenuation**: a child can tighten depth/concurrency ceilings or drop `allow_write` / `allow_outbound`, but can never widen them beyond its parent.
- **Workspace isolation**: write-enabled children must run in `isolated_worktree` with `auto_commit: false` (auto-commit is strictly rejected by `ErrAutoCommitForbidden`). Read-only children run in `shared_ro`.

Execution pool resolution (`sessiontree.ResolveEffectivePool`) picks the node's requested `default_pool` (or legacy `pool` alias) and falls back up the parent-to-root ancestor chain. When the pool is configured in `server/internal/assistant/execution_pools_resolve.go`, spawn resolves the target machine, launcher, model, effort, permission mode, and speed, rejecting saturated or blocked pools before launch.

Once validated and (when needed) allocated an engine-managed worktree via `server/internal/assistant/agent_worktree.go`, spawn launches the child agent through `DeviceSessionStart` (`session.start`), records the launched session ID on the node, and queues the child's brief in `sessionTreeRuntimeBook`. If the launched agent is still starting or blocked on a startup prompt (`Starting`, `PendingInteractions > 0`, or `StateNeedsYou`), the brief remains queued and is delivered automatically via `DeviceSessionSend` once `SessionsChanged` reports the session ready.

### Agent-Callable MCP Tools

Registered in `assistantwire.AgentToolNames` (`server/internal/assistantwire/agents.go`) and dispatched alongside `report_to_supervisor` in `server/internal/assistant/agent_control.go`:

- `tree_spawn` (`server/internal/prompts/mcp/supervisor/tree_spawn.md`): allows a session to spawn a governed child beneath itself. All `ValidateSpawn` gates, monotonic policy checks, per-machine live cap checks, isolated worktree allocation for writers, and brief queueing are enforced in code.
- `tree_report` (`server/internal/prompts/mcp/supervisor/tree_report.md`): allows a child session to report `progress`, `question`, `blocked`, or `done` with optional `evidence` to its parent. The report is delivered as a structured `proto.SessionTreeEvent` (`GET /api/v1/sessions/tree/events`, broadcast via `session_tree`, and recorded on assistant conversation feeds when applicable) — never injected as a fake user message.

## 2. Diff Summary on Completion

When an `isolated_worktree` child completes a turn cleanly (`sessionTreeTurnSettled`) or submits `tree_report(kind="done")`, the manager queries the node's read-only `git.status` RPC (`server/internal/node/git.go`, `server/internal/node/handle_git.go`) to compute files changed and `+N/-M` line stats via `sessiontree.SummarizeDiffFiles` (`server/internal/sessiontree/diff.go`).

- Never auto-commits (`auto_commit` remains `false`).
- Writes the formatted diff summary into `ArtifactSummary` and sets `Workspace.Dirty`.
- Attaches the structured `SessionTreeDiffSummary` to the parent's `tree_report` event and transitions dirty worktrees to `in_review`.

## 3. Hibernate and Resume

The runtime distinguishes logically active nodes (`state` non-terminal) from live processes (`hibernated == false`).

- **Per-machine background pass** (`RunSessionTreeHibernatePass`, `sessiontree.SelectHibernateCandidates` in `server/internal/sessiontree/hibernate.go`) reclaims children (`depth > 0`) per machine in strict priority order, capped at `max_reclaim_per_pass` (default `2`) per pass:
  1. `startup_no_output`: started children that never produced output for `>= startup_no_output_minutes` (default `30` min).
  2. `idle_timeout`: idle children inactive for `> idle_hibernate_minutes` (default `120` min).
  3. `machine_live_cap_lru`: when live children on the machine exceed `max_live_children_per_machine` (default `6`), the least recently used idle children inactive for `> lru_hibernate_idle_minutes` (default `15` min).
- **Activity re-sampling**: right before closing a candidate, `resampleSessionTreeActive` checks live status, `session.screen`, and `session.items`; any observed activity skips hibernation.
- **Two-phase protocol & restart reconciliation**: the manager persists `hibernated = true, hibernating = true` FIRST (`SessionTreePatchRuntime`), then closes the live process via `nodeproto.StopIfIdle` / `session.close` while preserving the worktree and transcript, then clears `hibernating = false`. On manager restart, `reconcileSessionTreeHibernations` in `Service.Run` (`server/internal/assistant/schedule.go`) finishes any half-done hibernations.
- **Resume**: `POST /api/v1/sessions/tree/resume` (`SessionTreeResume`) checks the per-machine live child cap and relaunches the node through `DeviceSessionStart` with `resume_session_id` set to the saved `resume_handle`, keeping its worktree and transcript intact.

## 4. Structured Turn Errors Back to the Tree

`sessionTreeTurnSettled` always inspects structured turn errors (`server/internal/transcript/turnerror.go`, `server/internal/modelretry/retry.go`) **before** marking a turn done or collecting worktree diffs so an errored turn never flashes done or `in_review`.

- **Classification** (`sessiontree.ClassifyTurnError` in `server/internal/sessiontree/errors.go`):
  - Retryable (`429`, `5xx`, `overloaded`, `TurnErrorTransient`, `modelretry.Temporary` / `UpstreamServerError`): transitions to `retrying` with bounded backoff (`15s`, `45s`, max `2` retries), then transitions to terminal `error`.
  - Non-retryable (auth `401`/`403`, quota / `TurnErrorUsageLimit`, invalid model, other client `4xx`, `modelretry.Permanent`): transitions immediately to terminal `error`.
- **Retry anchor deduplication**: each error observation computes a transcript anchor (`rev`, timestamp, error kind/code/text). Re-observing the same `RetryAnchor` is a no-op so old transcript errors never re-trigger.
- **Single parent failure event**: upon reaching terminal `error`, the manager emits at most one structured `error_final` event (`FinalFailureNotified`) to the parent suggesting another execution pool or runtime.

## 5. Handover for Long-Lived Parents

`RunSessionTreeHandoverPass` evaluates parent nodes (`sessiontree.ShouldHandover` in `server/internal/sessiontree/handover.go`):

- Triggers when context usage reaches `handover_context_pct` (default `60%`) while the parent is idle with nothing queued (`len(Queued) == 0` and no pending briefs).
- Marks `handover_pending = true` and asks the parent to write a structured handover snapshot covering **State**, **Decisions**, **Open Children**, and **Next Steps**.
- `SessionTreeCompleteHandover` (`POST /api/v1/sessions/tree/handover`) formats the snapshot within the hard `handover_budget_bytes` ceiling (default `10240` bytes / 10 KB, UTF-8 safe), optionally appends bound recovery notes via `compactRecoverySource` / `assembleCompactRecovery` (`server/internal/assistant/compact_recovery.go`) within the remaining budget, stores the artifact on the node, starts a continuation session on the same workspace and pool with the snapshot queued as its first context, and atomically links `old -> new` (`PredecessorRef` / `SuccessorRef`) via `SessionTreeContinueNode` while keeping existing children attached.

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

Persistence columns are added in `server/internal/db/migrations/manager/20261202000000_session_tree_runtime.sql` and queried in `server/internal/db/session_tree.go` with an in-memory fallback (`sessionTreeBook`) when running without PostgreSQL.
