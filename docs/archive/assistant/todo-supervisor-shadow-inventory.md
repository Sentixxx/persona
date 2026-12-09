# To-do supervisor shadow inventory

Audience: maintainers measuring decision PR 2 before changing supervision routing. This is the 3b-1 audit of
`ed293eabdd`, with a shadow observer added afterwards. It does not authorize the read switch, remove assignments,
change registration, or unify project/direction fields. Source locations below refer to that audited commit.

## Derivation and measurement

The pure `supervision.TreeSupervisor` receives immutable bound-node and tree values. It chooses the nearest assistant
strictly above every current delivery node: the nearest common eligible assistant ancestor. Two projects under Main
therefore choose Main; disjoint roots return none. One missing/cyclic path returns none instead of selecting from a
partial subset. Hibernated ancestors remain eligible (identity survives suspension); archived ancestors are skipped
while walking upwards. A bound assistant never supervises itself. Input order and duplicate bindings do not change
the choice. Missing bindings return none, without inventing a Main fallback.

The adapter resolves exact durable keys before unique resume handles, including runtime-machine changes. An
ambiguous alias returns none. Persistent keys, not moving runtime handles, are the resulting identity. Assistant
eligibility comes from configured Main, recorded leader identities/assistant roles, reserved project-session nodes,
node runtime assistant markers, and confirmed binding provenance for a task leader (`source=leader`). A stored
supervisor never establishes a node's role or parent. Archived state is independent of assistant identity.

Production reads return exactly their original supervisor string. Admission performs only an atomic queue load and
a nonblocking send to a pre-started worker; it never invokes the host, clock, mutex, lazy initialization or context
callbacks. Inactive/stopped observers and full queues drop and count. Scheduling and each complete job contain
panics, including storage and logging, without calling host code while recovering. The queue has 128 slots and one
worker, with a 250 ms read timeout. Repeated reads of one task coalesce for five seconds;
overflow, coalescing and log suppression are visible in `supervisionshadow.Metrics()`. Counters count sampled
comparisons, disagreements by recorded class, errors and suppressed diagnostics. Logs contain the task, stored and
legacy effective supervisor, tree supervisor, recorded class and derivation status. A task is logged at most once
per Service/process; global output is limited to one new task per second and 10,000 task identities. Separate Service
identities do not share deduplication. Neither database delay nor a failed/unknown comparison blocks a route.
`Observer.Stop` closes admission and cancels work; `Observer.Done` joins its worker. Independently created observers
must be stopped by their owner. The process observer exposes `supervisionshadow.Stop` for shutdown. Storage callbacks
must honor cancellation (a host method with no context cannot be forcibly interrupted by Go). Shutdown never closes
the queue, so concurrent admission cannot panic on a closed channel.

Runtime classes describe the existing `supervisor_source`: `plan` is `a_dispatch_default`, `explicit` is
`b_explicit_override`, and blank/unknown is `c_other`. The raw source is included in the audit. These are recorded
provenance, not proof of the historical user's intent: Main rotation, timed side-review handover and orphan-worker
rehoming can preserve a prior source. In particular a transferred row can still say `plan`. The writer inventory
below records those semantics independently. This shadow step deliberately does not relabel their data.

## Read-only database report

`supervisionshadow.Report` reads a repeatable-read, read-only snapshot and lists every open to-do, including unbound,
unsupervised and legacy failed-start rows. Scoped snapshots filter task headers but retain the same complete node,
current/historical binding-alias and assistant-identity universe as the full audit. This lets imported runtime parents
resolve to durable nodes and detects alias competitors outside the sampled ancestry. It intentionally reads global
alias evidence rather than applying an unsafe ancestor-only optimization. These reads run only in the isolated
bounded worker or explicit audit; they have no tree-list page cap and never migrate, backfill, register, activate or
update anything. Output includes stored/source, legacy effective
(Main fallback), tree identity/routing spelling, recorded class, derivation status and alias-aware disagreement.
Explicitly moved tasks still show their tree default for comparison; it never replaces their override.

Run against an already migrated copy, from the server directory:

```sh
PERSONA_SUPERVISOR_SHADOW_REPORT=1 \
PERSONA_SUPERVISOR_SHADOW_DATABASE_URL='<copy database connection>' \
go test ./internal/assistant/task/supervision/supervisionshadow \
  -run '^TestReadOnlySupervisorReport$' -count=1 -v
```

The helper uses `db.Attach`, not `db.Open`, and a separate variable from the writable test-fixture database.
`TestSupervisorShadowDatabaseReportIsReadOnly` exercises a connection forced read-only, default/override/unbound/
closed/failed-start rows, malformed optional display metadata, scoped/global inputs and unchanged persisted state.

## Direct ledger writers

Classes: **a** dispatch/initial default the later tree read would replace; **b** explicit transfer/override that must
remain; **c** normalization, persistence, temporary projection or compatibility repair. Mixed writers are identified
below; no assignment or existing supervisor source was changed in this step.

