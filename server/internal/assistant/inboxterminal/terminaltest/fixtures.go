// Package terminaltest supplies confirmed-link fixtures for manager integration tests.
//
//persona:layer testkit
package terminaltest

import (
	"context"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
)

// Store retains ordinary test settings and explicitly confirmed task/Inbox links.
type Store struct {
	*platformtest.MemStore
	mu    sync.Mutex
	links []db.TaskLinkRow
}

func NewStore() *Store { return &Store{MemStore: &platformtest.MemStore{}} }
func (s *Store) Bind(task, item string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.links = append(s.links, db.TaskLinkRow{TaskID: task, ExternalRef: item, Kind: "inbox_item", State: "confirmed"})
}
func (s *Store) ConfirmedInboxTaskLinks(context.Context) ([]db.TaskLinkRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]db.TaskLinkRow{}, s.links...), nil
}

// Case preserves the existing manager-level archive/exclusion contract.
type Case struct {
	Name                                      string
	Done, Cancelled, Handled, Twin, WantFiled bool
}

func EachCase(t *testing.T, body func(*testing.T, Case)) {
	t.Helper()
	for _, c := range []Case{
		{Name: "done", Done: true, WantFiled: true},
		{Name: "cancelled", Done: true, Cancelled: true},
		{Name: "open"},
		{Name: "handled by its conversation", Done: true, Handled: true},
		{Name: "the twin's conversation has it", Done: true, Twin: true},
	} {
		t.Run(c.Name, func(t *testing.T) { body(t, c) })
	}
}
