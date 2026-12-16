# Task watches and pluggable park wake sources

**Audience:** supervisors and Agents (the `task_watch` tool, `task_review` park evidence), and operators who connect
an internal platform. Nothing here appears in the Assistant's everyday surfaces.

A **task watch** binds exactly one external object to exactly one task:

- one root topic (thread) of a chat (`lark_thread`),
- one merge or pull request (`mr_status`; `github_pr` is an alias),
- one object an extension program defines (`extension_watch`).

Only that object is read, from the watch's own checkpoint, and each change goes straight to the bound task. There is
no group-wide read and no Inbox triage, so a busy review chat with many unrelated requests does not reach the task,
and one task's watch never reaches another task: the same topic bound to two tasks is two independent watches.

Code: `server/internal/assistant/taskwatch` (rules, providers, sweep), `server/internal/db/todo_watches.go` and
migration `20261216120000_todo_watches.sql` (storage), `server/internal/assistant/park_reply.go` (routing into
supervision and parks).

## Binding a watch

The `task_watch` tool (assistant conversations; the task must exist and be open):

```json
{"action": "bind", "todo_id": "<task>", "kind": "lark_thread",
 "target": {"chat_id": "<chat id>", "thread_id": "<thread id>", "root_message_id": "<optional>"},
 "condition": {"on": ["reply"], "exclude_senders": ["<sender id>"]}}
```

`target` may instead be `{"url": "<topic link carrying open_chat_id and open_thread_id>"}`.

```json
{"action": "bind", "todo_id": "<task>", "kind": "mr_status",
 "target": {"url": "https://<code host>/<group>/<project>/-/merge_requests/42"},
 "condition": {"on": ["ci_failed", "approved", "terminal"]}}
```

`action: "list"` shows a task's watches with their checkpoint, last error, fire count and last event;
`action: "unbind"` with `watch_id` ends one. Binding the same target again on the same task updates its condition
and keeps its checkpoint; binding an ended one restarts it from a new baseline. Closing or deleting the task ends
(or deletes) its watches.

### What counts as a change

The first read of a watch is its **baseline**: it records the current state and reports nothing. After that:

| Kind | Checkpoint | A change is | `condition.on` |
| --- | --- | --- | --- |
| `lark_thread` | newest message time plus the message IDs at that time | new human replies in that topic, not from the reading account itself, not from `exclude_senders` | `reply` (default) |
| `mr_status` | the last snapshot: state, head, CI, review, approvals | a field that differs from the snapshot; unknown fields never count | `any` (default), `state_changed`, `terminal`, `merged`, `closed`, `ci_changed`, `ci_finished`, `ci_failed`, `ci_passed`, `approval_changed`, `approved`, `changes_requested`, `head_changed` |
| `extension_watch` | the provider program's own cursor | an event the program reports | passed to the program |

The thread checkpoint has the source's minute precision: replies in the binding's own minute are part of the
baseline. A change that does not match the condition still moves the checkpoint, so it is never reported later.

Each event carries a key (the newest reply's ID, or the request's before/after snapshot fingerprints), a one-paragraph
summary and structured changes, for example `ci running → failed; review pending → approved`. Thread events name the
senders, times and message links, never message bodies.

### Where an event goes

1. If the task is **parked on this watch** (below), the park ends: the supervision ledger records the event on the
   park (`watch_wake`) and moves to pending review in the same write, and the supervisor gets a review wake with the
   summary. A park that already recorded the event is never woken twice.
2. Otherwise the task's supervisor gets a `task_watch` supervision signal whose key is the event key, so it is told
   once. A task parked on something else stays parked.

The event is not sent to the task's Agent: sending input to an Agent ends a park, and the supervisor decides what to
forward.

### Delivery guarantees

- Every observation is written with a version compare-and-swap. Two managers (or two passes) that observed the same
  change record it once; the loser drops its observation.
- An event is stored as pending before it is routed and marked delivered only after the route took it. A failed
  route is retried on the next pass before the watch is read again, and the delivered mark plus the event key keep a
  crash between the two from producing a second wake.
