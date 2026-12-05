// Package references owns session-tree reference governance (@ mentions, sibling
// sharing allowlists, parent-child report authorization, and nodegraph PolicyHook
// evaluation for ActionRead/ActionMessage/ActionSpawn/ActionReport).
// It is an L1 application component built on platform.Base and nodegraph.Port,
// registered with the assistant's kernel through Module (kernel/seam).
//
//persona:layer application
package references
