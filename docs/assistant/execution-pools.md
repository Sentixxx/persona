# Execution pools

An **execution pool** bundles member computers, one or more ordered `ExecutionSpec` candidates (`runtime`, `channel`,
`model`, `effort`, optional `launcher` alias, `speed`, and `permission_mode`), and an optional concurrency cap behind
one stable pool ID. It builds directly on [Execution spec](execution-spec.md) (`proto.ExecutionSpec`, managed
channels, and `execDecl.judge`).

Server code: `server/internal/proto/execpool.go` (contract), `server/internal/assistant/execution_pools.go` (storage,
and ledger), `execution_pools_resolve.go` (cross-machine resolver, sticky affinity, and
`task_plan` hook), `execution_pools_routes.go` (HTTP routes).

## Kinds and membership

- `kind: "node"` (default): stateful execution pool running Agent sessions on computers.
  - `member_mode: "auto_matching"` (default when `machines` is empty): dynamically includes every known computer that
    can run at least one non-blocked candidate of the pool.
  - `member_mode: "explicit"`: restricts scheduling to `machines` in declared order.
- `kind: "api"`: stateless direct-API inference pool without machine session affinity.

## Saved pools only

Pools are only the ones the owner saves in `execution.pools` (#18707). None is derived from `model_profiles` tiers,
`model_config.*` purposes or default slots. Choosing a pool for an assistant purpose stores a reference to it (see
"Assistant purposes"); it never copies one of the pool's options into model settings, so model configuration stays the
simple default and the fallback, and pools are an opt-in layer on top of it.

- A pool an older hub saved from a generated one keeps its `legacy_ref` as provenance; a client cannot set it.
- A generated pool nobody saved, and the `execution.pools.slots` record, are no longer read. The `model_config.*`
  records an older hub's slots wrote stay as ordinary model settings.
- A start or plan that names a pool ID or alias no saved pool has fails with "no such pool".
- **Undoable ledger**: every save, delete, or rollback records a rollback point (up to 10) in `execution.pools.ledger`
  and never stops running sessions.

## Assistant purposes

Everything the assistant runs can come from a pool. The reference is resolved at every start, so the pool's other
options, its computers, concurrency and quota checks stay in effect.

| Slot | Stored as | Pool kind |
| --- | --- | --- |
| Main chat | `pool` on the `assistant.main` model record | node |
| Default Agent | `pool` on the `agent.new` model record | node |
| Background supervision | `pool` on the `assistant.supervise` model record | node |
| Sorting and light calls | session routing's `triage_pool_id` | api |

- `PATCH /api/v1/model-config/purposes/{id}` takes `"pool": "<id>"` (or `null`) for the three node purposes only and
  refuses an API pool. A model edit keeps the pool; the purpose's `GET` shows it as `pool`.
- A start resolves the purpose's pool on the computer it is going to (the pool chooses what runs there, never where):
  the option's launcher, model, effort and permission mode, as plan tasks take theirs (`applyTaskPool`). A launcher
  picked for one start or message still wins. With no pool, or a pool that runs nothing there, the purpose's model
  settings run, as before pools; a fresh install has none.
- Background supervision with no pool and no model of its own follows the main chat's pool.
- Sorting and light calls (`inbox.triage` and its uses, `agent.delegate`) have one control, session routing's triage
  pool: the Assistant settings slot and Session Routing edit the same `triage_pool_id`. Its candidates are tried in
  order with the purpose health circuit; with none callable the purpose's own model runs.
- Leaders (project managers and the General Master) take a node pool in their settings, falling back to the main
  chat's pool, then the main chat model settings. The supervision settings do not apply to them. A leader starts only
  on a launcher that can host its conversation on that computer ([Projects](projects.md)).

## Pool slots

Pools Studio (`/pools`) opens a "Where pools are used" page from the top of its pool list: every place a pool can be
picked, one settings card per group. Each pool in the list shows how many places use it, and the selected pool's
header names them. The contents come from a registry (`web/src/lib/pool-slots.ts`), so the pool page never names the
parts that use pools:

- **Binding slots** hold one pool reference, with a read and a write adapter: a model-config purpose's `pool`
  (`purposePoolSlot`) or a session-routing field (`saveRoutingPool`). The five core slots above register from
  `web/src/lib/execution-pools.ts`. A slot without a write adapter is one the hub keeps no pool for: Studio shows the
  pool of the slot it follows (`inheritFrom`) and offers no picker. The Lark connector's `/agent` slot is one, since
  `lark.agent` runs on the Default Agent's pool.
- **Component panels** list many references (each project's `default_pool`, each role's `launch_settings.pool_id`).
  A panel declares a `references` reader for its folded count and the pool cards' "Used by" marks, and its component
  loads only when it is opened.

A module declares its slots in `web/src/modules/<id>/pool-slots.ts`; the module list (`web/src/modules/index.ts`)
adds each file as a source that Studio loads when it opens, so the declarations cost the first screen nothing and the
pool module imports no module. Slots of a module that is off are left out. Slots sit in groups (assistant, background
work, projects and roles, connectors); each group folds on its title and each panel on its row, and the folding is kept
per browser. Groups start open and panels folded.

## Resolution and sticky affinity

`POST /api/v1/execution/pools/resolve` evaluates `(machine, candidate)` pairs across eligible machines using
`execDecl.resolve` and `candidateHeadroomAt`, ranking viable (non-blocked) options deterministically:

1. Online computers ahead of offline ones.
2. Healthy or unknown quota headroom ahead of known exhausted (`H <= 0`) candidates.
3. `sticky_machine` hit when online, allowed, non-blocked, and not quota-exhausted (for retries and continuations).
4. Combination verdict quality (`allowed` before `notice`, native before bridged).
5. Declared candidate order. Within a candidate, known headroom ranks ahead of unknown headroom, higher values rank first, and machine ID breaks ties.

A candidate that names a `launcher` starts under that launcher and no other: the runtime and channel it leaves out
are the launcher's, and one it names must be the launcher's own. A save refuses a candidate that disagrees with its
launcher, and a launcher that no longer exists, or no longer agrees, blocks the candidate (the pool's next one is
tried). A project route that names a zone
or computers holds while nothing is there: the project then resolves to no computer, never to the rest of the pool.

`PlanTask.Pool` (`task_plan`) and `agent_start.pool` optionally name a pool ID or alias. When set, Persona resolves
the target computer and launch defaults from the pool, while explicit `launcher`, `model`, `effort`, `speed`, and
`permission` on the task still win. A `machine` the task names is where it runs: the pool chooses what runs there and
refuses a computer that is not one of its own; without one, the previous todo's machine (`continues`) is the
`sticky_machine` preference. A pool's task stays on the computer the pool chose (`machine_policy` is `fixed`): the load
and health detours choose among every computer, so a full computer queues the task instead. A candidate's
`permission_mode` becomes the mode the start asks for, the one the plan card shows; a continuation does not replace
it with its predecessor's. `agent_start` follows the same rules: the pool sees the start's directory (a project route
matches it) and the start stays on the pool's computer when its launcher fails the health check there. Pools with
`max_concurrent_tasks > 0` also enforce their concurrency cap through the admission gate (`withPoolLimit`), queueing
saturated plan tasks until a slot frees up. The launcher a pool chose is never swapped for another of the same kind
(`require_launcher`, also sent to the node): a computer without it refuses the start. The assistant's pool starts hold a
launcher the caller named the same way; `POST /api/v1/sessions` keeps its older rule for one the caller names (a missing
default-kind launcher gives way to one of the same kind there).
`POST /api/v1/sessions` with `pool` atomically resolves and reserves a slot through `execution.pool_reserve`
(gated on manager capability `execution_pool_reserve`), sharing the pool's `admission.groupClaims` counter with
assistant starts so concurrent HTTP and assistant starts cannot oversubscribe `max_concurrent_tasks`; full pools answer
`409 pool_saturated`. The hub releases the reservation via `execution.pool_release` on any early error, when the session
is linked/listed (or once an async start leaves `Starting`), and the manager automatically reclaims unreturned
reservations after their TTL (4 minutes) if the hub is lost. Older managers without `execution_pool_reserve` keep the
previous check-only `execution.pool_resolve` behaviour. Tasks that omit `pool` behave unchanged.

## Network device topology and extensions

- **Device Topology (`GET / PUT /api/v1/execution/topology`)** models pure infrastructure: network zones/groups
  (`zones`, e.g., `corp-lan`, `personal-mac`) and their member physical machines (which each expose machine-local L1
  runtimes and native logins).
- **Per-machine directory resolution & `POST /api/v1/sessions` routing**:
  - `POST /api/v1/execution/pools/resolve` accepts optional `allowed_machines` and `machine_dirs` (`map[machine]dir`)
    so callers and workspace extensions can resolve the selected machine's local working directory (`resolved_cwd`)
    without Core storing project or board concepts.
  - `POST /api/v1/sessions` natively accepts `pool` (allowing `machine_id` to be omitted), `allowed_machines`,
    `machine_dirs`, `sticky_machine`, and optional initial `parent` and `links[]`. The pool is the request's
    manager's (the one it names, an extension's own, else the default). Core resolves the target machine, launcher,
    model, effort, speed, permission mode, and `cwd` before launching on the node; `machine_id` is a hard constraint
    and `sticky_machine` a preference.
  - `parent` and `links[]` only add links, each under an id the manager mints, so a start never replaces a link.
    They take the role the graph's own writes take (a full device or an extension) and are kept together or not at
    all. The session runs either way: when they could not be kept, the answer carries `links_error` and the caller
    attaches them again through `/api/v1/entities/links`.
