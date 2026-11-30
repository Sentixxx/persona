# Timeline highlights contract fixtures

Shared cross-client fixtures pinning deterministic turn highlight extraction (`marks`, `origin`, and `changed_files`)
for `GET /api/v1/sessions/{mid}/{sid}/items?user_inputs=1&meta_only=1&highlights=1`.

## Sources

- `server/internal/proto/user_inputs.go` (`UserInputPosition`, `MergeHighlightMarks`)
- `server/internal/transcript/timeline_highlights.go` (`UserInputPositionsWithHighlights`)
- `docs/protocol/protocol.md` ("Chat navigation reads")

## Schema

`cases.json` holds `{ "version": 1, "cases": [...] }`. Each case supplies:

- `input.items`: ordered `proto.Item` array representing one or more exchanges.
- `input.pending_tool_use_ids` (optional): active pending interaction `tool_use_id`s from the manager.
- `input.starred_item_ids` (optional): starred `item_id`s from `assistant.starred_messages`.
- `expected.inputs`: expected `proto.UserInputPosition` list (`id`, `seq`, and optional `marks`, `origin`, `changed_files`)
  in ascending sequence order, with `marks` ordered by canonical priority:
  `needs_you` > `error` > `interrupted` > `starred` > `decision` > `delivered`.
