package nodeproto

// SessionSide: the node's session.fork takes `side` with `text` (#19005, node/fork_side.go): a side chat of the
// session, folded under it (parent_agent_id), that knows its conversation and works in its folder with its permission
// mode, without writing to it. A node without it would make a plain branch and drop the question, so the hub refuses
// `side` to it (409 side_unsupported).
const SessionSide = "session_side_v1"

func init() { Announced = append(Announced, SessionSide) }