- **Peer Entity Graph (`GET/PUT/DELETE /api/v1/entities/resources` and `/api/v1/entities/links`)**:
  - Live `session:<machine>/<session>` nodes, peer `resource:<id>` nodes (`pr`, `issue`, `doc`, `branch`, `commit`,
    `link`, `note`), and extension-owned `ext:<namespace>/<id>` nodes are equal-class peers linked freely via typed
    edges (`parent`, `produced`, `references`, `fixes`, `continues`, `relates`) with cycle protection on `parent`.
  - Feature flags `execution_pools` and `entity_links` announce both capabilities, and extension tokens with
    `assistant.start_defaults` / `machines.read` / `agents.read` / `agents.control` scopes can read pools, resolve
    targets, and manage peer links.
  - The graph names sessions by id and carries notes about them, so its reads follow the session lists' rule
    (`docs/extensions/extensions.md`, "Never shown to extensions"): a token that is not a full device's is not shown a
    link with an end in a session hidden from it (a conversation by its own categories, another session by its
    space, one its computer does not list always), nor, in either list, a resource only such links name. Resources and links carry no owner: any token that may write the graph may replace or delete
    any of them.
- On managed gateway channels, per-model `edges` restrict which runtimes may execute a given model even when a pool
  route leaves `runtime` empty for late per-machine selection.

