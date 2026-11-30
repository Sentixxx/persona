// Package inboxoffertest is inboxoffer's values for its tests: the slots of a test's candidate list.
//
//persona:layer testkit
package inboxoffertest

import "github.com/nwverse/persona/server/internal/domainkit/slot"

// Slot is place i of a test's candidate list.
func Slot(i int) slot.Slot { return slot.NewSlot(i) }
