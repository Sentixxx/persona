// Package outboundgate checks connector actions and Assistant sends (docs/server/architecture.md "Outbound gate").
// CheckAgentWrite checks the calling session's effective session-tree policy and scans
// the model-authored payload for secrets.
//
// The policy is inherited up the tree: the effective AllowOutbound of a node is the AND of its own and every
// ancestor's, so a child never regains outbound that an ancestor withholds, whatever its stored policy says (a
// reparent or a config edit cannot widen it). A session in no tree keeps today's behaviour. The gate reads the tree
// through the Lookup it is given and never writes it. Authority checks use the graph's injected clock to enforce
// delegation expiry even when a verifier allows the write.
//
//persona:layer application
package outboundgate
