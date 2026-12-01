package dbtest

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Recycling a binary's test databases (#19285). Dropping a database makes Postgres take a checkpoint of the whole server
// and wait for it, seconds on a slow disk, and a copy of a migrated template writes every page of it to the WAL: a test
// package whose tests each copied a template and dropped the copy spent more time on that than on the tests. Copy gives a
// test a database an earlier test of the binary gave back with Return instead, once Return found it the same as a fresh
// copy of the template and emptied it; one that is not is dropped, as before.
//
// What Return makes sure of, so that the next test gets what a fresh copy would give it:
//   - no session of the last test reaches it: Return closes every connection to it and renames it before it reads it, so
//     a pool the test leaked cannot connect again (it has the old name) and nothing changes it while it is checked;
//   - its structure is the template's: the rows of every catalog of the database (tables, columns, indexes, constraints,
//     sequences, functions, triggers, views and rules, types and enum values, extensions, row security policies,
//     privileges, comments, publications, large objects and the rest), but for what Postgres updates by itself as the
//     tables are used (volatile: sizes, file numbers, freeze horizons, and the statistics ANALYZE gathers);
//   - its own attributes and settings (ALTER DATABASE ... SET, a connection limit, privileges on it, its objects'
//     owners) are the template's, and no prepared transaction or subscription is left in it;
//   - its data is the template's: the tables a fresh copy has rows in (the migration records) hold the same rows, the
//     others are truncated, and every sequence is back where a fresh copy has it.
//
// A test that changes the structure on purpose asks for a new database (Clone) instead of counting on these checks.
//
// At most maxWaiting databases wait for the next test, with no connection: a run never has more databases or connections
// than its tests hold at once, as when each was dropped. The run's done drops the one waiting at the end, and a killed
// run's is swept with its other leftovers (its name is a Scratch one).

// maxWaiting is how many returned databases a test binary keeps for the next tests.
const maxWaiting = 1

// volatile are the catalog columns Postgres changes as a database is used, with no change to its structure: a TRUNCATE
// gives a table new files, VACUUM and ANALYZE update sizes and freeze horizons. A database's name and OID are its own.
var volatile = map[string][]string{
	"pg_class":    {"relfilenode", "relpages", "reltuples", "relallvisible", "relallfrozen", "relfrozenxid", "relminmxid"},
	"pg_database": {"oid", "datname", "datfrozenxid", "datminmxid"},
}

// skippedCatalogs are the catalogs left out whole: what ANALYZE gathers.
var skippedCatalogs = []string{"pg_statistic", "pg_statistic_ext_data"}

// shape is what Return compares a returned database with: a fresh copy's.
type shape struct {
	catalogs  map[string]string // each catalog of the database: a digest of its rows
	database  string            // its row in pg_database, its settings, its objects' roles, prepared transactions, subscriptions
	tables    map[string]string // each table: "" when it is empty, else a digest of its rows
	sequences map[string]string // each sequence: its last value, "" when it was never used
}

// parked is a returned database waiting for the next test that needs a copy of template.
type parked struct{ template, name string }

type recycler struct {
	mu       sync.Mutex
	query    catalogQuery
	shapes   map[string]*shape // template → a fresh copy's shape
	unread   map[string]error  // template → why its fresh copy's shape could not be read
	lent     map[string]string // database Copy handed out → its template
	waiting  []parked
	recycled int // databases Copy handed out again
	refused  int // databases Return dropped for a difference from a fresh copy, or a failure
}

// catalogQuery digests the catalogs of the database it runs in; built once from the server's catalogs.
type catalogQuery struct {
	catalogs, database string
}

var bin = newRecycler()

func newRecycler() *recycler {
	return &recycler{shapes: map[string]*shape{}, unread: map[string]error{}, lent: map[string]string{}}
}

