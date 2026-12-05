// Package treeretry is an L2 light component that observes settled turn errors,
// computes bounded retry backoff transitions, and dispatches retries over
// platform.Base and nodegraph.Port.
//
//persona:layer application
package treeretry
