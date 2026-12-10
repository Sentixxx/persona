package proposalstore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistant/todo/proposal/proposalstore"
	"github.com/nwverse/persona/server/internal/db"
)

type unreadable struct {
	*platformtest.MemStore
	writes int
}

func (s *unreadable) TodoProposalInputs(context.Context, ...string) ([]db.TodoProposalInput, error) {
	return nil, errors.New("observations unavailable")
}
func (s *unreadable) ProposeTodo(context.Context, db.TodoProposalRow) (bool, db.FeedRow, error) {
	s.writes++
	return false, db.FeedRow{}, nil
}

// This host deliberately has no review/reopen ports: a sweep cannot invoke them.
type readHost struct{ *platformtest.FakeBase }

func (readHost) ProposalProjects() *projects.Component {
	panic("source failure must stop before placement")
}
func (readHost) ProposalTarget(context.Context, string, string) (string, string, error) {
	panic("unreadable source routed a proposal")
}
func (readHost) ProposalPublished(context.Context, db.FeedRow) {
	panic("unreadable source published a card")
}
func TestUnreadableEvidenceNeverWritesOrEscalates(t *testing.T) {
	base := platformtest.NewBase(t)
	st := &unreadable{MemStore: base.MemStore()}
	base.SetStore(st)
	if err := proposalstore.Sweep(t.Context(), readHost{base}, time.Now().UTC()); err == nil || st.writes != 0 {
		t.Fatalf("unreadable sweep: writes=%d err=%v", st.writes, err)
	}
}
