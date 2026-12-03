# Projects

A Project gives one effort a place in Assistant. It can have a name, aliases, a description, a scope, and a link to a
knowledge base page. Open the Project to talk with its manager or browse the sessions, to-dos, and Inbox items that
belong there.

## The project tree

The main Assistant conversation is the root. Projects are its children. A Project can have sub-projects, ordinary
sessions, or workers, and each sub-project can have its own manager. The same [session tree](session-tree.md) holds
every level. Each move and each new level must fit the parent’s depth limit. The default limit is three levels below
the root, with a hard limit of sixteen.

Creating a project also creates its manager identity, named after the project. If the owner had already selected a
Project Master, the project uses that direction. A manager belongs to one project. Archiving or merging the project
ends its manager direction and keeps its history. Its open supervision assignments go to the active parent project’s
manager, the General Master, or Main, in that order. New internal cards use the handoff destination even if the
manager has yet to finish saving the reassignment. The manager starts only when the owner opens it, sends a
message, or a worker reports to it. Private app-only permission cards leave the manager dormant. Ordinary details
and background refreshes can read the manager’s status. After an idle period, the session tree can hibernate the
process. The next open, message, or report resumes it under the current
capacity limits. The project keeps its address and children throughout.

A project without a computer placement shows that it needs a computer. The manager can start after placement is
available. A placed manager shows Offline when its computer disconnects. Opening it requires the computer to be
reachable. Owners can open the manager from the project page and edit the project’s default execution pool and
escalation targets there.

## Filing and Unsorted

Filing a session moves its subtree below the Project. A session that has never had a tree node is registered first.
The move narrows its depth, concurrency, write, and outbound permissions to those of its new parent. Filing the session
out moves it directly under Main, where Unsorted sessions hang. To-dos and Inbox items have attachments to tree nodes.
A session’s filing record keeps its lock and history while the parent edge carries its membership. The live session
ID and the durable tree ID address the same filing. Moving a subtree across projects updates its recorded membership
and parent edge together.

An owner filing stays locked, including a choice to keep an item outside Projects. Repeating an identical filing preserves
its timestamp. A held-out session and descendants below it cannot inherit a Project through that session. A descendant can
still be filed explicitly. A held-out session can still route messages through its folder rule or the Unsorted fallback.

### Effective Projects

A session’s effective Project is the nearest project node up its parent chain. A to-do or Inbox item starts the same
lookup from its attachment. A session or Inbox item with no applicable Project can use the attachment of its linked
to-do. A held-out session or item stops that lookup.

Only the owner can read project definitions and filings through the Project API. Agents within a project can use the
manager’s agent tools for their own subtree. Reports flow up to the project manager and are kept as tree events.
For supervised work, Persona records the reported to-do updates before delivering the report. The
guardrails share the [session tree’s trust model](session-tree.md#trust-model).

Projects can be `active`, `paused`, `archived`, or `merged`. New filings and manager starts require an active Project.
Existing attachments and locks survive status changes. The merged status records the destination Project.

## Automatic sorting

One ordered ruleset covers sessions, to-dos, and Inbox items. Each rule names a project node and one or more subject
kinds. Lower priority numbers run first. A rule must have at least one condition. Every populated condition must match,
with any listed value enough to satisfy one condition.

| Condition | What the rule checks |
| --- | --- |
| Folder | A session’s working folder on the named computer, or on any computer with `*`. The matcher recognizes both names of a linked home directory. |
| Repository | A session’s repository root or saved Git remote, or a to-do’s repository. SSH and HTTPS forms of the same remote match. A failed lookup keeps the last saved remote. A confirmed missing origin clears it. |
| Keywords | Whole words or phrases in the item’s title or summary, ignoring case. |
| Source channel | An Inbox source or the item’s stored external reference, such as a repository, pull request, chat, mail sender, or subscription. |

An owner or imported lock wins. Otherwise the first enabled rule that matches and targets an active project files the
item. The manager records the rule and matched conditions. If no rule matches, an existing automatic filing clears.
Items without enough saved attributes keep their current filing until the attributes are available. Sorting uses saved
attributes and makes no model calls.

The manager sorts when sessions publish, to-dos change, or Inbox items are saved or triaged. Rule edits and project
status changes rescan unlocked items in batches. The owner can preview the rules for an item or sample attributes and
inspect warnings for inactive targets and rules covered by an earlier rule.

## Session Routing settings

Session Routing settings list projects and their manager states from the project tree. Each row links to its project
page. The web settings page saves the routing preferences without submitting projects or rules. Clients replacing projects
or rules through `PUT /api/v1/assistant/routing` send both `project_tree_revision` and `ruleset_revision` from the
latest routing config. A missing or stale revision returns HTTP 409. A project removed by an accepted replacement
is archived.

The General Master is the manager for Unsorted. For sessions outside the tree, retained routes and migrated
folder rules keep their shared match order. A standalone session can address its configured lead for internal
cards through a migrated folder rule even when that lead is absent from the live list. If enabled, the knowledge
base fallback can route a session without a tree or folder route to the sole active lead for its knowledge base
project. The General Master, then Main, handles sessions without a more specific route.

## Compatibility and upgrade

The [Project API](../protocol/protocol.md#project-api) keeps its existing Project IDs, routes, and response fields.
Projects, filings, effective memberships, and rule targets include a `node_key` when one applies. Existing clients
can still send `project_id` when filing or editing a rule. Member and Unsorted pages show recorded direct decisions.
Session tree projections also include effective membership for sessions without a direct decision.

### Initial import

On upgrade, the manager registers Main, imports project definitions parent-first, and copies session, to-do, and Inbox
filings. When a project’s saved parent exceeds the depth limit, the project remains under Main and its original
parent is shown as `pending_parent_id`. If a session subtree cannot fit or its old ID cannot be used as a tree node,
its saved filing and lock stay visible with `pending_move`. The sorter respects those locks. Startup compares a saved decision with the current attachment. An owner lock
wins over an import lock, either lock wins over an automatic filing, and a later decision wins between locks with
the same precedence. The winning decision stays visible with `pending_move` when the edge still cannot move.
The repair saves its completion marker with the filing changes.

The studio reads the legacy routing settings before activating the new routing configuration. It imports explicit
legacy routing projects and projects previously derived from folder rules and their leads. It preserves project IDs
and rule targets when projects shared a lead. One project keeps the lead and the others use their own managers.
When a lead-bound project previously opened a separate runtime, the repair uses the lead for new delivery and
records the previous runtime’s address in the tree’s history. The previous conversation keeps its transcript.
Folder order and computer, default pool, escalation targets, and report recipients carry forward. The legacy
settings remain readable for compatibility.

Project-specific metadata lives in a one-to-one table keyed by the tree node. This keeps project fields and compatibility
revisions out of ordinary session rows while committing topology and metadata together. Session-tree data supplies the
parent relationship, runtime lifecycle, and policy. Project IDs remain stable as compatibility identifiers.