// Copy returns the URL of a database next to own (the URL of a run's database, Main's) with template's contents for one
// test, which hands it back with Return when it ends: a database an earlier test returned, when one of template is
// waiting, under a new name, else a new Clone. Nothing may be connected to template.
func Copy(ctx context.Context, own, template string) (string, error) {
	name := Scratch(own)
	if from, ok := bin.take(template); ok {
		err := withAdmin(ctx, own, func(admin *pgx.Conn) error { return rename(ctx, admin, from, name) })
		if err == nil {
			bin.lend(name, template, true)
			return urlFor(own, name)
		}
		dropIn(ctx, own, from)
	}
	u, err := Clone(ctx, own, template, name)
	if err != nil {
		return "", err
	}
	if !bin.known(template) {
		// The first copy of a template, still as it was made: what every returned one has to be.
		sh, err := readShape(ctx, u)
		bin.know(template, sh, err)
	}
	bin.lend(name, template, false)
	return u, nil
}

// Return hands back the database u that Copy gave a test, whose sessions may still be open: it closes them, checks the
// database and empties it for the next test, or drops it. It returns why the database was dropped instead of kept: the
// difference from a fresh copy, or what failed; nil when it was kept, or dropped because another one is already waiting.
func Return(ctx context.Context, own, u string) error {
	name := databaseOf(u)
	template, want, unread, ok := bin.giveBack(name)
	if !ok {
		return fmt.Errorf("%s is not a database Copy handed out", name)
	}
	if want == nil || !bin.room() {
		dropIn(ctx, own, name)
		if want == nil {
			bin.refuse()
			return fmt.Errorf("no fresh copy of its template was read to compare it with: %v", unread)
		}
		return nil
	}
	away := Scratch(own)
	if err := withAdmin(ctx, own, func(admin *pgx.Conn) error { return rename(ctx, admin, name, away) }); err != nil {
		bin.refuse()
		dropIn(ctx, own, name)
		return fmt.Errorf("closing its sessions: %w", err)
	}
	if err := reset(ctx, own, away, want); err != nil {
		bin.refuse()
		dropIn(ctx, own, away)
		return err
	}
	if !bin.park(template, away) {
		dropIn(ctx, own, away)
	}
	return nil
}

// counts says how many databases Copy handed out again and how many Return refused.
func (r *recycler) counts() (recycled, refused int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.recycled, r.refused
}

func (r *recycler) refuse() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refused++
}

func (r *recycler) take(template string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, p := range r.waiting {
		if p.template == template {
			r.waiting = slices.Delete(r.waiting, i, i+1)
			return p.name, true
		}
	}
	return "", false
}

func (r *recycler) lend(name, template string, again bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lent[name] = template
	if again {
		r.recycled++
	}
}

func (r *recycler) known(template string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.shapes[template] != nil
}

func (r *recycler) know(template string, sh *shape, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.unread[template] = err
	} else if r.shapes[template] == nil {
		r.shapes[template] = sh
	}
}

func (r *recycler) giveBack(name string) (template string, want *shape, unread error, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	template, ok = r.lent[name]
	delete(r.lent, name)
	return template, r.shapes[template], r.unread[template], ok
}

func (r *recycler) room() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.waiting) < maxWaiting
}

func (r *recycler) park(template, name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.waiting) >= maxWaiting {
		return false
	}
	r.waiting = append(r.waiting, parked{template, name})
	return true
}

// rename closes every session connected to database from and renames it to. A session that connects again in between
// (a pool reconnecting) makes the rename fail; it is closed again, a few times.
func rename(ctx context.Context, admin *pgx.Conn, from, to string) error {
	var err error
	for range 3 {
		// With a timeout, pg_terminate_backend waits for each session to end.
		if _, err = admin.Exec(ctx, `SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity
			WHERE datname = $1 AND pid <> pg_backend_pid()`, from); err != nil {
			return err
		}
		if _, err = admin.Exec(ctx, `ALTER DATABASE `+pgx.Identifier{from}.Sanitize()+` RENAME TO `+
			pgx.Identifier{to}.Sanitize()); err == nil {
			return nil
		}
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.Code != "55006" { // object_in_use: a session connected again
			return err
		}
	}
	return err
}

