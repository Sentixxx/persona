package db

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// A manager's database is made in the same server the first time and found the next; it is a database of its own,
// migrated apart from the one it was derived from.
func TestEnsureDatabase(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	name := dbtest.Scratch(base) // under the run's name: swept with it when the run is killed (#18958)
	url, err := WithDatabase(base, name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin, err := pgx.Connect(context.Background(), base)
		if err == nil {
			_, _ = admin.Exec(context.Background(), `DROP DATABASE IF EXISTS "`+name+`" WITH (FORCE)`)
			_ = admin.Close(context.Background())
		}
	})
	if DatabaseName(url) != name || DatabaseName(base) == name {
		t.Fatalf("%s from %s", url, base)
	}
	if created, err := EnsureDatabase(ctx, url); err != nil || !created {
		t.Fatalf("first: %v %v", created, err)
	}
	if created, err := EnsureDatabase(ctx, url); err != nil || created {
		t.Fatalf("second: %v %v", created, err)
	}
	d, err := Open(ctx, url, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.PutSetting(ctx, "mgr.test", "theirs"); err != nil {
		t.Fatal(err)
	}
	other, err := Open(ctx, base, AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	var v string
	if ok, err := other.Setting(ctx, "mgr.test", &v); err != nil || ok {
		t.Fatalf("the setting is in the other database too: %v %v %q", ok, err, v)
	}
	if _, err := EnsureDatabase(ctx, "postgres://u@[fd00::20]:5432/Bad-Name"); err == nil {
		t.Fatal("a name that is not plain was accepted")
	}
	if _, err := WithDatabase("mysql://x/y", "z"); err == nil {
		t.Fatal("not postgres")
	}
}

// A server given by host= (a Unix socket) is a server too: only the database name changes, the query stays.
func TestWithDatabaseKeepsAHostOption(t *testing.T) {
	for raw, want := range map[string]string{
		"postgres:///persona?host=/var/run/postgresql":         "postgres:///other?host=/var/run/postgresql",
		"postgresql://me@/persona?host=/tmp&port=5433":         "postgresql://me@/other?host=/tmp&port=5433",
		"postgres://me:pw@db.example:6432/persona?sslmode=off": "postgres://me:pw@db.example:6432/other?sslmode=off",
	} {
		if got, err := WithDatabase(raw, "other"); err != nil || got != want {
			t.Errorf("WithDatabase(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"postgres:///persona", "postgres:/persona", "postgres:persona", "postgres:///persona?host=", "mysql:///y?host=/tmp",
		"postgres:persona?host=/tmp", "postgres:/persona?host=/tmp", "POSTGRES:///persona?host=/tmp",
		"postgres:///persona?host=/tmp&dbname=persona", "postgres://h/persona?database=persona"} {
		if got, err := WithDatabase(raw, "other"); err == nil {
			t.Errorf("WithDatabase(%q) = %q, want refused", raw, got)
		}
	}
}
