// Package hierarchy owns Persona's session tree topology, ConnParent constraint
// enforcement, node lifecycle transitions, launch/brief/event fallback storage,
// L3 tree projection queries, HTTP routes, and tree_spawn/tree_report seam tools.
// It is an L1 application component built on platform.Base and nodegraph.Port,
// registered with the assistant's kernel through Module (kernel/seam).
//
//persona:layer application
package hierarchy
