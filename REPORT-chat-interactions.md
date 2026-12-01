# Chat interactions: inline options, soft recede, source line, pending/pinned strip, message groups

Untracked report. Nothing is committed or pushed. This is the second round, after the lead's review (A, B, C) and the
user's scope change for B. The round-one parts that did not change are summarised; what changed is described in full.

## Summary of the review round

| Item | Result |
|-|-|
| A. Blocking questions never disappear | Done. I verified from the code what a send does to a pending question. Added a `no_wait` wire field so the apps can tell non-blocking cards. A card that may block its agent is **held**: it stays in the dock and every count. Only non-blocking or settled cards recede. Both paths have tests. |
| B. `from_session` for a reliable source line | Done, then **narrowed to the user's scope change**. The node records the sender's session id from Claude Code's envelope. The web links a report only when that session is the reply owner's own child or descendant in the session tree. Every other peer keeps today's display: no line, no new link. The @ panel is unchanged. The server-side "set only for descendants" part could not be done within the rules; see Open questions 1. |
| C. Message grouping | Done. Consecutive messages from the same agent within 3 minutes share one header, with a hairline separator between different agents' runs. Implemented through a context, so `Lines.tsx` and the row loops are untouched. |
| 5-minute window | Still a constant: `RECEDE_WINDOW_MS`. |

## A. What a plain message does to a pending question (verified)

A read-only explorer traced it; I spot-checked the key citations myself (`withdrawAskUser`, `DismissedInChat`,
`dialog_open`, the Codex async comment).

**A chat message never answers a question card.** By runtime:

| Path | What a send does | Agent | Card |
|-|-|-|-|
| Assistant `ask_user` (waiting) | Before delivery, the hub calls `userSpoke` and the manager runs `withdrawAskUser` (`server/internal/assistant/tools.go:1761`, from `service.go:1342`). The card is resolved with `Dismiss` / `replied_in_chat` and the tool returns "user spoke". | unblocked | withdrawn (`interaction_resolved`) |
| Assistant `ask_user`, `wait: false` | The card stays up and is only marked "spoke" (`ask_later.go`). | not blocked | stays |
| Claude Code AskUserQuestion in a terminal pane | The node reads the screen, finds the picker and refuses the send with `dialog_open` (`node/sendsafe.go:289`, `343`, `348`). Nothing is typed and nothing is queued. The web keeps the message as a failed bubble with "Open terminal". | **stays blocked** | **stays** |
| Outside Claude with no pane (peer inbox) | Sent at priority "now", which ends the question's call unanswered; the transcript-derived card goes away (`node/claudebg.go`). | unblocked | withdrawn |
| Codex Plan-mode `request_user_input` (terminal overlay) | Refused with `dialog_open` (`node/codexask.go`). | **stays blocked** | **stays** |
| Codex app-server `requestUserInput` | The message is queued behind the question (`node/codex_remote.go`). | **stays blocked** | **stays** |
| Codex `request_user_input_async` | The call already returned `accepted: true`. A plain user message closes the async ask (`transcript/codexask.go:18`). | not blocked | closed |

So **a blocking card that is still in the store is still waiting**: the cases that unblock the agent also remove the
card. Hiding such a card would hide the only way forward, which is exactly the bug the lead flagged.

**The rule now** (`web/src/lib/suggestion-cards.ts`):
- `blocksAgent(ix, settled)` is false only when the card carries `no_wait`, or the transcript already has a result for
  its `tool_use_id`. Anything unknown counts as blocking, so an older hub's cards stay put.
- `recededCards` marks a moved-past suggestion `receded` / `superseded` only when it is non-blocking. A blocking one is
  marked **`held`** instead.
- `leavesDock()` is true only for `receded` / `superseded`. ChatView's dock stack, the Assistant action bar and the strip
  all filter with it.
- A held card keeps its full-strength row (recommended option still filled) and adds "The agent is still waiting on
  this. It can't go on until you pick." as `role=status`.
- Sends the computer refused (`outbox.state === "failed"`, e.g. `dialog_open`) no longer count as moving past a card.
  Before this round they did.
- Permission, plan and approval cards and checks still never recede or hold; they are never suggestions.

**Server field `Interaction.NoWait` (`no_wait`)**, additive and `omitempty`:
- `proto/interaction.go`: new field, with a comment.
- `assistant/ask_later.go` (`askLaterStart`): `ix.NoWait = true` for `ask_user` with `wait: false`.
- `node/codexask.go`: `ix.NoWait = ask.Async` for Codex async asks.
- No change to how the hub stores or relays interactions: the field rides the existing struct.

## B. `from_session`, scoped to the session tree

What the node records (additive, `omitempty`):
- `proto.Item.FromSession` (`from_session`): the sender's session id from Claude Code's envelope
  `<cross-session-message from-session="…">`. Accepted characters are `[A-Za-z0-9_-]{1,80}`, the same set
  `node/claudepeer.go` documents.
- It is set by `transcript/peer.go` (`peerItem`, covering the idle-session peer origin and mid-turn absorbed queued
  commands, plus the new `CrossSessionID`) and `transcript/user_text.go` (a typed cross-session line). Persona's own
  inbox messages (`PersonaPeer`) never get it.
