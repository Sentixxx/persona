package projection

// InboxTerminal holds the durable task and item facts needed for settlement.
// It is a read snapshot; zero facts never authorize an archive.
type InboxTerminal struct {
	done, cancelled, failed, reopened         bool
	confirmed, open, ownerUnarchived, settled bool
	replyOwed, inflight, otherOpen            bool
}

func TerminalTask(done, cancelled, failed, reopened bool) InboxTerminal {
	return InboxTerminal{done: done, cancelled: cancelled, failed: failed, reopened: reopened}
}
func (f InboxTerminal) WithItem(confirmed, open, ownerUnarchived, settled bool) InboxTerminal {
	f.confirmed, f.open, f.ownerUnarchived, f.settled = confirmed, open, ownerUnarchived, settled
	return f
}
func (f InboxTerminal) WithPending(replyOwed, inflight, otherOpen bool) InboxTerminal {
	f.replyOwed, f.inflight, f.otherOpen = replyOwed, inflight, otherOpen
	return f
}

// InboxTerminalDecision is keep, defer, or archive. Its zero is keep.
type InboxTerminalDecision struct{ decision uint8 }

func (d InboxTerminalDecision) Archives() bool { return d.decision == 2 }
func (d InboxTerminalDecision) Deferred() bool { return d.decision == 1 }

// DecideInboxTerminal is pure. Only confirmed links can settle an item. Owner
// reopen/unarchive and prior terminal receipts are sticky. Transient holds leave
// no terminal receipt, so a later replay can reconsider them.
func DecideInboxTerminal(f InboxTerminal) InboxTerminalDecision {
	if !f.confirmed || !f.done || f.cancelled || f.failed || f.reopened || !f.open || f.ownerUnarchived || f.settled {
		return InboxTerminalDecision{}
	}
	if f.replyOwed || f.inflight || f.otherOpen {
		return InboxTerminalDecision{decision: 1}
	}
	return InboxTerminalDecision{decision: 2}
}