// reset empties database name (renamed away from the test that had it) to want, on a connection of its own (resetOn).
func reset(ctx context.Context, own, name string, want *shape) error {
	u, err := urlFor(own, name)
	if err != nil {
		return err
	}
	c, err := pgx.Connect(ctx, u)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return resetOn(ctx, c, want)
}

// resetOn empties the database c is connected to, to want: it truncates the tables want has no rows in, puts the
// sequences back, and then compares all of it with want, and says how it differs.
func resetOn(ctx context.Context, c *pgx.Conn, want *shape) error {
	tables, err := readTables(ctx, c, false)
	if err != nil {
		return err
	}
	var full []string
	for t, rows := range tables {
		if rows != "" && want.tables[t] == "" && strings.HasPrefix(rows, "r") {
			full = append(full, t)
		}
	}
	if len(full) > 0 {
		sort.Strings(full)
		if _, err := c.Exec(ctx, `TRUNCATE `+strings.Join(full, ", ")+` RESTART IDENTITY CASCADE`); err != nil {
			return fmt.Errorf("truncate: %w", err)
		}
	}
	sequences, err := readSequences(ctx, c)
	if err != nil {
		return err
	}
	for s, last := range sequences {
		w, ok := want.sequences[s]
		if !ok || w == last {
			continue
		}
		if w == "" {
			_, err = c.Exec(ctx, `SELECT setval(format('%I.%I', schemaname, sequencename)::regclass, start_value, false)
				FROM pg_sequences WHERE format('%I.%I', schemaname, sequencename) = $1`, s)
		} else {
			_, err = c.Exec(ctx, `SELECT setval($1::text::regclass, $2::bigint, true)`, s, w)
		}
		if err != nil {
			return fmt.Errorf("sequence %s: %w", s, err)
		}
	}
	got, err := shapeOn(ctx, c)
	if err != nil {
		return err
	}
	if d := got.differences(want); d != "" {
		return errors.New("not the same as a fresh copy: " + d)
	}
	return nil
}

// readShape reads database u's shape, on a connection of its own.
func readShape(ctx context.Context, u string) (*shape, error) {
	c, err := pgx.Connect(ctx, u)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return shapeOn(ctx, c)
}

// shapeOn reads the shape of the database c is connected to, as c sees it (inside its transaction, when one is open).
func shapeOn(ctx context.Context, c *pgx.Conn) (*shape, error) {
	q, err := bin.catalogQuery(ctx, c)
	if err != nil {
		return nil, err
	}
	sh := &shape{catalogs: map[string]string{}}
	rows, err := c.Query(ctx, q.catalogs)
	if err != nil {
		return nil, fmt.Errorf("catalogs: %w", err)
	}
	pairs, err := pgx.CollectRows(rows, pair)
	if err != nil {
		return nil, fmt.Errorf("catalogs: %w", err)
	}
	for _, p := range pairs {
		sh.catalogs[p[0]] = p[1]
	}
	if err := c.QueryRow(ctx, q.database).Scan(&sh.database); err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}
	if sh.tables, err = readTables(ctx, c, true); err != nil {
		return nil, err
	}
	if sh.sequences, err = readSequences(ctx, c); err != nil {
		return nil, err
	}
	return sh, nil
}

