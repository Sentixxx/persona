# Projects

A Project gives one effort a place in Assistant. It can have a name, aliases, a description, a scope, and a link to a
knowledge base page. Open the Project to talk with its manager or browse the sessions, to-dos, and Inbox items that
belong there.

## The project tree

The main Assistant conversation is the root. Projects are its children. A Project can have sub-projects, ordinary
sessions, or workers, and each sub-project can have its own manager. The same [session tree](session-tree.md) holds
every level. Each move and each new level must fit the parent’s depth limit. The default limit is three levels below
the root, with a hard limit of sixteen.

A project node exists as soon as it is created. Its manager starts on demand when the owner opens the Project, sends
it a message, or a worker reports to it. After an idle period the session tree can hibernate the manager. The next
message or report resumes it under the current capacity limits. Starting, stopping, or resuming the manager preserves
the Project’s address and its children.

## Filing and Unsorted

Filing a session moves its subtree below the Project. A session that has never had a tree node is registered first.
The move narrows its depth, concurrency, write, and outbound permissions to those of its new parent. Filing the session
out moves it directly under Main, where Unsorted sessions hang. To-dos and Inbox items have attachments to tree nodes.
A session’s filing record keeps its lock and history while the parent edge carries its membership.

An owner filing stays locked, including a choice to keep an item outside Projects. Repeating an identical filing preserves
its timestamp. A held-out session and descendants below it cannot inherit a Project through that session. A descendant can
still be filed explicitly.

### Effective Projects

A session’s effective Project is the nearest project node up its parent chain. A to-do or Inbox item starts the same
lookup from its attachment. A session or Inbox item with no applicable Project can use the attachment of its linked
to-do. A held-out session or item stops that lookup.

Only the owner can read project definitions and filings through the Project API. Agents within a project can use the
manager’s agent tools for their own subtree. Reports flow up to the project manager and are kept as tree events. The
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

## Compatibility and upgrade

The [Project API](../protocol/protocol.md#project-api) keeps its existing Project IDs, routes, and response fields.
Projects, filings, effective memberships, and rule targets include a `node_key` when one applies. Existing clients
can still send `project_id` when filing or editing a rule. Member and Unsorted pages show recorded direct decisions.
Session tree projections also include effective membership for sessions without a direct decision.

### Initial import

On upgrade, the manager registers Main, copies the legacy project definitions to nodes under it, moves filed sessions,
and imports to-do and Inbox attachments. The previous tables and assignment history remain readable. The import records
the moves in the assignment history and commits the import marker in the same transaction. A legacy session whose
subtree cannot fit within the current depth limit stays where it is. Its old filing and the reason it could not be moved
remain in the history.

Project-specific metadata lives in a one-to-one table keyed by the tree node. This keeps project fields and compatibility
revisions out of ordinary session rows while committing topology and metadata together. Session-tree data supplies the
parent relationship, runtime lifecycle, and policy. Project IDs remain stable as compatibility identifiers.