- A read failure keeps the checkpoint and is shown as `last_error`; the next pass retries.
- Each watch is read at most once a minute, at most eight reads per pass, least recently checked first, inside the
  existing minute source pass.

## Parking on a watch

`task_review` with `verdict: "parked"` and `waiting_on: "external_event"` accepts, instead of `evidence.url`:

- `evidence.watch_id`: an active watch of this task, or
- `evidence.watch`: `{kind, target, condition}`, bound at admission and replaced by its `watch_id`.

They cannot be combined with `pr_event`, `deploy_contains` or `interaction_id`. The park's `until` still applies: when
it comes first, `parked_due` brings the task back as before.

```json
{"verdict": "parked", "waiting_on": "external_event", "until": "3d", "reason": "Waiting for CI and approval",
 "evidence": {"kind": "external_event", "next_actor": "external", "target": "the merge request",
              "wake": "CI fails or the request is approved",
              "watch": {"kind": "mr_status", "target": {"url": "<request URL>"},
                        "condition": {"on": ["ci_failed", "approved"]}}}}
```

## Wake sources

Park wakes come from registered sources (`taskwatch.WakeSources`, run by the minute source pass in order, one failing
source never stopping the others):

| Source | Pass | Ends |
| --- | --- | --- |
| `person_reply` | `parkWakeSources` | a `person_reply` park with a bound reply watch |
| `task_watch` | `parkWakeSources` | an `external_event` park naming a watch; every provider above |
| GitHub PR events | the PR status pass, unchanged | `pr_event: merged / terminal / terminal_or_review` parks |
| date | the supervision tick, unchanged | every park at `until` (`parked_due`) |

Existing parks keep their exact behaviour; a new external wake is a `taskwatch.Provider`, not a new pass.

## Connecting another platform

### Built-in code hosts

`mr_status` reads GitHub pull requests through the configured forge (state, check rollup, review decision), GitLab
merge requests on gitlab.com or the instances `manager.json` names (`gitlab.instances`, state, head pipeline status
and approvals), and requests on a host a repository provider extension claims (state only).

### Command providers

A program on the manager's machine serves hosts or object kinds the built-ins cannot read, with no core change.
List it in `manager.json`:

```json
"watch_providers": [
  {"name": "review-cli", "kinds": ["mr_status"], "hosts": ["review.example.com"],
   "command": ["/usr/local/bin/review-watch"], "timeout_seconds": 20},
  {"name": "tickets", "kinds": ["extension_watch"], "command": ["/usr/local/bin/ticket-watch"]}
]
```

`command[0]` is an absolute path; it runs without a shell, with the manager's environment, at most
`timeout_seconds` (default 20, at most 120). An `mr_status` provider names its hosts and takes precedence over the
built-in readers for them; any link on such a host can be bound, whatever its path shape.

For each read the program gets one JSON request on stdin:

```json
{"version": 1, "op": "observe", "kind": "mr_status", "target": {"url": "..."}, "condition": {"on": ["ci_failed"]}, "cursor": {}}
```

and writes one JSON response on stdout (at most 256 KiB):

```json
{"snapshot": {"state": "open", "head_sha": "abc", "ci": "running", "review": "pending", "approvals": 1}}
```

for `mr_status` (the core diffs snapshots and applies the condition; `approvals: -1` is unknown), or

```json
{"cursor": {"rev": 7}, "event": {"key": "rev-7", "summary": "Ticket moved to done", "changes": [{"field": "status", "from": "doing", "to": "done"}]}}
```

for `extension_watch` (the target is `{"provider": "<name>", ...}`, the rest the program's own; the first answer is
the baseline). A non-zero exit or `{"error": "..."}` is a failed read, retried next pass. Vocabulary the core maps:
`state` open/opened/locked, merged, closed; `ci` pending/created/running/success/failed/canceled/skipped/manual and
GitHub's success/failure/pending/none; `review` approved, changes_requested, pending/required.

### Chat topics

`lark_thread` reads through the chat connector's bounded topic reader (`connectors.lark_topic`, the same reader that
follows a task's own linked topic), so it uses the account and permissions already configured there.
