// Package inboxview holds pure Inbox list ordering helpers shared outside the assistant root package.
//
//persona:layer library
package inboxview

import (
	"cmp"
	"time"
)

// CompareListRows is the Inbox list's order: newest first, and by id among items of the same moment
// (mail and Feishu items without sub-second precision, and tests).
func CompareListRows(at1 time.Time, id1 string, at2 time.Time, id2 string) int {
	if !at1.Equal(at2) {
		if at1.After(at2) {
			return -1
		}
		return 1
	}
	return cmp.Compare(id1, id2)
}
