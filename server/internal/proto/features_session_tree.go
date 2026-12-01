package proto

// FeatureSessionTree announces GET/POST/PUT /api/v1/sessions/tree*, server-computed
// SessionTreeProjection fields (status, bucket, kanban_column, sort_rank, auto_expand,
// effective directory context, work_location, single-node ancestors, todo matches),
// forest-wide counts, and the {"type":"session_tree"} WebSocket invalidation event.
const FeatureSessionTree = "session_tree"
