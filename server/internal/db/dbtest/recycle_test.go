package dbtest

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// recycleRun is a run's database with a template migrated as a test package's would be, and a recycler of the test's own.
type recycleRun struct {
	own      string
	template string
	admin    *pgx.Conn
	ctx      context.Context
}

// templateSchema stands for the migrations: a table the template has rows in (the migration records), tables with a
// serial and an identity column and a foreign key, a sequence of its own, an enum, a view and a function.
const templateSchema = `
	CREATE TABLE kept (v text PRIMARY KEY);
	INSERT INTO kept VALUES ('one'), ('two');
	CREATE TABLE parent (id serial PRIMARY KEY, v text);
	CREATE TABLE child (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, parent int REFERENCES parent);
	CREATE SEQUENCE loose;
	CREATE TYPE mood AS ENUM ('calm');
	CREATE VIEW parents AS SELECT * FROM parent;
	CREATE FUNCTION twice(int) RETURNS int LANGUAGE sql AS 'SELECT $1 * 2';`

func newRecycleRun(t *testing.T) *recycleRun {
	t.Helper()
	base := os.Getenv(Env)
	if base == "" {
		t.Skip(Env + " not set")
	}
	saved := bin
	bin = newRecycler()
	t.Cleanup(func() { bin = saved })
	ctx := context.Background()
	own, done, err := Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(done)
	tpl, err := Template(ctx, own)
	if err != nil {
		t.Fatal(err)
	}
	c, err := pgx.Connect(ctx, tpl)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, templateSchema); err != nil {
		t.Fatal(err)
	}
	_ = c.Close(ctx)
	admin, err := pgx.Connect(ctx, own)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	return &recycleRun{own: own, template: databaseOf(tpl), admin: admin, ctx: ctx}
}

// copy takes a database from Copy and says which one it is.
func (r *recycleRun) copy(t *testing.T) (string, uint32) {
	t.Helper()
	u, err := Copy(r.ctx, r.own, r.template)
	if err != nil {
		t.Fatal(err)
	}
	if !IsScratch(u) {
		t.Fatalf("%s is not named as a test's own database", u)
	}
	return u, r.oid(t, databaseOf(u))
}

func (r *recycleRun) oid(t *testing.T, name string) uint32 {
	t.Helper()
	var oid uint32
	if err := r.admin.QueryRow(r.ctx, `SELECT coalesce(max(oid), 0) FROM pg_database WHERE datname = $1`, name).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	return oid
}

