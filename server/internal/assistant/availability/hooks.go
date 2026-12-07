package availability

import "time"

// WaitTimes is the earliest waiting message and the round end seen for it.
func (c *Component) WaitTimes(machine, session string) (at, ended time.Time) {
	b := &c.avail
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.waits[[2]string{machine, session}]
	return w.at, w.ended
}

// WaitsOpen is the number of messages still awaiting replies, for integration tests.
func (c *Component) WaitsOpen() int32 { return c.avail.waiting.Load() }

// RoundSource reads the current round's source for an integration test.
func (c *Component) RoundSource(machine, session string) string {
	b := &c.avail
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.rounds[[2]string{machine, session}].Source
}

// SeedRound restores the round an integration test needs to observe.
func (c *Component) SeedRound(machine, session, source string, at time.Time) {
	b := &c.avail
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	b.rounds[[2]string{machine, session}] = AvailRound{Source: source, Started: at}
}
