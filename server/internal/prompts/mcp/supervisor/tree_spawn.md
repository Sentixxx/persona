Spawn a child session beneath your current session or one of its descendants in the Persona session tree. All session-tree gates are enforced in code: maximum depth, active concurrency budgets (excluding hibernated nodes), per-machine live child cap, monotonic capability attenuation (a child can never exceed its parent's write or outbound permissions), and isolated git worktree enforcement for write-enabled children with auto-commit strictly forbidden. The child agent is launched immediately using the chosen or inherited execution pool and your brief is queued for delivery once startup settles.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["title", "prompt"],
  "properties": {
    "parent_machine_id": {"type": "string"},
    "parent_session_id": {"type": "string"},
    "title": {
      "type": "string",
      "description": "Short task title for the child session"
    },
    "prompt": {
      "type": "string",
      "description": "Brief and instructions queued for delivery to the child session"
    },
    "kind": {
      "type": "string",
      "enum": ["session", "issue", "project"],
      "description": "Optional node aggregation label (defaults to session)"
    },
    "machine_id": {
      "type": "string",
      "description": "Target machine ID (defaults to parent machine or resolved pool machine)"
    },
    "pool": {
      "type": "string",
      "description": "Execution pool ID or alias (defaults to inherited ancestor default_pool)"
    },
    "launcher": {
      "type": "string",
      "description": "Optional launcher override when no execution pool specifies one"
    },
    "allow_write": {
      "type": "boolean",
      "description": "Grant write permission in an isolated git worktree (never auto-commits); requires parent allow_write"
    },
    "allow_outbound": {
      "type": "boolean",
      "description": "Grant outbound permission; requires parent allow_outbound"
    },
    "base_cwd": {
      "type": "string",
      "description": "Repository root for allocating an isolated worktree (defaults to parent workspace)"
    },
    "branch": {
      "type": "string",
      "description": "Optional branch name for an isolated worktree"
    },
    "todo_id": {
      "type": "string",
      "description": "Optional to-do ID (todo_...) to dispatch and bind to this child session via task_links; inherits the project's default pool, working directory, and machine when omitted and ensures the to-do is assigned to the project"
    },
    "max_depth": {
      "type": "integer",
      "minimum": 0,
      "description": "Optional tightened max_depth ceiling (must be <= parent)"
    },
    "max_active_children": {
      "type": "integer",
      "minimum": 0,
      "description": "Optional tightened direct active child limit (must be <= parent)"
    },
    "max_tree_active": {
      "type": "integer",
      "minimum": 0,
      "description": "Optional tightened tree-wide active limit (must be <= parent)"
    }
  }
}
```
