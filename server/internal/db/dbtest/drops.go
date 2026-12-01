package dbtest

import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5"
)

// A run's cleanup drops its databases in parallel (#19462). Each DROP DATABASE waits for a checkpoint of the whole
// server: one after another, under a deploy's load (about 20 s a checkpoint on the hub machine), a run's four databases
// outlasted done's deadline and the last ones stayed. Postgres serves checkpoint requests that arrive together with one
// checkpoint, so drops sent at once take about as long as one.
//
// The extra connections come out of slots shared by every run on the server: each is an advisory lock on the configured
// database (a lock names the database it was taken in, and every run's cleanup connects to that one), held by the
// connection that took it until the drops are done. However many test binaries end at once, their cleanups add at most
// dropSlots connections; a run that gets none drops one database at a time on the connection it has.

// dropSlots is how many extra connections the cleanups of all runs on the server may hold at once.
const dropSlots = 4

// dropSlotKey is the first key of the slots' advisory locks; the second is the slot's number.
const dropSlotKey = `hashtext('persona_test_drop_slot')`

// dropWorkers is how many connections the last dropAll used; for tests.
var dropWorkers struct {
	sync.Mutex
	n int
}

// dropAll drops names (those that do not exist cost nothing), in their order as far as that goes: on admin and on one
// more connection to base for each slot it can take, at most one fewer than there are names. ctx bounds all of it; what
// it could not drop stays for a later run's sweep.
func dropAll(ctx context.Context, base string, admin *pgx.Conn, names []string) {
	slots := takeSlots(ctx, admin, len(names)-1)
	conns := []*pgx.Conn{admin}
	for range slots {
		c, err := pgx.Connect(ctx, base)
		if err != nil {
			break
		}
		conns = append(conns, c)
	}
	dropWorkers.Lock()
	dropWorkers.n = len(conns)
	dropWorkers.Unlock()
	next := make(chan string, len(names))
	for _, n := range names {
		next <- n
	}
	close(next)
	var wg sync.WaitGroup
	for _, c := range conns {
		wg.Go(func() {
			for n := range next {
				drop(ctx, c, n)
			}
		})
	}
	wg.Wait()
	for _, c := range conns[1:] {
		_ = c.Close(context.WithoutCancel(ctx))
	}
	releaseSlots(context.WithoutCancel(ctx), admin, slots)
}

// takeSlots takes up to want free slots on admin and returns their numbers.
func takeSlots(ctx context.Context, admin *pgx.Conn, want int) []int {
	var taken []int
	for i := 0; i < dropSlots && len(taken) < want; i++ {
		var ok bool
		if err := admin.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+dropSlotKey+`, $1)`, i).Scan(&ok); err != nil {
			break
		}
		if ok {
			taken = append(taken, i)
		}
	}
	return taken
}

// releaseSlots frees the slots admin took; closing admin would too.
func releaseSlots(ctx context.Context, admin *pgx.Conn, slots []int) {
	for _, i := range slots {
		_, _ = admin.Exec(ctx, `SELECT pg_advisory_unlock(`+dropSlotKey+`, $1)`, i)
	}
}
