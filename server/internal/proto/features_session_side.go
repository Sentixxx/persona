package proto

// FeatureSessionSide: the hub takes `side` on POST /api/v1/sessions/{mid}/{sid}/fork (#19005): a side chat of an
// Agent session that shares its context and tools and folds under it (docs/protocol/protocol.md "Side chats"). A
// computer whose node is too old for it answers 409 side_unsupported. Clients offer "Ask on the side…" only on a hub
// that lists it.
const FeatureSessionSide = "session_side"

func init() { Features = append(Features, FeatureSessionSide) }
