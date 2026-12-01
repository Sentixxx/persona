package dbtest

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// A run's cleanup takes extra connections only out of the drop slots every run shares (#19462): with all but one slot
// held elsewhere, it drops on at most two connections. Its order is the tests' own databases and the templates, then the
// run's own, then the assistant's second.
func TestCleanupKeepsToTheDropSlots(t *testing.T) {
	base := os.Getenv(Env)
	if base == "" {
		t.Skip(Env + " not set")
	}
	ctx := context.Background()
	holder, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	// Another run's cleanup releases its slots within its deadline.
	wait, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for i := range dropSlots - 1 {
		if _, err := holder.Exec(wait, `SELECT pg_advisory_lock(`+dropSlotKey+`, $1)`, i); err != nil {
			t.Fatalf("slot %d: %v", i, err)
		}
	}
	runURL, done, err := Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	name := databaseOf(runURL)
	tpl, err := Template(ctx, runURL)
	if err != nil {
		t.Fatal(err)
	}
	order := []string{databaseOf(tpl)}
	for range 2 {
		u, err := Clone(ctx, runURL, "", Scratch(runURL))
		if err != nil {
			t.Fatal(err)
		}
		order = append(order, databaseOf(u))
	}
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	if _, err := admin.Exec(ctx, `CREATE DATABASE "`+name+`_manager"`); err != nil {
		t.Fatal(err)
	}
	order = append(order, name, name+"_manager")
	t.Cleanup(func() { // what the cleanup left
		for _, n := range order {
			drop(context.Background(), admin, n)
		}
	})
	if got := runDatabases(ctx, admin, name); !slices.Equal(got[3:], order[3:]) || len(got) != len(order) {
		t.Fatalf("cleanup order %v, want the tests' own and the template, then %v", got, order[3:])
	}
	done()
	dropWorkers.Lock()
	n := dropWorkers.n
	dropWorkers.Unlock()
	if n < 1 || n > 2 {
		t.Fatalf("dropped on %d connections with one slot free", n)
	}
	var left int
	for _, d := range order {
		var there bool
		if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, d).Scan(&there); err != nil {
			t.Fatal(err)
		}
		if there {
			left++
		}
	}
	// Under a deploy's load five drops on two connections outlast the deadline; TestOwnDatabases, with the slots free,
	// is the one that wants every database gone.
	t.Logf("%d connections; %d of %d databases left", n, left, len(order))
}
