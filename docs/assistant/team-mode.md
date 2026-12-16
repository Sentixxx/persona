# Team mode for the main conversation

The main conversation runs in one of two modes, switched in Settings › Persona › Main conversation
(`PUT /api/v1/assistant {"main_mode": "team" | "single_agent"}`, optionally with `"team"` policies; a body with
other settings too is an ordinary save and leaves the mode alone):

- **single_agent** (the default): the Persona tab opens Main, the CLI conversation with tools, as before.
- **team**: the Persona tab opens the **front** (`MainFront`), a conversation that only calls a model API and has no
  tools. It answers the owner and hands work to the **execution layer**: Main itself, or a project's existing leader.

Who it serves: people who want short, plain answers in the Persona tab while the long tool-using work happens behind
it. Nothing about Main changes: `cfg.Main` keeps pointing at the CLI conversation, so supervision, cards, channels,
hand-overs and compaction work as before, and switching back to single_agent opens Main with its context whole. The
front's history is kept, and switching to team mode again continues it. iOS and Android keep opening Main in Phase 1.

Code: the manager side is `server/internal/assistant/team_*.go`; the domain package (directive protocol, stream filter,
policies) is `server/internal/assistant/team` and its adapter `team/teamadapt`; the tables are in
`server/internal/db/team.go`; the prompts are `server/internal/prompts/assistant/team_*.md`.

## Where the front lives

The front is the manager's own conversation: its id starts with `team-`, it belongs to the main conversation's
machine, and its messages are `conversation_items` rows under that machine and id (history generation `team:<id>`).
`devices.call` hands every node call for a front id to `teamCall` before any availability check, so nothing of it
reaches a node and the hub needs no change:

| Call | Answer |
| --- | --- |
| `session.send` | the owner's message is stored and the call returns; the turn runs on its own. A retried `client_msg_id` changes nothing. Pictures, and text too long to keep whole in one history row, are refused with `delivered: none` (the front reads text only and never keeps a cut copy). |
| `session.items` | pages from the history: `turns`, `before_seq`, or `after_seq` (a reconnect's catch-up, `more_after` while more follow) |
| `session.item` | one item by id |
| `session.watch` / `session.unwatch` | accepted |
| `session.interrupt` | stops the running turn; what was shown is kept |
| anything else | refused with `delivered: none` |

Events go to the hub as the machine's node events: `session.items` with each new item, and `session.delta` with the
**whole visible text so far** while a reply streams (about every 80 ms), then `""` once the reply is in the history.
The front is not in the fleet's session list; the web finds it in `GET /api/v1/assistant` (`main_mode`, `main_front`,
`main_front_machine_id`) and shows Main as "Persona execution layer" under the Persona row.

## Turns

One turn of a front runs at a time (`team_conversations.turn_state`); input that arrives meanwhile starts the next one
when it ends (the owner's message wins over a report, so a waiting message never counts as a turn the owner did not
start), and that turn reads it after the answer it came in during, as it happened. A turn reads:

- the system prompt `team_front.md` in the owner's language, with the state: the routes, directives still in progress,
  the open to-dos Main supervises, and the rolling summary;
- the newest 40 items after the summary as model turns (the owner's messages, the front's answers, execution reports
  and answers to its questions; its own notices stay out). Past 60 items after the summary, the older ones are folded
  into the summary (`team_front_summary.md`) after the turn.

It runs on the `assistant.team` model use: the API pool named in the team settings, else the use's own API pool, else
its model (Information processing's until it is given one). The use takes API pools only.

## The directive protocol

The front's answer is the reply text, optionally followed by one block at its very end:

```
<persona-control>{"v":1,"directives":[{"id":"d1","op":"delegate","route":"main","brief":"…","intent":"readonly"}]}</persona-control>
```

The stream filter holds back anything that may be the start of `<persona-control>` until it knows, and shows nothing
from the opening tag on, wherever the tag appears and however the stream is cut; the block never reaches an app.
Phase 1 accepts `delegate` (route `main` or `project:<id>`; other routes only while a harness policy opens new
execution conversations) and `ask_user`; at most four per turn. A block that is not closed, or that anything follows
(a retraction, a second block), is invalid like a malformed one. An invalid block gets one correction request; if that
fails too, nothing runs and the front says it could not arrange the work.

## Directives and restarts

Each directive is recorded in `team_directives` before anything happens, keyed by the conversation, the turn and its
id; that key (`teamdir:<conversation>:<turn>:<id>`) is also its once id. A delegation moves
`proposed → dispatching → dispatched`: the reuse policy picks the route, the route resolves to its conversation **at
dispatch time** (route `main` is whatever Main is then, so a roll-over is followed; `project:<id>` is the project's
current leader, never a new conversation), and the work goes into that conversation's relay queue, durably and under
the once id. The relay queue delivers it when the conversation is idle and confirms it in the transcript.

After a restart:

- a front turn that was running is told as interrupted in the front and never runs again by itself;
- a `proposed` directive is carried out now;
- a `dispatching` delegation is marked dispatched when the relay queue holds it or the target's transcript shows it,
  and is queued again under the same once id otherwise; it is never delivered twice;
- a question or approval card the front raised is gone with the process that held it; the front says so;
- a new execution conversation whose start a restart cut off is failed, never started a second time;
- a delegation whose target cannot be read yet is looked at again later, backing off.

A turn this manager runs while the recovery pass starts is not taken for one a restart cut off.

## Reports

While team mode is on, every settled turn of an execution conversation the front routes to (Main through `main`, a
project leader through its route, a conversation it opened) comes back as one report item: the turn's last reply cut to
about 1,500 characters, its status (`done`, or `needs_you` while one of the owner's cards waits on it) and its links. A
settle that fires twice reports once (`team_routes.last_digest_*`). Turns the front did not ask for (a supervision
wake-up of Main) come back too; the front decides whether the owner hears of them. Reports arriving within four
seconds of each other wake the front once, and reports alone run at most three front turns in a row. A report is
marked as reported only once it is kept, and settles the delegations that turn read (never one still waiting in the
conversation's queue). Reports that wait
while the mode goes back to single_agent stay in the front's history and wake nothing.

Every card the front raises (`ask_user`, an approval) is the owner's own decision: no supervisor or reviewing model
may answer it. An answer too long to keep whole fails the question and asks the owner to send it as a message.

## Policies

Three open interfaces, each picked by name in `Settings.Team` and registered in the manager's registry:

| Policy | Default | Does |
| --- | --- | --- |
| Reuse | `default-main` | `main` reuses the main route; `project:<id>` reuses the project's route or binds its existing leader; anything else needs a harness policy |
| Harness | `off` (`default` available) | whether and how a new execution conversation starts: purpose, workspace, read only, and whether the owner approves first. Only a read-only one (started in the plan permission mode) the policy approves starts by itself; any other asks the owner on a card. Its work is its first message, so it is never relayed as well; a route name already in use keeps its conversation and the new one gets a name beside it. |
| Digest | `default` | how an execution reply becomes a report |

Every decision is recorded with its directive (`team_directives.decision`) for later comparison of policies.

## Tables

`team_conversations` (one live main front: summary, turn state, policies), `team_routes` (symbolic routes to Main and
project leaders, pinned routes to conversations the front opened; the last reply each one reported) and
`team_directives` (the ledger above). Migration `20261216091915_team_mode.sql`.
