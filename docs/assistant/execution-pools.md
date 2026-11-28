# Execution pools

An **execution pool** bundles member computers, one or more ordered `ExecutionSpec` candidates (`runtime`, `channel`,
`model`, `effort`, optional `launcher` alias, `speed`, and `permission_mode`), and an optional concurrency cap behind
one stable pool ID. It builds directly on [Execution spec](execution-spec.md) (`proto.ExecutionSpec`, managed
channels, and `execDecl.judge`).

Server code: `server/internal/proto/execpool.go` (contract), `server/internal/assistant/execution_pools.go` (storage,
ledger, and lazy legacy auto-migration), `execution_pools_resolve.go` (cross-machine resolver, sticky affinity, and
`task_plan` hook), `execution_pools_routes.go` (HTTP routes).

## Kinds and membership

- `kind: "node"` (default): stateful execution pool running Agent sessions on computers.
  - `member_mode: "auto_matching"` (default when `machines` is empty): dynamically includes every known computer that
    can run at least one non-blocked candidate of the pool.
  - `member_mode: "explicit"`: restricts scheduling to `machines` in declared order.
- `kind: "api"`: stateless direct-API inference pool without machine session affinity.

## Lazy legacy auto-migration

Existing Persona installations adopt execution pools automatically without destructive database migrations or seed
rows (preserving the empty-table invariant for `db.CopyTables`):

- **Active `model_profiles` tiers** are lazily synthesized on read as `kind: "node"`, `member_mode: "auto_matching"`,
  `source: "legacy_tier"` pools (`legacy_ref: "tier:<name>"`), keeping their candidates, aliases, and descriptions.
- **Configured direct-API `model_config.*` purposes** (`kb`, `inbox.triage`, `agent.delegate`, `translate`) are lazily
  synthesized as `kind: "api"`, `source: "legacy_purpose"` pools (`legacy_ref: "purpose:<id>"`).
- **Materialize-on-Write**: saving a pool with `PUT /api/v1/execution/pools/{id}` stores it in `execution.pools` with
  `materialized: true` while preserving `legacy_ref` and never mutating `model_profiles` or `model_config.*`. Older
  clients reading or editing legacy model profiles and purposes continue working unchanged. Deleting a materialized
  pool that had a `legacy_ref` cleanly reverts to the live synthesized legacy view.
- **Undoable ledger**: every save, delete, or rollback records a rollback point (up to 10) in `execution.pools.ledger`
  and never stops running sessions.

## Resolution and sticky affinity

`POST /api/v1/execution/pools/resolve` evaluates `(machine, candidate)` pairs across eligible machines using
`execDecl.resolve` and `candidateHeadroomAt`, ranking viable (non-blocked) options deterministically:

1. Online computers ahead of offline ones.
2. Healthy or unknown quota headroom ahead of known exhausted (`H <= 0`) candidates.
3. `sticky_machine` hit when online, allowed, non-blocked, and not quota-exhausted (for retries and continuations).
4. Combination verdict quality (`allowed` before `notice`, native before bridged).
5. Declared candidate order, then higher known headroom, then machine ID.

`PlanTask.Pool` (`task_plan`) and `agent_start.pool` optionally name a pool ID or alias. When set, Persona resolves
the target computer and launch defaults from the pool (using an explicit `machine` or the previous todo's machine via
`continues` as `sticky_machine` when given, while explicit `launcher`, `model`, `effort`, `speed`, and `permission` on
the task still win). Pools with `max_concurrent_tasks > 0` also enforce their concurrency cap through the admission gate
(`withPoolLimit`), queueing saturated plan tasks until a slot frees up. Tasks that omit `pool` behave unchanged.

## Default pool slots

Three top-level slots simplify day-to-day selection (`GET /api/v1/execution/pools` -> `default_slots`, updated via
`PUT /api/v1/execution/pools/slots`):

