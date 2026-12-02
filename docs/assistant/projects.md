# Projects

A Project brings together the sessions, to-dos, and Inbox items for one effort. Think of it as a folder you can use
across computers and apps. A Project can have a name, aliases, a description, and a scope describing what belongs in
it. Folder patterns, repositories, external reference bindings, and keywords can guide automatic sorting. A Project can
also link to a direction that leads the work, an execution pool, or a page in the knowledge base.

## Membership

Each item can belong to one Project. Membership is independent of [the session tree](session-tree.md), where a parent
edge records which session started or coordinates another one. Filing a session leaves those relationships as they
are. A Project can also name a parent Project for organization. Parent and merge links must point to existing
Projects. Following either kind of link must never lead back to the same Project.

A filing decision has one of four states.

| State | Meaning |
| --- | --- |
| `assigned` | The item belongs to the named Project. |
| `suggested` | A Project has been proposed for the item. The item appears under Unsorted. |
| `unassigned` | The item has a filing record without a Project. It appears under Unsorted. |
| `held_out` | The owner chose to keep the item outside Projects. |

An owner filing is locked, including a choice to keep an item outside Projects. Only the owner can change a locked
choice. A repeated identical filing keeps the same timestamp. The manager stores a history entry when a filing
actually changes. Unsorted includes recorded suggestions and unassigned decisions. Items with no filing record
are outside that list. Only the owner can read Project definitions, members, Unsorted, or individual filings.

Looking up or filing a session resolves the computer to its canonical ID. Verified aliases also work after a
duplicate computer entry is removed. When records converge, a direct owner lock wins over an imported lock, and
either lock wins over an unlocked filing. Within each class, the newest timestamp wins at database precision.
The canonical key breaks a timestamp tie, followed by the first stored key in lexical order. The manager keeps
superseded records in the assignment history. Project member and Unsorted pages reflect the reconciled keys
after an individual lookup or write.

Project statuses are `active`, `paused`, `archived`, and `merged`. New filings require an active target Project.
An automatic filing also requires the Project revision used to match the item. The manager checks both conditions
in the transaction that records membership and history. Existing locked memberships survive status changes.
The merged status records a target for future use.

## Automatic sorting

The assistant manager evaluates these levels in order and uses the first level with eligible Projects.

| Level | Evidence | Assignment source |
| --- | --- | --- |
| L0 | A locked owner or imported filing is left as recorded, including a hold-out. | Existing source |
| L0 | A child session inherits its session tree's root membership. | `parent_inherit` |
| L0 | A session follows its open supervised to-do. An Inbox item follows assigned to-dos that name it directly or link to its ID or exact source URL. | `todo_link` |
| L0 | A session opened by a Project Master or a to-do filed under that Master direction follows the Project. | `parent_inherit` |
| L1 | An exact external reference on the subject matches an explicit binding to a Project. | `explicit_binding` |
| L1 | A session's repository root or a to-do's repository matches a repository signal. A session's folder matches a pattern on its computer, with both names of its home recognized. A to-do or Inbox title contains a whole-word keyword, ignoring case. | `rule` |

Rules rank by the Project's signal priority (higher first, default zero), then by whether the match names a
computer, then by pattern length. The best distinct Project IDs are recorded in lexical order. A single match
assigns the item. A tie leaves the item Unsorted with `candidates` for a later decision. With no match, the
sorter clears an existing unlocked filing to `unassigned` and leaves a subject with no filing record alone.
Each change stores its source and reason. Repeating the same decision preserves the timestamp and history.

Sorting runs in the background when a session is published or finishes a turn, a to-do is created or its
title, direction, links, or repositories change, and after Inbox admission and triage. A change to a to-do's
supervision, agent links, or completion rechecks its affected sessions. Every saved Inbox item can be sorted,
including items beyond the change notification's 50-item cap. Changing an external Project binding rechecks
items with the previous or current reference. Project edits recheck existing unlocked filings in pages. Updating
a root or to-do membership can also recheck subjects that inherit it. The sorter uses the manager's background
database pool.

Agents' web session views group by the assigned Project ID and put sessions without an assigned Project under
Unsorted. The computer's place label, such as a workspace or checkout name, is secondary. Session routing
uses an assigned Project's Master direction while that direction is active. It checks explicit owner direction
filings first. If the Project Master has ended, routing continues through spawn origins, folder rules, and the
remaining fallbacks. Fleet routing reads memberships in batches.

## Initial import

On the manager's first start with this version, it copies Projects from session routing. Disabled routing projects
start as paused. Each copied Project retains its name, description, leading direction, execution pool, and
machine-specific folder signals. A routing ID that already meets the Project ID rules stays the same. Other legacy
IDs get a valid, unique slug and keep the original ID as an alias.

The newest legacy entry for a session wins across known computer aliases, with the canonical computer ID breaking
ties. The manager saves each removal's original session key and time. When it later learns that keys name the
same computer, a newer removal suppresses an older imported filing. When upgrading over an earlier import, the
manager backfills retained removals dated at or before that import's completion marker. Later removals stay in
legacy settings. A filing to a direction that matches exactly one copied Project becomes a locked membership.
An explicit choice to keep the session standalone becomes a locked hold-out. A direction filing without exactly
one eligible match stays in the original settings.

The import preserves existing Projects and filing decisions. It commits the snapshot, completion marker, and the
reason for each routing project it could not copy together. Legacy routing and direction edits made after that
commit continue to apply to their original settings. Older versions can still use those settings.

## Known limitations

- If one session was linked to different open supervised to-dos under different computer IDs before alias
  discovery, the sorter uses the first matching alias. That can hide a tie between Projects.
- Moving a persisted session subtree while its computer is offline can leave descendants with memberships
  inherited from their old root until another event queues them.
- Removing the last configured entry for a computer that remains reachable through the mesh can leave old
  filings under the former ID. Resolving those historical keys by the verified UID still requires a configured entry.

## Availability

Use [the manager HTTP API](../protocol/protocol.md#project-api) to define Projects, file items manually, and
read filing decisions and candidates. The web Agents views show session membership. Automatic sorting makes
no model calls.