| Class | Source | Function | Meaning |
|---|---|---|---|
| a | `server/internal/assistant/agent_control.go:466` | `adoptAgentFor` | Adopt/start default; retains the existing assigned-task checks. |
| b | `server/internal/assistant/agent_route.go:218` | `transferTaskLocked` | Explicit Move to/agent transfer; writes source explicit. |
| a | `server/internal/assistant/agent_tasks.go:98` | `ensureSupervisor` | Initialize missing supervision from the existing dispatcher/Main policy. |
| c | `server/internal/assistant/leader_start.go:255` | `supervisorTask` | Normalize a copied ledger for pure ownership predicates; no persistence. |
| b | `server/internal/assistant/main_handover.go:229` | `handOverTask` | Owner-selected Main rotation; preserves the old source. |
| a | `server/internal/assistant/outbound_commitments.go:403` | `attachOutboundTodo` | Initialize an empty outbound commitment supervisor from origin/Main. |
| a | `server/internal/assistant/outbound_commitments.go:405` | `attachOutboundTodo` | Initialize an empty outbound commitment supervisor from origin/Main. |
| b | `server/internal/assistant/side_handover.go:232` | `handOverSideTask` | Archived/gone side handover; writes source explicit. |
| c | `server/internal/assistant/side_handover.go:311` | `handOverReview` | Timed side-review handover; compatibility policy, source preserved. |
| a | `server/internal/assistant/supervise.go:520` | `superviseTodo` | Shared ledger writer; source is supplied by its callers (listed below). |
| a | `server/internal/assistant/supervise_leader.go:174` | `backfillPlanSupervisors` | Legacy planning-lead backfill with source plan. |
| c / a | `server/internal/assistant/supervise_review.go:587` | `toolTaskReview` | Mixed: repair former Main (c), initialize a missing origin supervisor (a). |
| c / a | `server/internal/assistant/supervise_review.go:589` | `toolTaskReview` | Mixed: repair former Main (c), initialize a missing origin supervisor (a). |
| a | `server/internal/assistant/task_brief_scope.go:315` | `rescopeWithEvent` | Initialize only an empty supervisor during rescope; never replace a transfer. |
| c | `server/internal/assistant/task_leader.go:1123` | `rehomeWorker` | Orphan task-leader worker repair; source preserved. |
| a | `server/internal/assistant/tasks_start.go:635` | `supervisePlanTask` | Dispatch/retry default; existing explicit-transfer preservation remains. |
| a | `server/internal/assistant/tasks_start.go:642` | `supervisePlanTask` | Dispatch/retry default; existing explicit-transfer preservation remains. |
| b | `server/internal/assistant/todo_reorganize.go:158` | `reorganizeTodos` | Explicit batch transfer; writes source explicit. |
| a | `server/internal/assistant/agent_tasks.go:134` | `superviseOpenTodoOf` | Temporary default when constructing a supervised in-memory view (a). |
| c | `server/internal/assistant/supervise.go:380` | `supervisionFromRow` | Restore the committed ledger row (c). |
| c | `server/internal/assistant/supervise.go:494` | `row` | Serialize the existing ledger into TodoSupervisionRow (c). |
| c | `server/internal/assistant/todo_outcome.go:844` | `todoForPlanContext` | Temporary planned-context projection (c). |

The shared `updateSupervision`/guarded variants persist those callbacks through `Supervision.row` and the store's
`PutTodoSupervision`/CAS paths. Whole-ledger cloning/restoration preserves the field; it introduces no new choice.
The following callers also supply a supervisor to a shared writer (all unchanged):

| Class | Source | Call |
|---|---|---|
| a (shared default; caller source retained) | `server/internal/assistant/supervise_signals.go:1568` | `if err := s.superviseTodo(ctx, t.ID, main, nil, 0); err != nil {` |
| a (shared default; caller source retained) | `server/internal/assistant/todo_plan.go:259` | `if err := s.superviseTodo(ctx, t.ID, t.Origin, nil, 0); err != nil {` |
| a (shared default; caller source retained) | `server/internal/assistant/quiet.go:365` | `if err := s.superviseTodo(ctx, todo.ID, supervisor, nil, 0, source); err != nil {` |
| a (shared default; caller source retained) | `server/internal/assistant/done.go:1522` | `if err := s.superviseTodo(ctx, t.ID, main, nil, 0); err != nil {` |
| a (shared default; caller source retained) | `server/internal/assistant/lark_chat.go:637` | `if err := s.superviseTodo(ctx, todo.ID, o.Origin, nil, 0); err != nil {` |
| a (shared default; caller source retained) | `server/internal/assistant/tasks_start.go:430` | `if err := s.supervisePlanTask(ctx, todo.ID, sup, t); err != nil {` |

## Registration's reverse dependency

`observeddiscovery.Component.RegisterRows` calls `registrationSupervisors` in
`server/internal/assistant/observeddiscovery/component.go`. That function obtains
`Host.TodoWorkerSupervisors`, resolves Main/project-manager/direction/unambiguous recorded session identities, and
supplies parent candidates to observed-node registration. The root `treeHost.TodoWorkerSupervisors` delegates to
`Service.todoWorkerSupervisors` in `server/internal/assistant/todo_tools.go`: database stores call
`db.ProjectStore.ProjectWorkerSupervisors` in `server/internal/db/session_tree_observed.go`, whose SQL selects the
latest ledger supervisor through compatibility memberships (including historical ones); the in-memory path reads
`Todo.Supervision.Supervisor`. Runtime subagent provenance and already-established tree placement remain separate
registration evidence. These parent-selection paths are class a's reverse dependency and are completely unchanged.
They must be removed/replaced in a later behavior-changing step, not in this shadow measurement.

## Routing reads observed

`effectiveSupervisor` now schedules the comparison before preserving its existing Main fallback and normalized
stored return value. Its callers include supervision digests, card owners, stuck watches, Agent reply waits and the
projects host's task-owner lookup. Direct raw-field routing reads below are also wrapped; mutation callbacks,
explicit-transfer compare-and-swap checks, pure predicates, wire serialization and project/direction grouping keep
their existing raw reads. These wrappers always return the supplied legacy value, including explicit overrides.
Functions without a request context use the Service's run context for diagnostics only.

