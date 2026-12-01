// Package spaceorder decides the order of the Agents list's spaces: a space goes by the most urgent of its running
// Agents (one that needs you, then a result nobody has seen, then one at work, then the others), the most recent space
// first among equals, then by its computer and id (docs/protocol/agent-states.md "Space order"). It is the iPhone's
// SpaceGroup.build, read off each session's five-phase view, so every client orders spaces the same.
//
//persona:layer core
package spaceorder