## Routes

| Route | Purpose |
| --- | --- |
| `GET /api/v1/execution/pools` | Saved pools with readiness, active tasks, slots, and rollback points |
| `GET /api/v1/execution/pools/{id}` | One pool by ID or alias |
| `PUT /api/v1/execution/pools/{id}` | Create or update a pool (full role, optional `revision` check returning 409 on conflict); `slots`, `rollback` and `resolve` are no pool's ID |
| `DELETE /api/v1/execution/pools/{id}?revision=` | Delete a saved pool (full role, 409 on stale revision) |
| `POST /api/v1/execution/pools/rollback` | Restore a rollback point (`{revision?}`, newest if omitted; full role) |
| `POST /api/v1/execution/pools/resolve` | Resolve a pool request (`pool`, `project?`, `sticky_machine?`, `allowed_machines?`, `machine_dirs?`, `spec_override?`) with `resolved_cwd` and diagnostics |
| `GET /api/v1/execution/topology` | Read network topology zones and legacy project routes |
| `PUT /api/v1/execution/topology` | Update network topology zones (full role, 409 on stale revision) |
| `GET /api/v1/entities/resources` | List peer resource entities (`?kind=`, `?uri=`, `?q=`) |
| `PUT / DELETE /api/v1/entities/resources/{id}` | Upsert or delete a peer resource entity (deleting removes dangling links); `status` is empty or one of `open`, `draft`, `merged`, `closed`, `done`, anything else is a 400 |
| `GET /api/v1/entities/links` | Query peer entity links (`?node=`, `?from=`, `?to=`, `?relation=`) with referenced resources inline |
| `PUT / DELETE /api/v1/entities/links/{id}` | Create, update, or delete a typed link between any two peer entities (`parent` enforces acyclicity) |
