package db

import (
	"context"
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestStartupCompatibilityRefusesBeforeSchemaWrites(t *testing.T) {
	for _, tc := range []struct {
		name, setup, unchanged string
	}{
		{"untracked", `CREATE TABLE legacy_items (id int)`, `SELECT to_regclass('schema_migrations') IS NULL`},
		{"future generation", `CREATE TABLE schema_migrations (version integer PRIMARY KEY, name text, part text);
			INSERT INTO schema_migrations VALUES (-2, 'upgrade:split-example', 'upgrade:hub')`,
			`SELECT pg_typeof(version) = 'integer'::regtype FROM schema_migrations`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			url := freshDatabase(t)
			conn, err := pgx.Connect(ctx, url)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			if _, err := conn.Exec(ctx, tc.setup); err != nil {
				t.Fatal(err)
			}
			if d, err := Open(ctx, url, HubSet, WithMigrationCompatibility(CurrentCompatibility(HubMigrationTrack()))); err == nil {
				d.Close()
				t.Fatal("incompatible Hub opened the database")
			}
			var unchanged bool
			if err := conn.QueryRow(ctx, tc.unchanged).Scan(&unchanged); err != nil || !unchanged {
				t.Fatalf("startup changed a refused database: unchanged=%t err=%v", unchanged, err)
			}
		})
	}
}

