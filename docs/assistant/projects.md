# Projects

A Project brings together the sessions, to-dos, and Inbox items for one effort. Think of it as a folder you can use
across computers and apps. A Project can have a name, aliases, a description, and a scope describing what belongs in
it. Folder patterns, repositories, external references, and keywords are hints for future sorting. A Project can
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

Looking up or filing a session moves any filing under a known computer alias to the canonical computer ID. If
several filings exist, a locked filing takes precedence. Among filings with the same lock status, the newest
wins. An existing canonical filing breaks timestamp ties, followed by the first stored key in lexical order. The
manager keeps the superseded filings in the assignment history.

Project statuses are `active`, `paused`, `archived`, and `merged`. Archiving preserves the Project and its membership.
The merged status records a target Project for future use. Membership stays where it was filed.

## Initial import

On the manager's first start with this version, it copies Projects from session routing. Disabled routing projects
start as paused. Each copied Project retains its name, description, leading direction, execution pool, and
machine-specific folder signals. A routing ID that already meets the Project ID rules stays the same. Other legacy
IDs get a valid, unique slug and keep the original ID as an alias.

The newest legacy entry for a session wins across known computer aliases, with the canonical computer ID breaking
ties. A removal leaves no imported filing. A filing to a direction that matches exactly one copied Project becomes
a locked membership. An explicit choice to keep the session standalone becomes a locked hold-out. A direction
filing without exactly one eligible match stays in the original settings.

The import preserves existing Projects and filing decisions. It commits the snapshot, completion marker, and the
reason for each routing project it could not copy together. Legacy routing and direction edits made after that
commit continue to apply to their original settings. Older versions can still use those settings.

## Availability

The first phase includes [the manager HTTP API](../protocol/protocol.md#project-api) for defining Projects and
filing items manually. Automatic sorting, client pages, and use of Project membership in session routing are planned
for later phases.
