# Session-tree projection fixtures

Shared wire-level fixtures for `GET /api/v1/sessions/tree` (`hello.features` capability `session_tree`,
`docs/protocol/protocol.md` "Session tree projection"). Every client (Web, iOS, Android) renders the
server-projected `SessionTreeListResponse` without re-deriving status classification, urgency ordering,
multi-level parent depth, rollups, `kanban_column`, `auto_expand`, or `work_location`.

| Rule | Cases |
| --- | --- |
| Multi-level `herdr` hierarchy prefers direct `parent_agent_id` over flattened `folded_under` (`L0 -> L1 -> L2`), bubbles urgency and recency to the root, computes `auto_expand`, and computes full-forest `counts` regardless of `scope`. | `herdr_three_level_scope_live`, `herdr_three_level_scope_trees`, `descendant_query_matches_root` |
| Subagent folds (`parent_session_id`, `parent_thread_id`, `asking_parent_session_id`) and cross-machine `parent_machine_id` / `folded_under_machine_id` nest cleanly and rank strictly by `(sort_rank ASC, sort_at DESC)`: `needs_you (0) < error (1) < working (2) < unread (3) < idle (4) < offline (5)`. | `subagent_cross_machine_and_urgency_order_scope_all`, `view_attention_filters_only_attention_roots` |
| Offline history sessions are classified into `bucket: "history"`, excluded from `scope=live` and `view=active`, and included in `scope=all` / `view=all`. | `herdr_three_level_scope_live`, `subagent_cross_machine_and_urgency_order_scope_all`, `view_active_excludes_offline_history` |
| Persisted tree nodes carry `kanban_column`, inherited `effective_directories`, `effective_default_pool`, `directory_owner`, and locale-neutral `work_location` (`primary`, `secondary`, `none`, `custom`). | `persisted_project_kanban_directories_and_work_locations` |

## Structure

- Top-level JSON: `{"version": 1, "cases": [...]}`.
- Each case has:
  - `name`: stable snake_case case identifier.
  - `input.persisted`: `[]proto.SessionTreeNode` persisted in the assistant manager store.
  - `input.sessions`: `[]proto.Session` live fleet session rows.
  - `input.query`: `proto.SessionTreeQuery` (`scope`, `view`, `machine`, `q`, `has_directories`, `limit`).
  - `expected`: exact `proto.SessionTreeListResponse` (`{"trees": [...], "counts": {...}}`) emitted by the server.
- All data is synthetic.
- Run in Go: `TestSessionTreeSharedFixtures` in `server/internal/sessiontree/fixtures_test.go`. Swift and Kotlin tests can decode `expected` directly to verify wire decoding and rendering behavior against the exact server output.
