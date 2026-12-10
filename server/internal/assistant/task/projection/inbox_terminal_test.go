package projection_test

import (
	"github.com/nwverse/persona/server/internal/assistant/task/projection"
	"testing"
)

func TestInboxTerminalDecision(t *testing.T) {
	cases := []struct {
		name                                                                                            string
		done, cancelled, failed, reopened, confirmed, open, unarchived, settled, reply, inflight, other bool
		archive, deferIt                                                                                bool
	}{
		{name: "done", done: true, confirmed: true, open: true, archive: true},
		{name: "open", confirmed: true, open: true},
		{name: "cancelled", done: true, cancelled: true, confirmed: true, open: true},
		{name: "failed start", done: true, failed: true, confirmed: true, open: true},
		{name: "owner reopened task", done: true, reopened: true, confirmed: true, open: true},
		{name: "suggested or rejected", done: true, open: true},
		{name: "item already archived", done: true, confirmed: true},
		{name: "owner unarchived", done: true, confirmed: true, open: true, unarchived: true},
		{name: "prior terminal receipt", done: true, confirmed: true, open: true, settled: true},
		{name: "reply owed", done: true, confirmed: true, open: true, reply: true, deferIt: true},
		{name: "in flight", done: true, confirmed: true, open: true, inflight: true, deferIt: true},
		{name: "other open task", done: true, confirmed: true, open: true, other: true, deferIt: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := projection.TerminalTask(c.done, c.cancelled, c.failed, c.reopened).WithItem(c.confirmed, c.open, c.unarchived, c.settled).WithPending(c.reply, c.inflight, c.other)
			got := projection.DecideInboxTerminal(f)
			if got.Archives() != c.archive || got.Deferred() != c.deferIt {
				t.Fatalf("archive=%v defer=%v", got.Archives(), got.Deferred())
			}
		})
	}
}