- `conversationlog/items.go` keeps it bounded (128 bytes) when an oversized item is cut to a skeleton.

What the web does (user's scope: folder model, descendants only):
- The field passes through `Item.from_session` → `UserMessage.fromSession` (`lib/turns.ts`), and `lib/feed-cache.ts`
  validates it as a string.
- `lib/reply-source.ts` `isDescendant` walks up the store's sessions using the hub's parent precedence
  (`parent_agent_id`, `parent_session_id` + `parent_machine_id`, `parent_thread_id`, `folded_under` +
  `folded_under_machine_id`, mirroring `sessiontree/projection.go directLiveParentKey`). The walk is capped at depth
  32, so a stale cycle cannot hang it.
- A source line (and its link) appears **only** when the report comes from a descendant of the reply owner:
  - a peer with `from_session`: the session must be a known descendant;
  - an older peer without it: matched by name among descendants only (exactly one links, two show without a link);
  - a relayed conversation: must be a descendant;
  - a task notice: only for a task this conversation opened (`todo.origin === sid`).
- **Siblings, ancestors, unknown sessions and peers elsewhere get no line and no link**, so today's display is unchanged.
  No sibling links were added anywhere. The @ panel and the user's @ session pill are untouched.
- Message grouping (C) uses `from_session` only as a grouping key, so two agents with the same name stay apart. That is
  not a link.

## C. Message grouping

- `web/src/lib/message-groups.ts`:
  - `messageAuthor` identifies who sent a message. For a peer it uses `from_session`, falling back to the name; for a
    source block, its `sourceKey`. The owner gets `"owner"`; anything else counts as no agent.
  - `messageGroups(lines)` marks a message `continued` when the same agent's previous message is directly above and
    within `GROUP_WINDOW_MS` (3 minutes). It marks `separator` where another agent's run follows straight on.
  - The owner's words, notices, compactions, errors and folded rounds all end a run.
- `web/src/views/chat/message-group-context.tsx` provides the context and `GroupSeparator` (a hairline `<hr>` with an
  aria-label).
- `PeerMessage` (`Messages.tsx`) hides a continued message's "From …" header but keeps the sender in its aria-label.
  `SourceMessage` hides a continued message's `@label`, on top of its existing `continuedSource` rule.
- ChatView computes the marks with one `useMemo` over the `lines` it already renders and wraps the existing providers.
  Messages drawn elsewhere (earlier stretches, panels) keep every header.
- **Merge with feat/chat-rich-blocks (1cbd8478de):**
  - `Lines.tsx`: untouched.
  - `SegmentView.tsx`: +2 lines from round one (an import and `<ReplyExtras>`), no change this round.
  - `ChatView.tsx`: +41/−4 overall, all of it hook lines near `stacked`, two import lines, and provider wrappers around
    the existing row loops. The loops' bodies are unchanged, so the `unreadAfter` prop and `UnreadDivider` insertions
    should merge without conflict.
- The agent's own replies have no per-reply header in this UI, so there is nothing of theirs to merge. Grouping applies
  to messages other agents send in, which is where repeated headers actually appear.

## Unchanged from round one

Inline one-tap options (`InlineChoices.tsx`), the pending and pinned strip (`PendingPinnedStrip.tsx`, `STRIP_LIST_MAX`),
and the i18n and startup catalog entries. Details are in docs/web/web.md.

## Files

Server (all additive):
- `server/internal/proto/item.go`: `Item.FromSession`
- `server/internal/proto/interaction.go`: `Interaction.NoWait`
- `server/internal/transcript/peer.go`: `crossSessionRe`, `CrossSessionID`, set in `peerItem`
- `server/internal/transcript/user_text.go`: set on a typed cross-session line
- `server/internal/conversationlog/items.go`: bounded copy on a skeleton
- `server/internal/assistant/ask_later.go`: `NoWait` on wait-false cards
- `server/internal/node/codexask.go`: `NoWait` on async asks
- Tests: `server/internal/transcript/peer_from_session_test.go` (new), `assistant/ask_later_test.go` and
  `node/codexask_test.go` (assertions added)

Web, modified: `ChatView.tsx`, `SegmentView.tsx`, `Messages.tsx`, `SourceMessage.tsx`, `dock.ts`, `lib/types.ts`,
`lib/turns.ts`, `lib/feed-cache.ts`, `i18n/startup-namespaces.json`, `locales/*/chat-messages.json`.

Web, new:
- `lib/suggestion-cards.ts`, `lib/reply-source.ts`, `lib/pending-strip.ts`, `lib/message-groups.ts`, each with a test
- `views/chat/InlineChoices.tsx`, `ReplySourceLine.tsx`, `PendingPinnedStrip.tsx`, each with a test
- `views/chat/ReplyExtras.tsx`, `suggestion-context.ts`, `message-group-context.tsx`, `message-groups.render.test.tsx`
- `locales/{en,zh-Hans,ja}/chat-choices.json`, `chat-pendingstrip.json`, `chat-replysource.json`

Docs:
- `docs/web/web.md`: "Inline options and soft recede" (held vs receded, and the findings), "Source line on replies"
  (tree scope), "Message groups" (new), "Pending and pinned strip".
- `docs/protocol/protocol.md`: `from_session` (provenance, not a link) and `no_wait`, together with the
  chat-message-vs-question facts.

Do-not-edit paths: none touched (`sessiontree/**`, `session_tree*`, `web/src/modules/session-tree/**` were only read).

## Checks (after the last change)

| Command | Result |
|-|-|
| `gofmt -l` on proto, transcript, conversationlog, assistant, node | empty |
| `go build ./...` | ok |
| `go build -tags persona_core_only ./...` | ok |
| `go vet` on proto, transcript, conversationlog, assistant, node | ok |
| `go test ./internal/proto/... ./internal/transcript/... ./internal/conversationlog/... ./internal/assistant/... ./internal/node/... ./internal/depguard/...` | ok. This includes the new `TestPeerMessageFromSession` and `TestCrossSessionID`, plus the `NoWait` assertions in `TestAskUserNoWait…`, `TestAskUserWaitTrueStillHoldsTheTurn` and `TestCodexCardsListed`. |
| `go test ./internal/archguard/...` | FAIL: `TestCentralListsTakeNoNewName`, `TestDomainLayers`. **Same failures on a clean HEAD worktree.** They come from `prompts/assistant.go` and baseline notices, not from files I touched. |
| `go test ./internal/hub/...` | FAIL: `TestBroadcastTypes`, `TestEveryExtensionRouteIsBounded` (the session-tree routes from the other agent's work). **Same failures on a clean HEAD worktree.** I touched no hub code. |
| DB-backed Go tests | None of the touched packages' tests needed Postgres. Nothing skipped for that reason that I could see. |
| `npm run typecheck` | ok |
| `eslint` (default and modules config) on all 26 changed or new web files | ok |
| `vitest run src/views/chat src/lib src/i18n` | 12069 passed, 16 failed. **The same 16 fail on clean HEAD.** That set runs 12013 tests on HEAD, so this branch adds 56, all passing. |
| `npm run build` | ok. `startup-preload: … ja 481,531 B; 6,696 B left under FIRST_SCREEN_BUDGET`. HEAD has 9,222 B left, so the cost is **+2,526 B**. |
| `python3 scripts/privacy_check.py` | clean |
| `scripts/test/test_doc_paths.py` | 11 failures, the same as HEAD. The only diff is the print order of a Python set in one assertion message. |
| `scripts/test/test_doc_sections.py` | 1 failure, the same as HEAD |

**Workers:** one read-only Explore sub-agent traced the send-vs-question paths for A. Verdict: accepted after I
spot-checked its key citations (listed above). No other workers were used.

## Screenshots

`screenshots-chat-interactions/` (untracked), retaken: `{desktop,phone}-{light,dark}.png` with the strip opened, and
`…-collapsed.png`. They now show:
- the receded card (non-blocking, "You moved on");
- the **held** card (blocking: full strength, "still waiting" line, and still in the strip's Pending count, which is 4);
- the source line for a grandchild (reviewer, under worker, under lead);
- message groups (a continued peer with no header, and a separator before the next agent).

As in round one, the showcase used the real components with mocked store data, ran from the gitignored
`web/test-results/`, and is deleted. Chromium needed `libgbm` + `libwayland-server` extracted to `/tmp` for the run;
they are removed.

## Not verified

- An end-to-end run against a live hub and node: a real Claude peer envelope carrying `from-session`, and a real
  `dialog_open` refusal leaving a held card. Both are covered by unit and parser tests, not live.
- `npm run build:core-only` / `test:core-only`. The new web code is core and imports no module, but I didn't run these.
- Hub-side counts (`pending_interactions`, push badges) still count receded cards, as in round one.

## Open questions

1. **"Set from_session only for descendants" on the server.** The transcript parser runs on the node, which cannot
   see the session tree. Items reach the apps through the hub's item paths (`withInjected` call sites in `http.go`,
   `machine.go`, `session_navigation.go`) without passing through a manager. Stripping the field there would put
   session-tree business logic in the hub, which the architecture rules forbid. The tree code also lives in the paths
   I may not edit. So the field is set as provenance (what the envelope says), and the descendants-only rule is
   enforced where the field becomes a link (`isDescendant` in the web, with tests).
   If the user wants the wire itself filtered, the smallest change is in the manager/session-tree owner: expose a
   `descendantOf(mid, sid)` check and have the item path drop `from_session` otherwise. That needs the session-tree
   agent's change plus a hub-route decision.
2. **Hub counts vs. receded** (unchanged): should the manager compute recede, so badges agree with the dock?
3. **Held cards and the 5-minute window.** A held card stays forever, which is correct: the agent waits. Should it
   also say why, e.g. "Your message wasn't delivered: a question is open on the computer", when the user's send was
   refused with `dialog_open`? The failed bubble already says so, so I didn't duplicate it.
