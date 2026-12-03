# Projects

A Project brings together the sessions, to-dos, and Inbox items for one effort. Think of it as a folder you can use
across computers and apps. A Project can have a name, aliases, a description, and a scope describing what belongs in
it. Shared rules can file items automatically using folder patterns, repositories, keywords, and source channels. A Project can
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
An automatic filing also requires the current ruleset and target Project revisions. The manager checks these conditions
in the transaction that records membership and history. Existing locked memberships survive status changes.
The merged status records a target for future use.

## Automatic sorting

The owner manages one ordered list of rules across all Projects. Each rule names a target Project and the kinds of item
it applies to. Lower priority numbers run first. Priorities are unique, and every rule needs at least one condition.
Each populated condition must match. Within a condition, any listed value can match.

| Condition | What the rule checks |
| --- | --- |
| Folder | A session's working folder on the named computer, or on any computer with `*`. Patterns use session routing's matching, including both names of a linked home directory. |
| Repository | A session's repository root or saved Git remote, or a to-do's repository. SSH and HTTPS forms of the same remote match. A failed lookup keeps the remote last seen for that checkout. A confirmed missing origin clears it. |
| Keywords | Whole words or phrases in the item's title or summary, ignoring case. |
| Source channel | An Inbox source or the item's own stored external reference, such as a GitHub repository or pull request, Feishu chat, mail sender, or subscription. |

A locked owner or imported decision stays as recorded, including a hold-out. For unlocked items, the manager reads the
item's own saved attributes and uses the first enabled rule that matches and targets an active Project. An assignment
records source `rule`, the rule ID, and the conditions that matched. With no match, an existing unlocked filing becomes
`unassigned`. An item with no filing stays without one. If the item has no saved attributes, the manager keeps its current
filing until it can evaluate those attributes. Repeating a decision preserves its timestamp and history.

Sorting runs in the background when sessions publish, to-dos change, and Inbox items are saved or triaged. Rule edits
and Project status changes trigger a scan of unlocked subjects in batches. An identical rule update keeps the current
ruleset revision and leaves the scan queue as it was. The owner can preview a rule decision using
an existing item or sample attributes. The preview shows each rule checked through the first match. The conflicts view
warns about inactive targets and rules whose matches are covered by an earlier enabled rule.

### Effective Projects

A session uses its own assigned Project first. Otherwise, it uses the nearest ancestor with an assigned Project, then
the filing of its linked to-do. An owner hold-out keeps the item outside Projects and stops descendants from inheriting
through it. An Inbox item can also use its linked to-do's Project when it has no filing or hold-out of its own. If several to-dos link to an
Inbox item and it has no explicit to-do parent, the manager uses the first linked ID in lexical order. Effective
Projects are resolved on read, so an ancestor or to-do can change the result immediately. The read reports whether the
Project came from the item itself, an ancestor, or a to-do, or records that the item was held out. The member and
Unsorted lists continue to page stored filings.

Agents' web session views group by effective Project ID and put sessions without one under Unsorted. Session routing
uses the effective Project's Master direction while that direction is active. It checks explicit owner direction
filings first and continues to the remaining routing steps if the Project Master has ended.

On upgrade, the manager migrates existing external Project bindings and Project signals in one transaction.
Bindings become source-channel rules that retain their provider, account or GitHub instance, container, and item
scope. The original binding records remain available to read. The migration places the binding rules before
the migrated folder, repository, keyword, and external-reference rules. Folder rules apply to sessions, repository
rules to sessions and to-dos, and keyword rules to to-dos and Inbox items. External references retain their saved
scope. The old signals remain readable for one release. The migration deletes stored `parent_inherit` and `todo_link`
filings and records a history event for each.

## Initial import

On the manager's first start with this version, it copies Projects from session routing. Disabled routing projects
start as paused. Each copied Project retains its name, description, leading direction, execution pool, and
machine-specific folder rules. A routing ID that already meets the Project ID rules stays the same. Other legacy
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

- Removing the last configured entry for a computer that remains reachable through the mesh can leave old
  filings under the former ID. Resolving those historical keys by the verified UID still requires a configured entry.

## Availability

Use [the manager HTTP API](../protocol/protocol.md#project-api) to define Projects, file items manually, and
read filing decisions, and manage sorting rules. The web Agents views show session membership. Automatic sorting makes
no model calls.
