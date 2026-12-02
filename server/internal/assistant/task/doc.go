// Package task is the Core Task Kernel's home for single-task execution and
// supervision.
//
// The manager's read, write, and MCP entry points share the lifecycle,
// execution state, and version checks in assistant/todo/state. The events
// package models lifecycle facts for the task feed and timeline. Each event
// can name one immediate cause for consumers that link related work.
//
//persona:layer core
package task
