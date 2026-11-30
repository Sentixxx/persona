package proto

// FeatureKBStats announces GET /api/v1/kb/stats: how many entries each kind of the knowledge base lists, the size of
// its data directory with the search index apart, and the index's state (docs/assistant/knowledge.md "App API").
const FeatureKBStats = "kb_stats"

func init() { Features = append(Features, FeatureKBStats) }