func TestReadMigrationLedgerWithReadOnlyRole(t *testing.T) {
	createLedger := `CREATE TABLE schema_migrations (version bigint, name text, part text)`
	hub, manager := HubMigrationTrack(), ManagerMigrationTrack()
	type check struct {
		policy     CompatibilityPolicy
		status     string
		generation int64
		latest     int64
		readable   bool
		writable   bool
		missing    []string
	}
	withMilestones := func(track MigrationTrack, names ...string) CompatibilityPolicy {
		p := CurrentCompatibility(track)
		p.RequiredMigrations = names
		return p
	}
	role := newLedgerReader(t)
	for _, tc := range []struct {
		name     string
		setup    string
		grant    bool
		sqlState string
		checks   []check
	}{
		{"fresh", "", false, "", []check{
			{CurrentCompatibility(hub), "fresh", 1, 0, true, true, nil},
		}},
		{"data outside the role's search path", `CREATE SCHEMA private_data; CREATE TABLE private_data.items (id int)`, false, "", []check{
			{CurrentCompatibility(manager), "untracked", 1, 0, false, false, nil},
		}},
		{"legacy integer ledger without part", `CREATE TABLE schema_migrations (version int PRIMARY KEY, name text);
			INSERT INTO schema_migrations VALUES (419, '0419_managers.sql')`, true, "", []check{
			{withMilestones(hub, "0419_managers.sql"), "compatible", 1, 419, true, true, nil},
		}},
		{"NULL at and after the split", createLedger + `; INSERT INTO schema_migrations VALUES
			(419, '0419_managers.sql', NULL), (421, '0421_machine_usage.sql', NULL),
			(424, '0424_device_relay_error.sql', NULL)`, true, "", []check{
			{withMilestones(hub, "0419_managers.sql"), "compatible", 1, 424, true, true, nil},
			{withMilestones(hub, "0421_hub_settings.sql"), "too_old", 1, 424, false, false, []string{"0421_hub_settings.sql"}},
			{withMilestones(hub, "0421_machine_usage.sql"), "too_old", 1, 424, false, false, []string{"0421_machine_usage.sql"}},
			{withMilestones(manager, "0421_machine_usage.sql"), "compatible", 1, 421, true, true, nil},
			{withMilestones(manager, "0424_device_relay_error.sql"), "too_old", 1, 421, false, false, []string{"0424_device_relay_error.sql"}},
		}},
		{"same version, different tracks and files", createLedger + `; INSERT INTO schema_migrations VALUES
			(421, '0421_hub_settings.sql', 'hub'), (421, '0421_machine_usage.sql', 'manager')`, true, "", []check{
			{withMilestones(hub, "0421_hub_settings.sql"), "compatible", 1, 421, true, true, nil},
			{withMilestones(manager, "0421_machine_usage.sql"), "compatible", 1, 421, true, true, nil},
			{withMilestones(manager, "0421_hub_settings.sql"), "too_old", 1, 421, false, false, []string{"0421_hub_settings.sql"}},
		}},
		{"historical renumbers including a timestamp", createLedger + `; INSERT INTO schema_migrations VALUES
			(492, '0492_client_password.sql', 'hub'), (492, '0492_agent_shares.sql', 'manager'),
			(520, '0520_task_workspaces.sql', 'manager')`, true, "", []check{
			{withMilestones(hub, "0505_client_password.sql"), "compatible", 1, 505, true, true, nil},
			{withMilestones(manager, "0492_agent_shares.sql", "20261119163935_task_workspaces.sql"), "compatible", 1, 20261119163935, true, true, nil},
			{withMilestones(manager, "0520_task_workspaces.sql"), "too_old", 1, 20261119163935, false, false, []string{"0520_task_workspaces.sql"}},
		}},
		{"a high version cannot satisfy a missing milestone", createLedger + `; INSERT INTO schema_migrations VALUES
			(20261119163935, '20261119163935_task_workspaces.sql', 'manager')`, true, "", []check{
			{withMilestones(manager, "0428_manager_moved.sql"), "too_old", 1, 20261119163935, false, false, []string{"0428_manager_moved.sql"}},
		}},
		{"future additive migration", createLedger + `; INSERT INTO schema_migrations VALUES
			(20400101000000, '20400101000000_add_column.sql', 'hub')`, true, "", []check{
			{CurrentCompatibility(hub), "compatible_ahead", 1, 20400101000000, true, true, nil},
		}},
		{"bidirectional generation windows", createLedger + `; INSERT INTO schema_migrations VALUES
			(421, '0421_hub_settings.sql', 'hub'), (421, '0421_machine_usage.sql', 'manager'),
			(-2, 'upgrade:split-example', 'upgrade:manager')`, true, "", []check{
			{CurrentCompatibility(hub), "compatible", 1, 421, true, true, nil},
			{CurrentCompatibility(manager), "too_new", 2, 421, false, false, nil},
			{CompatibilityPolicy{Track: manager, Read: GenerationRange{1, 2}, Write: GenerationRange{1, 1}}, "too_new", 2, 421, true, false, nil},
			{CompatibilityPolicy{Track: manager, Read: GenerationRange{1, 2}, Write: GenerationRange{2, 2}}, "compatible", 2, 421, true, true, nil},
			{CompatibilityPolicy{Track: hub, Read: GenerationRange{2, 2}, Write: GenerationRange{2, 2}}, "too_old", 1, 421, false, false, nil},
		}},
		{"ledger SELECT denied", createLedger, false, "42501", nil},
		{"malformed ledger", `CREATE TABLE schema_migrations (version bigint, part text)`, true, "42703", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			ownerURL := freshDatabase(t)
			owner, err := pgx.Connect(ctx, ownerURL)
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close(context.Background())
			if _, err := owner.Exec(ctx, `REVOKE CREATE ON SCHEMA public FROM PUBLIC`); err != nil {
				t.Fatal(err)
			}
			if tc.setup != "" {
				if _, err := owner.Exec(ctx, tc.setup); err != nil {
					t.Fatal(err)
				}
			}
			if tc.grant {
				if _, err := owner.Exec(ctx, `GRANT SELECT ON schema_migrations TO `+pgx.Identifier{role}.Sanitize()); err != nil {
					t.Fatal(err)
				}
			}
			readerURL, err := url.Parse(ownerURL)
			if err != nil {
				t.Fatal(err)
			}
			readerURL.User = url.UserPassword(role, ledgerReaderPassword)
			d, err := Attach(ctx, readerURL.String(), AllSets)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			var user string
			var canCreate bool
			if err := d.QueryRow(ctx, `SELECT current_user, has_schema_privilege(current_user, 'public', 'CREATE')`).Scan(&user, &canCreate); err != nil || user != role || canCreate {
				t.Fatalf("reader role %q, CREATE = %t, error = %v", user, canCreate, err)
			}
			if tc.grant {
				var canWrite bool
				if err := d.QueryRow(ctx, `SELECT has_table_privilege(current_user, 'schema_migrations', 'INSERT, UPDATE, DELETE, TRUNCATE')`).Scan(&canWrite); err != nil || canWrite {
					t.Fatalf("ledger write privileges = %t, error = %v", canWrite, err)
				}
			}
			ledger, err := ReadMigrationLedger(ctx, d)
			if tc.sqlState != "" {
				var pe *pgconn.PgError
				if !errors.As(err, &pe) || pe.Code != tc.sqlState {
					t.Fatalf("ledger read error = %v, want SQLSTATE %s", err, tc.sqlState)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range tc.checks {
				got, err := ledger.Classify(c.policy)
				if err != nil || got.Status.String() != c.status || got.Generation != c.generation ||
					got.LatestMigration != c.latest || got.Readable != c.readable || got.Writable != c.writable ||
					!slices.Equal(got.MissingMigrations, c.missing) {
					t.Errorf("%s compatibility = %+v, %v. Want %+v", c.policy.Track, got, err, c)
				}
			}
		})
	}
}

func TestReadMigrationLedgerRequiresUsageOnTargetSchema(t *testing.T) {
	ctx := t.Context()
	role := newLedgerReader(t)
	ownerURL := freshDatabase(t)
	owner, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(context.Background())
	const schema = `"Migration, ""Archive"""`
	if _, err := owner.Exec(ctx, `CREATE SCHEMA `+schema+`;
		CREATE TABLE `+schema+`.schema_migrations (version bigint, name text, part text);
		INSERT INTO `+schema+`.schema_migrations VALUES (421, '0421_hub_settings.sql', 'hub');
		CREATE TABLE public.schema_migrations (version bigint, name text, part text);
		GRANT SELECT ON `+schema+`.schema_migrations, public.schema_migrations TO `+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	readerURL, err := url.Parse(ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	readerURL.User = url.UserPassword(role, ledgerReaderPassword)
	query := readerURL.Query()
	query.Set("search_path", `"$user", missing_schema, `+schema+`, public`)
	readerURL.RawQuery = query.Encode()
	read := func() (MigrationLedger, error) {
		d, err := Attach(ctx, readerURL.String(), HubSet)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		return ReadMigrationLedger(ctx, d)
	}
	if _, err := read(); err == nil || !strings.Contains(err.Error(), "USAGE on target schema") {
		t.Fatalf("ledger read error = %v, want a schema USAGE error", err)
	}
	if _, err := owner.Exec(ctx, `GRANT USAGE ON SCHEMA `+schema+` TO `+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	ledger, err := read()
	if err != nil || !ledger.HasMigration(HubMigrationTrack(), "0421_hub_settings.sql") {
		t.Fatalf("expected milestone in the configured schema, got %v", err)
	}
}

const ledgerReaderPassword = "ledger-fixture-only"

func newLedgerReader(t *testing.T) string {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	owner, err := pgx.Connect(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close(context.Background()) })
	role := dbtest.Scratch(base)
	quoted := pgx.Identifier{role}.Sanitize()
	if _, err := owner.Exec(t.Context(), `CREATE ROLE `+quoted+` LOGIN PASSWORD '`+ledgerReaderPassword+`'`); err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "42501" {
			t.Skip("fixture role needs CREATEROLE for an independent read-only login")
		}
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := owner.Exec(context.Background(), `DROP ROLE `+quoted); err != nil {
			t.Error(err)
		}
	})
	return role
}