func (r *recycleRun) exists(t *testing.T, oid uint32) bool {
	t.Helper()
	var n int
	if err := r.admin.QueryRow(r.ctx, `SELECT count(*) FROM pg_database WHERE oid = $1`, oid).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// scratches counts the test databases next to the run's.
func (r *recycleRun) scratches(t *testing.T) int {
	t.Helper()
	var n int
	if err := r.admin.QueryRow(r.ctx, `SELECT count(*) FROM pg_database WHERE starts_with(datname, $1)`,
		databaseOf(r.own)+"_t_").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (r *recycleRun) exec(t *testing.T, u string, sql string) {
	t.Helper()
	c, err := pgx.Connect(r.ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(r.ctx)
	if _, err := c.Exec(r.ctx, sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (r *recycleRun) value(t *testing.T, u string, sql string) string {
	t.Helper()
	c, err := pgx.Connect(r.ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(r.ctx)
	var v string
	if err := c.QueryRow(r.ctx, sql).Scan(&v); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return v
}

// A database a test filled and left with a session open comes back to the next test as a fresh copy of the template
// would be: empty but for the template's rows, every sequence where it started, under a new name; the session that was
// left open is closed, and the old name reaches nothing.
func TestAReturnedDatabaseComesBackAsAFreshCopy(t *testing.T) {
	r := newRecycleRun(t)
	a, oid := r.copy(t)
	r.exec(t, a, `INSERT INTO parent (v) SELECT 'p' || i FROM generate_series(1, 50) i;
		INSERT INTO child (parent) SELECT id FROM parent;
		SELECT nextval('loose') FROM generate_series(1, 7);
		CREATE TEMP TABLE scratch (x int); INSERT INTO scratch VALUES (1);
		INSERT INTO parent (v) VALUES ('emptied by hand'); DELETE FROM parent WHERE v = 'emptied by hand'`)
	leaked, err := pgx.Connect(r.ctx, a) // a pool the test never closed
	if err != nil {
		t.Fatal(err)
	}
	defer leaked.Close(context.Background())
	if _, err := leaked.Exec(r.ctx, `CREATE TEMP TABLE mine (x int)`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := Return(r.ctx, r.own, a); err != nil {
		t.Fatalf("refused: %v", err)
	}
	t.Logf("returned in %v", time.Since(start))
	if _, err := leaked.Exec(r.ctx, `SELECT 1`); err == nil {
		t.Fatal("the session left open still works")
	}
	if c, err := pgx.Connect(r.ctx, a); err == nil {
		_ = c.Close(r.ctx)
		t.Fatal("the old name still reaches the database")
	}
	b, again := r.copy(t)
	if again != oid || b == a {
		t.Fatalf("not recycled: %s (%d), was %s (%d)", b, again, a, oid)
	}
	for _, c := range []struct{ sql, want string }{
		{`SELECT count(*)::text FROM parent`, "0"},
		{`SELECT count(*)::text FROM child`, "0"},
		{`SELECT string_agg(v, ',' ORDER BY v) FROM kept`, "one,two"},
		{`SELECT nextval('loose')::text`, "1"},
		{`INSERT INTO parent (v) VALUES ('x') RETURNING id::text`, "1"},
		{`INSERT INTO child (parent) VALUES (1) RETURNING id::text`, "1"},
		{`SELECT count(*)::text FROM pg_class WHERE relpersistence = 't'`, "0"},
		{`SELECT current_setting('synchronous_commit')`, "off"},
	} {
		if got := r.value(t, b, c.sql); got != c.want {
			t.Errorf("%s: %s, want %s", c.sql, got, c.want)
		}
	}
	if err := Return(r.ctx, r.own, b); err != nil {
		t.Fatalf("refused the second time: %v", err)
	}
	if recycled, refused := bin.counts(); recycled != 1 || refused != 0 {
		t.Fatalf("recycled %d, refused %d", recycled, refused)
	}
}

// inDatabase runs sql (with %I for the database's name) on the database the session is connected to.
func inDatabase(sql string) string {
	return `DO $$ BEGIN EXECUTE format('` + strings.ReplaceAll(sql, "'", "''") + `', current_database()); END $$`
}

// A database whose structure, settings or template rows a test changed is not what a fresh copy is: the check Return
// makes says how it differs. Each change is made in a transaction the check reads in and that is rolled back after, so
// that checking these drops no database (each drop is a checkpoint of the whole server, #19462); the database comes
// back unchanged and is handed on at the end. A change undone in full leaves the catalogs as they were and passes: what
// the check compares is what is there, not what happened, which is why a test that changes the structure on purpose
// asks for a new database.
func TestAChangedDatabaseIsNotAFreshCopy(t *testing.T) {
	r := newRecycleRun(t)
	u, oid := r.copy(t)
	bin.mu.Lock()
	want := bin.shapes[r.template]
	bin.mu.Unlock()
	if want == nil {
		t.Fatal("no fresh copy's shape was read")
	}
	conn, err := pgx.Connect(r.ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, sql, says string }{
		{"a table", `CREATE TABLE extra (x int)`, "catalog"},
		{"a column", `ALTER TABLE parent ADD COLUMN w int`, "catalog"},
		{"a dropped column", `ALTER TABLE parent DROP COLUMN v CASCADE`, "catalog"},
		{"a table renamed", `ALTER TABLE child RENAME TO children`, "catalog"},
		{"an index", `CREATE INDEX ON parent (v)`, "catalog"},
		{"a constraint", `ALTER TABLE parent ADD CONSTRAINT short CHECK (length(v) < 5)`, "catalog"},
		{"a constraint added and dropped", `ALTER TABLE parent ADD CONSTRAINT short CHECK (length(v) < 5);
			ALTER TABLE parent DROP CONSTRAINT short`, ""},
		{"a trigger added and dropped", `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NULL; END';
			CREATE TRIGGER refuse BEFORE INSERT ON parent FOR EACH ROW EXECUTE FUNCTION refuse();
			DROP TRIGGER refuse ON parent; DROP FUNCTION refuse()`, ""},
		{"a function", `CREATE OR REPLACE FUNCTION twice(int) RETURNS int LANGUAGE sql AS 'SELECT $1 * 3'`, "catalog"},
		{"a view", `CREATE OR REPLACE VIEW parents AS SELECT * FROM parent WHERE id > 0`, "catalog"},
		{"an enum value", `ALTER TYPE mood ADD VALUE 'glad'`, "catalog"},
		{"a type", `CREATE TYPE pair AS (a int, b int)`, "catalog"},
		{"a sequence", `ALTER SEQUENCE loose INCREMENT 2`, "catalog"},
		{"row security", `ALTER TABLE parent ENABLE ROW LEVEL SECURITY`, "catalog"},
		{"a policy", `CREATE POLICY mine ON parent USING (true)`, "catalog"},
		{"a privilege", `GRANT SELECT ON parent TO PUBLIC`, "catalog"},
		{"a comment", `COMMENT ON TABLE parent IS 'changed'`, "catalog"},
		{"a schema", `CREATE SCHEMA other`, "catalog"},
		{"an extension", `CREATE EXTENSION IF NOT EXISTS pgcrypto`, "catalog"},
		{"a large object", `SELECT lo_create(0)`, "catalog"},
		{"a database setting", inDatabase(`ALTER DATABASE %I SET work_mem = '8MB'`), "database"},
		{"a connection limit", inDatabase(`ALTER DATABASE %I CONNECTION LIMIT 50`), "database"},
		{"a template row changed", `UPDATE kept SET v = 'three' WHERE v = 'two'`, "table public.kept"},
		{"a template row removed", `DELETE FROM kept WHERE v = 'one'`, "table public.kept"},
		{"a template row added", `INSERT INTO kept VALUES ('three')`, "table public.kept"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx, err := conn.Begin(r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(r.ctx) }()
			if _, err := tx.Exec(r.ctx, c.sql); err != nil {
				var pe *pgconn.PgError
				if c.name == "an extension" && errors.As(err, &pe) && (pe.Code == "58P01" || pe.Code == "0A000" || pe.Code == "42501") {
					t.Skipf("no extension to create: %v", err)
				}
				t.Fatalf("%s: %v", c.sql, err)
			}
			err = resetOn(r.ctx, tx.Conn(), want)
			switch {
			case c.says == "" && err != nil: // undone in full
				t.Fatalf("found different: %v", err)
			case c.says != "" && err == nil:
				t.Fatal("found the same as a fresh copy")
			case c.says != "" && !strings.Contains(err.Error(), c.says):
				t.Errorf("found different for %v, want something about %q", err, c.says)
			}
		})
	}
	_ = conn.Close(r.ctx)
	if err := Return(r.ctx, r.own, u); err != nil {
		t.Fatalf("refused after every change was rolled back: %v", err)
	}
	if _, again := r.copy(t); again != oid {
		t.Fatalf("the database was not handed on: %d, was %d", again, oid)
	}
}

// End to end, a database a test changed is refused when it is given back, and dropped; the next test gets a new copy,
// which, given back unchanged, waits for the next one. One change of the catalogs and one of the database's settings:
// each drop is a checkpoint of the whole server, and the check itself has the test above.
func TestAChangedDatabaseIsRefused(t *testing.T) {
	r := newRecycleRun(t)
	for _, c := range []struct{ name, sql, says string }{
		{"a column", `ALTER TABLE parent ADD COLUMN w int`, "catalog"},
		{"a database setting", inDatabase(`ALTER DATABASE %I SET work_mem = '8MB'`), "database"},
	} {
		t.Run(c.name, func(t *testing.T) {
			u, oid := r.copy(t)
			r.exec(t, u, c.sql)
			err := Return(r.ctx, r.own, u)
			if err == nil {
				t.Fatal("handed on")
			}
			if !strings.Contains(err.Error(), c.says) {
				t.Errorf("refused for %v, want something about %q", err, c.says)
			}
			if r.exists(t, oid) {
				t.Fatal("refused but not dropped")
			}
			fresh, again := r.copy(t)
			if again == oid {
				t.Fatal("the refused database came back")
			}
			if err := Return(r.ctx, r.own, fresh); err != nil {
				t.Fatalf("an unchanged copy refused: %v", err)
			}
			if n := r.scratches(t); n > maxWaiting {
				t.Fatalf("%d test databases left between tests", n)
			}
		})
	}
}

// One database at most waits between tests: two given back at once leave one, which the next test gets, and none of
// them keeps a connection. Return refuses a database Copy never gave.
func TestOneDatabaseWaits(t *testing.T) {
	r := newRecycleRun(t)
	a, oidA := r.copy(t)
	b, oidB := r.copy(t)
	if oidA == oidB {
		t.Fatal("two tests share a database")
	}
	if err := Return(r.ctx, r.own, a); err != nil {
		t.Fatal(err)
	}
	if err := Return(r.ctx, r.own, b); err != nil {
		t.Fatal(err)
	}
	if n := r.scratches(t); n != 1 {
		t.Fatalf("%d test databases left, want the one waiting", n)
	}
	var conns int
	if err := r.admin.QueryRow(r.ctx, `SELECT count(*) FROM pg_stat_activity WHERE starts_with(datname, $1)`,
		databaseOf(r.own)+"_t_").Scan(&conns); err != nil {
		t.Fatal(err)
	}
	if conns != 0 {
		t.Fatalf("%d connections to the database waiting", conns)
	}
	if _, oid := r.copy(t); oid != oidA || r.exists(t, oidB) {
		t.Fatalf("got %d, want the first one (%d); the second is there: %v", oid, oidA, r.exists(t, oidB))
	}
	if err := Return(r.ctx, r.own, a); err == nil {
		t.Fatal("a database given back twice was taken")
	}
}