| File | Observed functions |
|---|---|
| `server/internal/assistant/acceptance_reply.go` | `acceptTryAsDismissalLocked`, `conclusionQuestion` |
| `server/internal/assistant/admission.go` | `taskDirection` |
| `server/internal/assistant/agent_control.go` | `deliverReportingReport`, `reportLater`, `reportNow`, `reportToSupervisor`, `sent`, `toolAgentSupervise` |
| `server/internal/assistant/agent_transfer_asks.go` | `currentSupervisorSignal`, `transferPendingAsks` |
| `server/internal/assistant/approval_one_shot.go` | `issueCompositeOneShot` |
| `server/internal/assistant/card_layers.go` | `supervisingOwner` |
| `server/internal/assistant/decision_agent_reply.go` | `signalSupervisorDecisionReply` |
| `server/internal/assistant/decision_wait.go` | `heldEscalates` |
| `server/internal/assistant/done.go` | `applyTaskDone` |
| `server/internal/assistant/inbox_forward.go` | `resolveFallbackSupervisorConversation` |
| `server/internal/assistant/inbox_handoff_suggest.go` | `handoffCandidates` |
| `server/internal/assistant/leader_reports.go` | `leaderReportsSync` |
| `server/internal/assistant/owner_present_wake.go` | `noteOwnerActionCardExpired`, `ownerAppeared`, `ownerPresentStillHolds` |
| `server/internal/assistant/pr_followup.go` | `createPRFollowups` |
| `server/internal/assistant/pr_merge_wake.go` | `prMergedDigestEntry` |
| `server/internal/assistant/pr_status_route.go` | `deliverPREventToAgent` |
| `server/internal/assistant/schedule_todo.go` | `escalateScheduledTodo` |
| `server/internal/assistant/spawned.go` | `taskEndedNotice` |
| `server/internal/assistant/start_defaults.go` | `taskSupervisorOf` |
| `server/internal/assistant/supervise_background.go` | `backgroundSupervises` |
| `server/internal/assistant/supervise_digest.go` | `digestEntryRecheck`, `dispatcherOf` |
| `server/internal/assistant/supervise_leader.go` | `digestConversation`, `effectiveSupervisor`, `planTaskSupervisor` |
| `server/internal/assistant/supervise_queue.go` | `recheckDigestTo` |
| `server/internal/assistant/supervise_review.go` | `canReviewLedger`, `toolTaskReview` |
| `server/internal/assistant/supervise_signals.go` | `queueSignalReplacing` |
| `server/internal/assistant/target_session.go` | `supervisionTarget` |
| `server/internal/assistant/task_brief_scope.go` | `toolTaskScope` |
| `server/internal/assistant/task_decided.go` | `toolTaskDecided` |
| `server/internal/assistant/task_files.go` | `taskReceiver` |
| `server/internal/assistant/task_leader.go` | `agentSupervised`, `leaderAbove`, `leaderConversation`, `leaderReview`, `leaderSupervisor`, `supervisorAboveTask` |
| `server/internal/assistant/task_spawn.go` | `taskSpawn` |
| `server/internal/assistant/tasks_placement.go` | `startWithCodexRouteNotice` |
| `server/internal/assistant/tasks_plan.go` | `taskPlanFrom` |
| `server/internal/assistant/todos.go` | `TodoHandoff` |

## Complete field-access scan

This appendix retains every production AST selector/key named `Supervisor` under the assistant tree at the audited
commit, including other records with that spelling. That superset makes exclusions reviewable: PlanTask inputs,
route/notification carriers, follow-up snapshots, view/prompt projections and policy-match fields are **c** when they
are not the live supervision ledger. On live ledger reads **a** means an effective/default consumer that must retain
explicit override handling at the later switch; **b** means transfer selection/CAS; **c** means other storage,
authority, display, compatibility or grouping logic. Runtime source class is measured separately as described above.
Each source location is listed even when several expressions occur on the same line.