// catalogQuery builds, once, the queries that digest every catalog of a database and its row in the shared ones.
func (r *recycler) catalogQuery(ctx context.Context, c *pgx.Conn) (catalogQuery, error) {
	r.mu.Lock()
	q := r.query
	r.mu.Unlock()
	if q.catalogs != "" {
		return q, nil
	}
	rows, err := c.Query(ctx, `SELECT c.relname, string_agg(quote_ident(a.attname), ', ' ORDER BY a.attnum)
		FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		WHERE c.relnamespace = 'pg_catalog'::regnamespace AND c.relkind = 'r'
			AND (NOT c.relisshared OR c.relname = 'pg_database') AND c.relname <> ALL ($1)
			AND has_table_privilege(c.oid, 'SELECT')
			AND NOT (c.relname = 'pg_class' AND a.attname = ANY ($2))
			AND NOT (c.relname = 'pg_database' AND a.attname = ANY ($3))
		GROUP BY c.relname ORDER BY c.relname`, skippedCatalogs, volatile["pg_class"], volatile["pg_database"])
	if err != nil {
		return q, fmt.Errorf("catalog columns: %w", err)
	}
	columns, err := pgx.CollectRows(rows, pair)
	if err != nil {
		return q, fmt.Errorf("catalog columns: %w", err)
	}
	var parts []string
	database := ""
	for _, col := range columns {
		if col[0] == "pg_database" {
			database = col[1]
			continue
		}
		where := ""
		if col[0] == "pg_namespace" {
			// A session's temporary schemas stay listed after it ends, empty.
			where = ` WHERE nspname !~ '^pg_(toast_)?temp_'`
		}
		parts = append(parts, fmt.Sprintf(`SELECT '%s', md5(coalesce(string_agg(r, E'\n' ORDER BY r), ''))
			FROM (SELECT ROW(%s)::text AS r FROM pg_catalog.%s%s) s`, col[0], col[1], col[0], where))
	}
	if len(parts) == 0 || database == "" {
		return q, errors.New("no catalogs to read")
	}
	q.catalogs = strings.Join(parts, " UNION ALL ")
	q.database = fmt.Sprintf(`SELECT concat_ws(E'\n',
		(SELECT ROW(%s)::text FROM pg_database WHERE oid = d.oid),
		coalesce((SELECT string_agg(ROW(setrole::regrole, setconfig)::text, ',' ORDER BY setrole)
			FROM pg_db_role_setting WHERE setdatabase = d.oid), ''),
		coalesce((SELECT string_agg(ROW(classid, objid, objsubid, refclassid, refobjid, deptype)::text, ','
			ORDER BY classid, objid, objsubid, refclassid, refobjid, deptype) FROM pg_shdepend WHERE dbid = d.oid), ''),
		(SELECT count(subdbid) FROM pg_subscription WHERE subdbid = d.oid)::text,
		(SELECT count(*) FROM pg_prepared_xacts WHERE database = d.datname)::text)
		FROM pg_database d WHERE d.datname = current_database()`, database)
	r.mu.Lock()
	r.query = q
	r.mu.Unlock()
	return q, nil
}

// readTables reads the tables and populated materialized views of the database c is connected to: "" for an empty one;
// else "r" or "m" for its kind, and with digest, a digest of its rows after it.
func readTables(ctx context.Context, c *pgx.Conn, digest bool) (map[string]string, error) {
	rows, err := c.Query(ctx, `SELECT format('%I.%I', n.nspname, c.relname), c.relkind::text
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE (c.relkind = 'r' OR (c.relkind = 'm' AND c.relispopulated))
			AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
		ORDER BY 1`)
	if err != nil {
		return nil, fmt.Errorf("tables: %w", err)
	}
	kinds, err := pgx.CollectRows(rows, pair)
	if err != nil {
		return nil, fmt.Errorf("tables: %w", err)
	}
	out := map[string]string{}
	if len(kinds) == 0 {
		return out, nil
	}
	kind := map[string]string{}
	var probes []string
	for _, k := range kinds {
		out[k[0]], kind[k[0]] = "", k[1]
		probes = append(probes, `SELECT `+literal(k[0])+` WHERE EXISTS (SELECT 1 FROM `+k[0]+`)`)
	}
	rows, err = c.Query(ctx, strings.Join(probes, " UNION ALL "))
	if err != nil {
		return nil, fmt.Errorf("rows: %w", err)
	}
	full, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("rows: %w", err)
	}
	if len(full) == 0 {
		return out, nil
	}
	if !digest {
		for _, t := range full {
			out[t] = kind[t]
		}
		return out, nil
	}
	var sums []string
	for _, t := range full {
		sums = append(sums, `SELECT `+literal(t)+`, md5(coalesce(string_agg(ROW(x.*)::text, E'\n' ORDER BY ROW(x.*)::text), ''))
			FROM `+t+` x`)
	}
	rows, err = c.Query(ctx, strings.Join(sums, " UNION ALL "))
	if err != nil {
		return nil, fmt.Errorf("rows: %w", err)
	}
	pairs, err := pgx.CollectRows(rows, pair)
	if err != nil {
		return nil, fmt.Errorf("rows: %w", err)
	}
	for _, p := range pairs {
		out[p[0]] = kind[p[0]] + " " + p[1]
	}
	return out, nil
}