- `chat` (node pool) — dual-syncs legacy `model_config.assistant`.
- `background` (API or node pool) — when set to an API pool, dual-syncs legacy `model_config.kb`, `inbox.triage`,
  `agent.delegate`, and `translate`.
- `agent` (node pool) — dual-syncs legacy `model_config.agent.new`.

## Network device topology and extensions

- **Device Topology (`GET / PUT /api/v1/execution/topology`)** models pure infrastructure: network zones/groups
  (`zones`, e.g., `corp-lan`, `personal-mac`) and their member physical machines (which each expose machine-local L1
  runtimes and native logins).
- **Per-machine directory resolution & `POST /api/v1/sessions` routing**:
  - `POST /api/v1/execution/pools/resolve` accepts optional `allowed_machines` and `machine_dirs` (`map[machine]dir`)
    so callers and workspace extensions can resolve the selected machine's local working directory (`resolved_cwd`)
    without Core storing project or board concepts.
  - `POST /api/v1/sessions` natively accepts `pool` (allowing `machine_id` to be omitted), `allowed_machines`,
    `machine_dirs`, `sticky_machine`, and optional initial `links[]`. Core resolves the target machine, launcher,
    model, effort, speed, permission mode, and `cwd` before launching on the node, and attaches any initial peer links
    once started.
- **Peer Entity Graph (`GET/PUT/DELETE /api/v1/entities/resources` and `/api/v1/entities/links`)**:
  - Live `session:<machine>/<session>` nodes, peer `resource:<id>` nodes (`pr`, `issue`, `doc`, `branch`, `commit`,
    `link`, `note`), and extension-owned `ext:<namespace>/<id>` nodes are equal-class peers linked freely via typed
    edges (`parent`, `produced`, `references`, `fixes`, `continues`, `relates`) with cycle protection on `parent`.
  - Feature flags `execution_pools` and `entity_links` announce both capabilities, and extension tokens with
    `assistant.start_defaults` / `machines.read` / `agents.read` / `agents.control` scopes can read pools, resolve
    targets, and manage peer links.
- On managed gateway channels, per-model `edges` restrict which runtimes may execute a given model even when a pool
  route leaves `runtime` empty for late per-machine selection.

## Routes

| Route | Purpose |
| --- | --- |
| `GET /api/v1/execution/pools` | All effective pools (materialized and lazily synthesized) with readiness, active tasks, slots, default slots, and rollback points |
| `GET /api/v1/execution/pools/{id}` | One pool by ID or alias |
| `PUT /api/v1/execution/pools/slots` | Update default pool slots (`chat`, `background`, `agent`; full role) and dual-sync legacy `model_config.*` |
| `PUT /api/v1/execution/pools/{id}` | Create, update, or materialize a pool (full role, optional `revision` check returning 409 on conflict) |
| `DELETE /api/v1/execution/pools/{id}?revision=` | Delete a materialized pool (full role, 409 on stale revision) |
| `POST /api/v1/execution/pools/rollback` | Restore a rollback point (`{revision?}`, newest if omitted; full role) |
| `POST /api/v1/execution/pools/resolve` | Resolve a pool request (`pool`, `project?`, `sticky_machine?`, `allowed_machines?`, `machine_dirs?`, `spec_override?`) with `resolved_cwd` and diagnostics |
| `GET /api/v1/execution/topology` | Read network topology zones and legacy project routes |
| `PUT /api/v1/execution/topology` | Update network topology zones (full role, 409 on stale revision) |
| `GET /api/v1/entities/resources` | List peer resource entities (`?kind=`, `?uri=`, `?q=`) |
| `PUT / DELETE /api/v1/entities/resources/{id}` | Upsert or delete a peer resource entity (deleting removes dangling links) |
| `GET /api/v1/entities/links` | Query peer entity links (`?node=`, `?from=`, `?to=`, `?relation=`) with referenced resources inline |
| `PUT / DELETE /api/v1/entities/links/{id}` | Create, update, or delete a typed link between any two peer entities (`parent` enforces acyclicity) |