| Class | Source | Function | Access | Expression |
|---|---|---|---|---|
| a | `server/internal/assistant/acceptance_reply.go:65` | `conclusionQuestion` | read | `todo.Supervision.Supervisor` |
| a | `server/internal/assistant/acceptance_reply.go:66` | `conclusionQuestion` | read | `todo.Supervision.Supervisor` |
| a | `server/internal/assistant/acceptance_reply.go:517` | `acceptTryAsDismissalLocked` | read | `v.Supervisor` |
| c | `server/internal/assistant/acceptance_supervisor.go:18` | `supervisorVerified` | read | `v.Supervisor` |
| a | `server/internal/assistant/admission.go:809` | `taskDirection` | read | `todo.Supervision.Supervisor` |
| a | `server/internal/assistant/admission.go:810` | `taskDirection` | read | `todo.Supervision.Supervisor` |
| c | `server/internal/assistant/admission.go:813` | `taskDirection` | read | `t.Supervisor` |
| c | `server/internal/assistant/admission.go:827` | `directionCountLocked` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/agent_control.go:185` | `toolAgentInterrupt` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/agent_control.go:322` | `toolAgentSupervise` | read | `todo.Supervision.Supervisor` |
| a | `server/internal/assistant/agent_control.go:329` | `toolAgentSupervise` | read | `todo.Supervision.Supervisor` |
| a | `server/internal/assistant/agent_control.go:330` | `toolAgentSupervise` | read | `todo.Supervision.Supervisor` |
| c | `server/internal/assistant/agent_control.go:344` | `sideOwnsAgent` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/agent_control.go:345` | `sideOwnsAgent` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/agent_control.go:350` | `sideOwnsAgent` | read | `prev.Supervision.Supervisor` |
| a | `server/internal/assistant/agent_control.go:466` | `adoptAgentFor` | write | `v.Supervisor` |
| c | `server/internal/assistant/agent_control.go:506` | `othersTask` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/agent_control.go:649` | `supervisedElsewhere` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/agent_control.go:744` | `sent` | read | `h.todo.Supervision.Supervisor` |
| a | `server/internal/assistant/agent_control.go:744` | `sent` | read | `h.todo.Supervision.Supervisor` |
| a | `server/internal/assistant/agent_control.go:745` | `sent` | read | `h.todo.Supervision.Supervisor` |
| a | `server/internal/assistant/agent_control.go:767` | `sent` | read | `h.todo.Supervision.Supervisor` |
| a | `server/internal/assistant/agent_control.go:768` | `sent` | read | `h.todo.Supervision.Supervisor` |
| a | `server/internal/assistant/agent_control.go:1165` | `reportToSupervisor` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/agent_control.go:1353` | `reportLater` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/agent_control.go:1379` | `reportLater` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/agent_control.go:1418` | `reportNow` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/agent_control.go:1449` | `deliverReportingReport` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/agent_resume.go:146` | `resumeTodoForAgent` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/agent_route.go:56` | `decideAgentRoute` | construct | `Supervisor: l.ID` |
| c | `server/internal/assistant/agent_route.go:61` | `decideAgentRoute` | construct | `Supervisor: leaders[i].ID` |
| c | `server/internal/assistant/agent_route.go:64` | `decideAgentRoute` | construct | `Supervisor: main` |
| c | `server/internal/assistant/agent_route.go:72` | `routeAgent` | construct | `Supervisor: main` |
| b | `server/internal/assistant/agent_route.go:193` | `transferTaskLocked` | read | `t.Supervision.Supervisor` |
| b | `server/internal/assistant/agent_route.go:209` | `transferTaskLocked` | read | `v.Supervisor` |
| b | `server/internal/assistant/agent_route.go:215` | `transferTaskLocked` | read | `v.Supervisor` |
| b | `server/internal/assistant/agent_route.go:218` | `transferTaskLocked` | write | `v.Supervisor` |
| b | `server/internal/assistant/agent_route.go:272` | `toolAgentTransfer` | read | `a.Supervisor` |
| b | `server/internal/assistant/agent_route.go:341` | `agentRouteRoutes` | read | `in.Supervisor` |
| c | `server/internal/assistant/agent_send_wake.go:55` | `trackAgentSendReplyWait` | construct | `Supervisor: self` |
| c | `server/internal/assistant/agent_send_wake.go:128` | `completedSignal` | read | `key.Supervisor` |
| c | `server/internal/assistant/agent_send_wake.go:276` | `agentSendReplyWakeCurrent` | construct | `Supervisor: g.To` |
| c | `server/internal/assistant/agent_send_wake.go:288` | `retireAgentSendReplyWakes` | construct | `Supervisor: g.To` |
| a | `server/internal/assistant/agent_tasks.go:84` | `ensureSupervisor` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/agent_tasks.go:95` | `ensureSupervisor` | read | `v.Supervisor` |
| a | `server/internal/assistant/agent_tasks.go:98` | `ensureSupervisor` | write | `v.Supervisor` |
| a | `server/internal/assistant/agent_tasks.go:134` | `superviseOpenTodoOf` | construct | `Supervisor: t.Origin` |
| a | `server/internal/assistant/agent_transfer_asks.go:58` | `transferPendingAsks` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/agent_transfer_asks.go:277` | `currentSupervisorSignal` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/agent_transfer_asks.go:297` | `currentSupervisorSignal` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/agents_closeout_ask.go:74` | `closeoutAskable` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/approval_one_shot.go:319` | `issueCompositeOneShot` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/ask_route.go:950` | `toolAskEscalate` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/attention.go:166` | `questionInFocus` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/briefing_waits.go:50` | `briefDirections` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/briefing_waits.go:51` | `briefDirections` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/card_layers.go:475` | `supervisingOwner` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/card_layers.go:476` | `supervisingOwner` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/compact_recovery.go:98` | `recoveryTodoInScope` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/context.go:321` | `scopeSnapshot` | read | `o.Supervisor` |
| c | `server/internal/assistant/context.go:326` | `scopeSnapshot` | read | `snap.Tasks[i].Owner.Supervisor` |
| c | `server/internal/assistant/conversation_delete.go:346` | `deleteConversation` | read | `task.Supervision.Supervisor` |
| c | `server/internal/assistant/conversation_space_backfill.go:200` | `spaceKeep` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/conversation_space_backfill.go:295` | `spaceBackfillScan` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/decision.go:1017` | `ownerCannotAnswer` | read | `v.Supervisor` |
| a | `server/internal/assistant/decision_agent_reply.go:471` | `signalSupervisorDecisionReply` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/decision_supervisor_reply.go:107` | `supervisedDecisionCandidates` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/decision_wait.go:182` | `heldEscalates` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/delivery.go:251` | `supervisedHold` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/direction_progress.go:351` | `briefLeaders` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/direction_sessions.go:390` | `openSupervisedTask` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/direction_tree.go:650` | `leaderOf` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/direction_tree.go:689` | `taskOwner` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/direction_tree.go:696` | `taskOwner` | read | `l.Supervision.Supervisor` |
| c | `server/internal/assistant/direction_tree.go:697` | `taskOwner` | read | `l.Supervision.Supervisor` |
| c | `server/internal/assistant/directions.go:357` | `leaderProjects` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/directions.go:360` | `leaderProjects` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/directions.go:363` | `leaderProjects` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/dispatch_reuse.go:46` | `checkDispatchReuse` | read | `todo.Supervision.Supervisor` |
| a | `server/internal/assistant/done.go:1540` | `applyTaskDone` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/done.go:1544` | `applyTaskDone` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/execpool_layer.go:199` | `applyTaskPool` | read | `t.Supervisor` |
| c | `server/internal/assistant/execpool_layer.go:207` | `applyTaskPoolWithSupervisor` | read | `t.Supervisor` |
| c | `server/internal/assistant/fleet_ix.go:561` | `nodeInteraction` | read | `todo.Supervision.Supervisor` |
| c | `server/internal/assistant/fleet_push.go:737` | `supervisedTurn` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/health.go:212` | `todoPolicyBlocked` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/health.go:213` | `todoPolicyBlocked` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/health.go:216` | `todoPolicyBlocked` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/health.go:217` | `todoPolicyBlocked` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/health.go:349` | `ownedAgentFollowUp` | read | `task.Supervision.Supervisor` |
| c | `server/internal/assistant/health.go:350` | `ownedAgentFollowUp` | read | `task.Supervision.Supervisor` |
| c | `server/internal/assistant/hidden_agent_dirs.go:112` | `directorySessionSupervised` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/inbox_forward.go:1487` | `resolveFallbackSupervisorConversation` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/inbox_handoff_suggest.go:94` | `handoffCandidates` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/inbox_handoff_suggest.go:95` | `handoffCandidates` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/inbox_handoff_suggest.go:96` | `handoffCandidates` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/investigation_findings.go:474` | `completedFollowUpActionMet` | read | `target.Supervision.Supervisor` |
| c | `server/internal/assistant/investigation_findings.go:486` | `findingHandoffBound` | read | `target.Supervision.Supervisor` |
| c | `server/internal/assistant/investigation_findings.go:530` | `findingFollowUpCovered` | read | `target.Supervision.Supervisor` |
| c | `server/internal/assistant/investigation_findings.go:690` | `investigationSupervisorName` | read | `v.Supervisor` |
| c | `server/internal/assistant/lark_batch_decisions.go:175` | `batchTodoPolicyBlocked` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/lark_batch_decisions.go:181` | `batchTodoPolicyBlocked` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/lark_batch_decisions.go:181` | `batchTodoPolicyBlocked` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/lark_batch_decisions.go:182` | `batchTodoPolicyBlocked` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/lark_batch_decisions.go:183` | `batchTodoPolicyBlocked` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/leader_reports.go:151` | `leaderReportsSync` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/leader_reports.go:248` | `leaderReportsSync` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/leader_reports.go:356` | `leaderPlans` | read | `p.Tasks[0].Supervisor` |
| c | `server/internal/assistant/leader_start.go:255` | `supervisorTask` | write | `v.Supervisor` |
| c | `server/internal/assistant/leader_start.go:255` | `supervisorTask` | read | `v.Supervisor` |
| c | `server/internal/assistant/main_handover.go:34` | `handOverMainTasks` | read | `v.Supervisor` |
| c | `server/internal/assistant/main_handover.go:34` | `handOverMainTasks` | read | `v.Supervisor` |
| b | `server/internal/assistant/main_handover.go:229` | `handOverTask` | write | `v.Supervisor` |
| c | `server/internal/assistant/orchestration_policy.go:385` | `todoMatchesSupervisorDirection` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/orchestration_policy.go:386` | `todoMatchesSupervisorDirection` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/organization_snapshot_nodes.go:150` | `todoRuntimeScope` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/organization_snapshot_nodes.go:153` | `todoRuntimeScope` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/organization_snapshot_nodes.go:884` | `directionConcurrency` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/organization_snapshot_nodes.go:904` | `directionConcurrency` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/outbound_commitments.go:400` | `attachOutboundTodo` | read | `v.Supervisor` |
| a | `server/internal/assistant/outbound_commitments.go:403` | `attachOutboundTodo` | write | `v.Supervisor` |
| a | `server/internal/assistant/outbound_commitments.go:404` | `attachOutboundTodo` | read | `v.Supervisor` |
| a | `server/internal/assistant/outbound_commitments.go:405` | `attachOutboundTodo` | write | `v.Supervisor` |
| a | `server/internal/assistant/owner_present_wake.go:81` | `noteOwnerActionCardExpired` | read | `todo.Supervision.Supervisor` |
| c | `server/internal/assistant/owner_present_wake.go:92` | `noteOwnerActionCardExpired` | construct | `Supervisor: supervisor` |
| c | `server/internal/assistant/owner_present_wake.go:142` | `hasPendingOwnerOnlyCard` | read | `todo.Supervision.Supervisor` |
| c | `server/internal/assistant/owner_present_wake.go:142` | `hasPendingOwnerOnlyCard` | read | `todo.Supervision.Supervisor` |
| c | `server/internal/assistant/owner_present_wake.go:177` | `ownerAppeared` | read | `w.Supervisor` |
| a | `server/internal/assistant/owner_present_wake.go:219` | `ownerAppeared` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/owner_present_wake.go:227` | `ownerAppeared` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/owner_present_wake.go:279` | `ownerPresentStillHolds` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/owner_present_wake.go:297` | `nudgeSupervisorOwnerPresent` | read | `w.Supervisor` |
| c | `server/internal/assistant/park_evidence.go:279` | `verifyParkTarget` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/pr_followup.go:195` | `createPRFollowups` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/pr_followup.go:212` | `createPRFollowups` | construct | `Supervisor: supervisor` |
| c | `server/internal/assistant/pr_followup.go:411` | `applyFollowupObservation` | read | `sub.Supervisor` |
| a | `server/internal/assistant/pr_merge_wake.go:411` | `prMergedDigestEntry` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/pr_status_route.go:456` | `deliverPREventToAgent` | read | `cur.Supervision.Supervisor` |
| c | `server/internal/assistant/repositorystore/pr_followups.go:21` | `scanPRFollowup` | read | `f.Supervisor` |
| c | `server/internal/assistant/repositorystore/pr_followups.go:45` | `UpsertPRFollowups` | construct | `Supervisor: supervisor` |
| c | `server/internal/assistant/repositorystore/pr_followups.go:79` | `UpsertPRFollowupRecords` | read | `sub.Supervisor` |
| b | `server/internal/assistant/route.go:351` | `handBackSupervision` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/schedule_todo.go:95` | `validateScheduleTodo` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/schedule_todo.go:554` | `escalateScheduledTodo` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/service.go:2112` | `IsTodoActivelySupervised` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/session_titles.go:39` | `feishuDirection` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/side_handover.go:41` | `handOverUnreviewed` | read | `v.Supervisor` |
| c | `server/internal/assistant/side_handover.go:79` | `handOverArchivedSide` | read | `t.Supervision.Supervisor` |
| b | `server/internal/assistant/side_handover.go:229` | `handOverSideTask` | read | `v.Supervisor` |
| b | `server/internal/assistant/side_handover.go:232` | `handOverSideTask` | write | `v.Supervisor` |
| c | `server/internal/assistant/side_handover.go:307` | `handOverReview` | read | `v.Supervisor` |
| c | `server/internal/assistant/side_handover.go:311` | `handOverReview` | write | `v.Supervisor` |
| a | `server/internal/assistant/spawned.go:207` | `taskEndedNotice` | read | `v.Supervisor` |
| a | `server/internal/assistant/spawned.go:207` | `taskEndedNotice` | read | `v.Supervisor` |
| c | `server/internal/assistant/start_defaults.go:187` | `UnmarshalJSON` | write | `m.Supervisor` |
| c | `server/internal/assistant/start_defaults.go:187` | `UnmarshalJSON` | read | `m.Supervisor` |
| c | `server/internal/assistant/start_defaults.go:313` | `validate` | read | `r.When.Supervisor` |
| c | `server/internal/assistant/start_defaults.go:315` | `validate` | read | `r.When.Supervisor` |
| c | `server/internal/assistant/start_defaults.go:317` | `validate` | read | `r.When.Supervisor` |
| c | `server/internal/assistant/start_defaults.go:416` | `startDefaultsMatch` | read | `m.Supervisor` |
| c | `server/internal/assistant/start_defaults.go:416` | `startDefaultsMatch` | read | `m.Supervisor` |
| c | `server/internal/assistant/start_defaults.go:416` | `startDefaultsMatch` | read | `f.Supervisor` |
| c | `server/internal/assistant/start_defaults.go:460` | `taskSupervisorOf` | read | `t.Supervisor` |
| a | `server/internal/assistant/start_defaults.go:466` | `taskSupervisorOf` | read | `todo.Supervision.Supervisor` |
| a | `server/internal/assistant/start_defaults.go:467` | `taskSupervisorOf` | read | `todo.Supervision.Supervisor` |
| c | `server/internal/assistant/start_defaults.go:477` | `taskDirectionOf` | read | `t.Supervisor` |
| c | `server/internal/assistant/start_defaults.go:478` | `taskDirectionOf` | read | `t.Supervisor` |
| c | `server/internal/assistant/start_defaults.go:492` | `taskDirectionOf` | read | `planned.Supervisor` |
| c | `server/internal/assistant/start_defaults.go:493` | `taskDirectionOf` | read | `planned.Supervisor` |
| c | `server/internal/assistant/start_defaults.go:516` | `taskStartDefaults` | construct | `Supervisor: s.taskSupervisorClass(ctx, t)` |
| c | `server/internal/assistant/start_defaults_preview.go:66` | `startDefaultsPreviewRoutes` | read | `in.Task.Supervisor` |
| c | `server/internal/assistant/start_defaults_preview.go:66` | `startDefaultsPreviewRoutes` | read | `in.Task.Supervisor` |
| c | `server/internal/assistant/start_defaults_preview.go:94` | `startDefaultsPreviewRoutes` | construct | `Supervisor: in.Task.Supervisor` |
| c | `server/internal/assistant/start_defaults_preview.go:94` | `startDefaultsPreviewRoutes` | read | `in.Task.Supervisor` |
| c | `server/internal/assistant/start_remedy.go:513` | `failedStartNotice` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/stuck_watch.go:348` | `stuckWatch` | construct | `Supervisor: f.sup` |
| c | `server/internal/assistant/stuck_watch.go:361` | `stuckWatch` | read | `inc.Supervisor` |
| c | `server/internal/assistant/stuck_watch.go:369` | `stuckWatch` | read | `inc.Supervisor` |
| c | `server/internal/assistant/stuck_watch.go:372` | `stuckWatch` | read | `inc.Supervisor` |
| c | `server/internal/assistant/supervise.go:117` | `assigned` | read | `v.Supervisor` |
| c | `server/internal/assistant/supervise.go:380` | `supervisionFromRow` | construct | `Supervisor: r.Supervisor` |
| c | `server/internal/assistant/supervise.go:380` | `supervisionFromRow` | read | `r.Supervisor` |
| c | `server/internal/assistant/supervise.go:494` | `row` | construct | `Supervisor: v.Supervisor` |
| c | `server/internal/assistant/supervise.go:494` | `row` | read | `v.Supervisor` |
| a | `server/internal/assistant/supervise.go:520` | `superviseTodo` | write | `v.Supervisor` |
| c | `server/internal/assistant/supervise_all_stopped.go:71` | `allStoppedTaskGroups` | read | `task.Supervision.Supervisor` |
| a | `server/internal/assistant/supervise_background.go:75` | `backgroundSupervises` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/supervise_digest.go:447` | `dispatcherOf` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/supervise_digest.go:1203` | `digestEntryRecheck` | read | `v.Supervisor` |
| a | `server/internal/assistant/supervise_digest.go:1468` | `digestEntryRecheck` | read | `v.Supervisor` |
| a | `server/internal/assistant/supervise_digest.go:1468` | `digestEntryRecheck` | read | `v.Supervisor` |
| c | `server/internal/assistant/supervise_duplicates.go:164` | `reuseHints` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/supervise_duplicates.go:215` | `activeReuseHints` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/supervise_events.go:296` | `supervisedWorking` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/supervise_events.go:297` | `supervisedWorking` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/supervise_failed_batches.go:94` | `failedStartBatchKey` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/supervise_leader.go:74` | `planTaskSupervisor` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/supervise_leader.go:83` | `planTaskSupervisor` | read | `task.Supervisor` |
| c | `server/internal/assistant/supervise_leader.go:83` | `planTaskSupervisor` | read | `task.Supervisor` |
| c | `server/internal/assistant/supervise_leader.go:84` | `planTaskSupervisor` | read | `task.Supervisor` |
| a | `server/internal/assistant/supervise_leader.go:119` | `effectiveSupervisor` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/supervise_leader.go:122` | `effectiveSupervisor` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/supervise_leader.go:131` | `plannedLead` | read | `task.Supervisor` |
| c | `server/internal/assistant/supervise_leader.go:132` | `plannedLead` | read | `task.Supervisor` |
| a | `server/internal/assistant/supervise_leader.go:158` | `backfillPlanSupervisors` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/supervise_leader.go:174` | `backfillPlanSupervisors` | write | `v.Supervisor` |
| a | `server/internal/assistant/supervise_leader.go:358` | `digestConversation` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/supervise_leader.go:373` | `digestConversation` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/supervise_queue.go:224` | `recheckDigestTo` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/supervise_review.go:50` | `canReviewLedger` | read | `v.Supervisor` |
| a | `server/internal/assistant/supervise_review.go:56` | `canReviewLedger` | read | `v.Supervisor` |
| a | `server/internal/assistant/supervise_review.go:425` | `toolTaskReview` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/supervise_review.go:425` | `toolTaskReview` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/supervise_review.go:585` | `toolTaskReview` | read | `v.Supervisor` |
| a | `server/internal/assistant/supervise_review.go:585` | `toolTaskReview` | read | `v.Supervisor` |
| a | `server/internal/assistant/supervise_review.go:586` | `toolTaskReview` | read | `v.Supervisor` |
| a | `server/internal/assistant/supervise_review.go:586` | `toolTaskReview` | read | `v.Supervisor` |
| a | `server/internal/assistant/supervise_review.go:587` | `toolTaskReview` | write | `v.Supervisor` |
| a | `server/internal/assistant/supervise_review.go:588` | `toolTaskReview` | read | `v.Supervisor` |
| a | `server/internal/assistant/supervise_review.go:589` | `toolTaskReview` | write | `v.Supervisor` |
| a | `server/internal/assistant/supervise_review.go:828` | `toolTaskReview` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/supervise_review.go:882` | `toolTaskReview` | read | `v.Supervisor` |
| a | `server/internal/assistant/supervise_review.go:882` | `toolTaskReview` | read | `v.Supervisor` |
| c | `server/internal/assistant/supervise_review.go:1029` | `withdrawNeedsUserError` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/supervise_signals.go:1158` | `queueSignalReplacing` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/supervision_instructions.go:85` | `supervisionInstructionsWithRole` | read | `todo.Supervision.Supervisor` |
| a | `server/internal/assistant/target_session.go:260` | `supervisionTarget` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/task/links/linksstore/linkstest/wakes.go:47` | `PrepareMalformedWake` | construct | `Supervisor: "conv1"` |
| a | `server/internal/assistant/task_brief_scope.go:313` | `rescopeWithEvent` | read | `v.Supervisor` |
| a | `server/internal/assistant/task_brief_scope.go:315` | `rescopeWithEvent` | write | `v.Supervisor` |
| a | `server/internal/assistant/task_brief_scope.go:317` | `rescopeWithEvent` | read | `v.Supervisor` |
| a | `server/internal/assistant/task_brief_scope.go:360` | `toolTaskScope` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/task_brief_scope.go:361` | `toolTaskScope` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/task_completion.go:36` | `taskTurnSource` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/task_decided.go:57` | `toolTaskDecided` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/task_decided.go:58` | `toolTaskDecided` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/task_files.go:164` | `taskReceiver` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/task_files.go:165` | `taskReceiver` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/task_followup.go:11` | `noteTaskFollowup` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/task_followup.go:19` | `noteTaskFollowup` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/task_leader.go:136` | `agentSupervised` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/task_leader.go:139` | `agentSupervised` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/task_leader.go:168` | `leaderSupervisor` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/task_leader.go:341` | `checkLeaderRoom` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/task_leader.go:363` | `leaderConversation` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/task_leader.go:363` | `leaderConversation` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/task_leader.go:364` | `leaderConversation` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/task_leader.go:376` | `leaderAbove` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/task_leader.go:407` | `supervisorAboveTask` | read | `lead.Supervision.Supervisor` |
| a | `server/internal/assistant/task_leader.go:407` | `supervisorAboveTask` | read | `lead.Supervision.Supervisor` |
| a | `server/internal/assistant/task_leader.go:408` | `supervisorAboveTask` | read | `lead.Supervision.Supervisor` |
| a | `server/internal/assistant/task_leader.go:873` | `leaderReview` | read | `lt.Supervision.Supervisor` |
| c | `server/internal/assistant/task_leader.go:1123` | `rehomeWorker` | write | `v.Supervisor` |
| c | `server/internal/assistant/task_result_reporting.go:126` | `resultReviewCurrent` | read | `v.Supervisor` |
| c | `server/internal/assistant/task_runtime.go:34` | `waitsForSupervisor` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/task_runtime.go:35` | `waitsForSupervisor` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/task_spawn.go:80` | `taskSpawn` | construct | `Supervisor: t.Supervision.Supervisor` |
| a | `server/internal/assistant/task_spawn.go:80` | `taskSpawn` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/task_spawn.go:118` | `taskSpawn` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/task_spawn.go:171` | `spawnTask` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/tasks_follow.go:305` | `sendReopens` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/tasks_follow.go:311` | `sendReopens` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/tasks_placement.go:1078` | `startWithCodexRouteNotice` | read | `v.Supervisor` |
| a | `server/internal/assistant/tasks_placement.go:1078` | `startWithCodexRouteNotice` | read | `v.Supervisor` |
| a | `server/internal/assistant/tasks_placement.go:1079` | `startWithCodexRouteNotice` | read | `v.Supervisor` |
| c | `server/internal/assistant/tasks_plan.go:74` | `taskPlanFrom` | read | `in.Supervisor` |
| c | `server/internal/assistant/tasks_plan.go:86` | `taskPlanFrom` | write | `t.PlanTask.Supervisor` |
| c | `server/internal/assistant/tasks_plan.go:560` | `taskPlanFrom` | read | `a.Tasks[i].Supervisor` |
| a | `server/internal/assistant/tasks_plan.go:739` | `taskPlanFrom` | read | `todo.Supervision.Supervisor` |
| c | `server/internal/assistant/tasks_plan.go:843` | `samePendingWork` | read | `pending.Supervisor` |
| c | `server/internal/assistant/tasks_plan.go:843` | `samePendingWork` | read | `release.Supervisor` |
| c | `server/internal/assistant/tasks_snapshot.go:305` | `snapshotTasks` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/tasks_snapshot.go:305` | `snapshotTasks` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/tasks_snapshot.go:387` | `todoOwner` | write | `o.Supervisor` |
| c | `server/internal/assistant/tasks_snapshot.go:387` | `todoOwner` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/tasks_start.go:582` | `applyTodosV2DispatchDefaults` | read | `t.Supervisor` |
| a | `server/internal/assistant/tasks_start.go:627` | `supervisePlanTask` | read | `v.Supervisor` |
| a | `server/internal/assistant/tasks_start.go:635` | `supervisePlanTask` | write | `v.Supervisor` |
| a | `server/internal/assistant/tasks_start.go:642` | `supervisePlanTask` | write | `v.Supervisor` |
| c | `server/internal/assistant/tasks_start.go:661` | `taskTodoForConversation` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/tasks_start.go:1887` | `currentPlanAssignmentIn` | read | `todo.Supervision.Supervisor` |
| c | `server/internal/assistant/tasks_start.go:1887` | `currentPlanAssignmentIn` | read | `todo.Supervision.Supervisor` |
| c | `server/internal/assistant/todo/projection/view.go:145` | `supervised` | read | `r.f.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_events.go:78` | `markOf` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_events.go:147` | `saveTodoMark` | construct | `Supervisor: m.supervisor` |
| c | `server/internal/assistant/todo_events.go:163` | `mark` | read | `m.Supervisor` |
| c | `server/internal/assistant/todo_events.go:572` | `todoFlush` | construct | `Supervisor: now.supervisor` |
| c | `server/internal/assistant/todo_events.go:576` | `todoFlush` | construct | `Supervisor: now.supervisor` |
| c | `server/internal/assistant/todo_events.go:580` | `todoFlush` | construct | `Supervisor: was.supervisor` |
| c | `server/internal/assistant/todo_external_run.go:240` | `finishExternalRunForReview` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_external_run.go:307` | `externalRunTerminalNotice` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_external_run.go:311` | `externalRunTerminalNotice` | read | `current.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_external_run.go:328` | `externalRunFailureSignal` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_handoff.go:105` | `prepareTaskHandoff` | read | `origin.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_item_type.go:39` | `effectiveTodoItemType` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_outcome.go:844` | `todoForPlanContext` | construct | `Supervisor: supervisor` |
| c | `server/internal/assistant/todo_parent_closeout.go:493` | `parentCloseoutDigestEntry` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_project.go:77` | `directionForTodo` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_project.go:80` | `directionForTodo` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_project.go:87` | `directionForTodo` | read | `above.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_project.go:119` | `uniqueLeaderSupervisorAbove` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_project.go:132` | `uniqueLeaderSupervisorAbove` | read | `lead.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_project.go:135` | `uniqueLeaderSupervisorAbove` | read | `lead.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_projection.go:814` | `projectionFacts` | construct | `Supervisor: v.Supervisor` |
| c | `server/internal/assistant/todo_projection.go:814` | `projectionFacts` | read | `v.Supervisor` |
| b | `server/internal/assistant/todo_reorganize.go:149` | `reorganizeTodos` | read | `cur.Supervision.Supervisor` |
| b | `server/internal/assistant/todo_reorganize.go:158` | `reorganizeTodos` | write | `v.Supervisor` |
| b | `server/internal/assistant/todo_reorganize.go:170` | `reorganizeTodos` | read | `cur.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_scope.go:70` | `evidenceOf` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_sessions.go:741` | `todoReport` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_timeline.go:101` | `supervisorOf` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_tools.go:1118` | `todoWorkerSupervisors` | read | `todo.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_tools.go:1124` | `todoWorkerSupervisors` | read | `todo.Supervision.Supervisor` |
| c | `server/internal/assistant/todo_triage.go:477` | `triageTodo` | read | `t.Supervision.Supervisor` |
| a | `server/internal/assistant/todos.go:2643` | `TodoHandoff` | read | `t.Supervision.Supervisor` |
| c | `server/internal/assistant/tools.go:933` | `runTool` | construct | `Supervisor: self` |
| c | `server/internal/assistant/worker_memory.go:358` | `workerOutcomeVerdicts` | read | `cur.Supervision.Supervisor` |
| c | `server/internal/assistant/worker_memory.go:364` | `workerOutcomeVerdicts` | read | `l.t.Supervision.Supervisor` |
| c | `server/internal/assistant/worker_memory.go:364` | `workerOutcomeVerdicts` | read | `l.t.Supervision.Supervisor` |
| c | `server/internal/assistant/worker_memory.go:365` | `workerOutcomeVerdicts` | read | `l.t.Supervision.Supervisor` |
| c | `server/internal/assistant/worker_memory.go:366` | `workerOutcomeVerdicts` | read | `l.t.Supervision.Supervisor` |

Scan totals: 321 occurrences; 18 direct ledger-field assignments and 4 ledger construction/serialization entries are singled out above. 80 direct routing lines are observed, in addition to the shared effective-supervisor function. No dispatch writer was deleted.