// readSequences reads each sequence's last value, "" for one never used.
func readSequences(ctx context.Context, c *pgx.Conn) (map[string]string, error) {
	rows, err := c.Query(ctx, `SELECT format('%I.%I', schemaname, sequencename), coalesce(last_value::text, '')
		FROM pg_sequences WHERE schemaname !~ '^pg_'`)
	if err != nil {
		return nil, fmt.Errorf("sequences: %w", err)
	}
	pairs, err := pgx.CollectRows(rows, pair)
	if err != nil {
		return nil, fmt.Errorf("sequences: %w", err)
	}
	out := map[string]string{}
	for _, p := range pairs {
		out[p[0]] = p[1]
	}
	return out, nil
}

// differences names what in sh is not as in want, a few of them; "" when nothing is.
func (sh *shape) differences(want *shape) string {
	var d []string
	differ := func(what string, got, wanted map[string]string, say func(name, got, wanted string) string) {
		for _, k := range union(got, wanted) {
			g, gok := got[k]
			w, wok := wanted[k]
			switch {
			case !gok:
				d = append(d, fmt.Sprintf("%s %s is gone", what, k))
			case !wok:
				d = append(d, fmt.Sprintf("%s %s is new", what, k))
			case g != w:
				d = append(d, say(k, g, w))
			}
		}
	}
	differ("catalog", sh.catalogs, want.catalogs, func(k, _, _ string) string { return "catalog " + k + " has other rows" })
	if sh.database != want.database {
		d = append(d, "the database's attributes, settings or owners")
	}
	differ("table", sh.tables, want.tables, func(k, g, w string) string {
		if w == "" {
			return "table " + k + " has rows"
		}
		return "table " + k + " has other rows"
	})
	differ("sequence", sh.sequences, want.sequences, func(k, _, _ string) string { return "sequence " + k + " is elsewhere" })
	if len(d) > 5 {
		d = append(d[:5], fmt.Sprintf("%d more", len(d)-5))
	}
	return strings.Join(d, "; ")
}

func union(a, b map[string]string) []string {
	var keys []string
	for k := range a {
		keys = append(keys, k)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// pair scans a row of two text columns.
func pair(row pgx.CollectableRow) ([2]string, error) {
	var p [2]string
	err := row.Scan(&p[0], &p[1])
	return p, err
}

// literal quotes s as an SQL string (standard_conforming_strings is on from Postgres 9.1).
func literal(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// urlFor is own's URL naming database name instead.
func urlFor(own, name string) (string, error) {
	u, err := url.Parse(own)
	if err != nil {
		return "", fmt.Errorf("parse %s: %w", Env, err)
	}
	u.Path, u.RawPath = "/"+name, ""
	return u.String(), nil
}

// withAdmin runs f on a connection to own (a run's database), closed after.
func withAdmin(ctx context.Context, own string, f func(*pgx.Conn) error) error {
	admin, err := pgx.Connect(ctx, own)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = admin.Close(context.WithoutCancel(ctx)) }()
	return f(admin)
}

// dropIn drops database name next to own; when that fails, the run's done or a later sweep drops it.
func dropIn(ctx context.Context, own, name string) {
	_ = withAdmin(ctx, own, func(admin *pgx.Conn) error { drop(ctx, admin, name); return nil })
}
