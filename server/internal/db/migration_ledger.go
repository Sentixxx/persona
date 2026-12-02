package db

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// MigrationTrack is the owner of a migration history and data generation.
// Track names leave room for independent module:<id> histories.
type MigrationTrack struct{ part string }

func HubMigrationTrack() MigrationTrack     { return MigrationTrack{"hub"} }
func ManagerMigrationTrack() MigrationTrack { return MigrationTrack{"manager"} }
func (t MigrationTrack) String() string     { return t.part }

// BaselineGeneration is the data generation of databases with only additive migrations.
const BaselineGeneration = 1

// GenerationRange is an inclusive range of data generations a build supports.
type GenerationRange struct{ Min, Max int64 }

func (r GenerationRange) valid() bool             { return r.Min >= BaselineGeneration && r.Min <= r.Max }
func (r GenerationRange) includes(gen int64) bool { return r.Min <= gen && gen <= r.Max }

// CompatibilityPolicy declares the read and write support of a build for one track. RequiredMigrations names
// specific additive milestones by filename. A later migration number alone cannot satisfy a milestone.
type CompatibilityPolicy struct {
	Track              MigrationTrack
	Read, Write        GenerationRange
	RequiredMigrations []string
}

// CurrentCompatibility declares the generations supported by this build, independently of its upgrade registry.
func CurrentCompatibility(track MigrationTrack) CompatibilityPolicy {
	baseline := GenerationRange{BaselineGeneration, BaselineGeneration}
	return CompatibilityPolicy{Track: track, Read: baseline, Write: baseline}
}

// CompatibilityStatus gives the reason for a compatibility verdict. String returns its stable code.
type CompatibilityStatus struct{ code string }

func (s CompatibilityStatus) String() string { return s.code }

// Compatibility describes one track in a read snapshot. Writable requires Readable. LatestMigration is the
// greatest known applied ordinary migration number (zero if absent). Generation advances only for controlled units.
type Compatibility struct {
	Status             CompatibilityStatus
	Readable, Writable bool
	Generation         int64
	LatestMigration    int64
	MissingMigrations  []string
}

// MigrationReceipt identifies a committed transition on one track.
type MigrationReceipt struct {
	Track      MigrationTrack
	UnitID     string
	Generation int64
}

// Controlled receipts share the ledger's index, in a separate part namespace with negative versions. Every SQL
// migration number is nonnegative. Its filename and historical renumbering use the ordinary namespace.
const upgradePrefix = "upgrade:"

// MigrationLedger is a read snapshot of the database's ordinary migration records and controlled receipts.
type MigrationLedger struct {
	records      schemaRecords
	receipts     map[MigrationTrack][]MigrationReceipt
	hasPart      bool
	hasRelations bool
	schema       string
}

// ReadMigrationLedger inspects an attached database using one repeatable-read, read-only transaction. The catalog
// distinguishes a missing ledger from an unreadable one and sees user relations the role cannot select.
func ReadMigrationLedger(ctx context.Context, d *DB) (MigrationLedger, error) {
	var ledger MigrationLedger
	err := ReadSnapshot(ctx, d, func(tx pgx.Tx) error {
		var err error
		ledger, err = readMigrationLedger(ctx, tx)
		return err
	})
	if err != nil {
		return MigrationLedger{}, err
	}
	return ledger, nil
}

// Resolve the first existing schema named in search_path. PostgreSQL's current_schema() and to_regclass()
// silently skip inaccessible schemas, which could make a read-only probe miss the installation's real ledger.
// The search path is a list of identifiers, including quoted names containing commas and doubled quotes.
func readMigrationLedger(ctx context.Context, tx pgx.Tx) (MigrationLedger, error) {
	layout, err := readMigrationLayout(ctx, tx)
	if err != nil {
		return MigrationLedger{}, err
	}
	ledger, err := layout.read(ctx, tx)
	if err == nil {
		ledger.normalizeRenumbered()
	}
	return ledger, err
}

type migrationLayout struct {
	schema                               string
	exists, hasPart, hasRelations, split bool
}

// The catalog read also checks whether the ledger needs any DDL. A current Hub uses the same catalog and
// ledger reads for compatibility and migration, under the lock that serializes both kinds of migration.
func readMigrationLayout(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (migrationLayout, error) {
	var layout migrationLayout
	var usable, rowSecurity bool
	err := q.QueryRow(ctx, `WITH path AS (
			SELECT CASE WHEN left(entry[1], 1) = '"'
				THEN replace(substr(entry[1], 2, length(entry[1]) - 2), '""', '"')
				ELSE lower(entry[1]) END AS name, position
			FROM pg_catalog.regexp_matches(pg_catalog.current_setting('search_path'),
				'(?:^|,)[[:space:]]*("(?:[^"]|"")*"|[^,[:space:]]+)', 'g') WITH ORDINALITY AS p(entry, position)
		), target AS (
			SELECT n.oid, n.nspname FROM path JOIN pg_catalog.pg_namespace n ON CASE path.name
				WHEN '$user' THEN n.nspname = current_user
				WHEN 'pg_temp' THEN n.oid = pg_catalog.pg_my_temp_schema()
				ELSE n.nspname = path.name::pg_catalog.name END
			ORDER BY path.position LIMIT 1
		)
		SELECT target.nspname, pg_catalog.has_schema_privilege(target.oid, 'USAGE'), ledger.oid IS NOT NULL,
			EXISTS (SELECT FROM pg_catalog.pg_attribute WHERE attrelid = ledger.oid AND attname = 'part' AND attnum > 0 AND NOT attisdropped),
			coalesce(ledger.relrowsecurity, false),
			EXISTS (SELECT FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
				WHERE left(n.nspname, 3) <> 'pg_' AND n.nspname <> 'information_schema'
				AND c.relkind IN ('r', 'p', 'f', 'v', 'm', 'S') AND c.oid IS DISTINCT FROM ledger.oid),
			coalesce(ledger.relkind = 'r'
				AND EXISTS (SELECT FROM pg_catalog.pg_attribute WHERE attrelid = ledger.oid AND attname = 'part' AND attnum > 0 AND NOT attisdropped)
				AND EXISTS (SELECT FROM pg_catalog.pg_attribute WHERE attrelid = ledger.oid AND attname = 'version' AND atttypid = 'bigint'::pg_catalog.regtype)
				AND NOT EXISTS (SELECT FROM pg_catalog.pg_constraint WHERE conrelid = ledger.oid AND conname = 'schema_migrations_pkey')
				AND EXISTS (SELECT FROM pg_catalog.pg_class WHERE relnamespace = target.oid AND relname = 'schema_migrations_version_part'), false)
		FROM target LEFT JOIN pg_catalog.pg_class ledger
			ON ledger.relnamespace = target.oid AND ledger.relname = 'schema_migrations'`).
		Scan(&layout.schema, &usable, &layout.exists, &layout.hasPart, &rowSecurity, &layout.hasRelations, &layout.split)
	if errors.Is(err, pgx.ErrNoRows) {
		return migrationLayout{}, errors.New("migration ledger: no target schema in search_path")
	}
	if err != nil {
		return migrationLayout{}, fmt.Errorf("inspect migration ledger: %w", err)
	}
	if !usable {
		return migrationLayout{}, fmt.Errorf("migration ledger: missing USAGE on target schema %q", layout.schema)
	}
	if rowSecurity {
		return migrationLayout{}, errors.New("migration ledger uses row security")
	}
	return layout, nil
}

func (l migrationLayout) read(ctx context.Context, q schemaQuerier) (MigrationLedger, error) {
	ledger := MigrationLedger{records: schemaRecords{}}
	if l.exists {
		var err error
		ledger, err = readSchemaRecordsFrom(ctx, q, l.hasPart, pgx.Identifier{l.schema, "schema_migrations"}.Sanitize())
		if err != nil {
			return MigrationLedger{}, err
		}
	}
	ledger.hasRelations, ledger.schema = l.hasRelations, l.schema
	return ledger, nil
}

type schemaQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func readSchemaRecords(ctx context.Context, q schemaQuerier, hasPart bool) (MigrationLedger, error) {
	return readSchemaRecordsFrom(ctx, q, hasPart, "schema_migrations")
}

func readSchemaRecordsFrom(ctx context.Context, q schemaQuerier, hasPart bool, relation string) (MigrationLedger, error) {
	owner := "part"
	if !hasPart {
		owner = "NULL::text"
	}
	rows, err := q.Query(ctx, "SELECT version, name, "+owner+" FROM "+relation)
	if err != nil {
		return MigrationLedger{}, fmt.Errorf("read schema_migrations: %w", err)
	}
	l := MigrationLedger{records: schemaRecords{}, hasPart: hasPart}
	var version int64
	var r schemaRecord
	_, err = pgx.ForEachRow(rows, []any{&version, &r.name, &r.part}, func() error {
		part, receipt := strings.CutPrefix(r.part.String, upgradePrefix)
		if !r.part.Valid || !receipt {
			l.records[version] = append(l.records[version], r)
			return nil
		}
		id, ok := strings.CutPrefix(r.name, upgradePrefix)
		if version >= -BaselineGeneration || version == math.MinInt64 || part == "" || !ok || id == "" {
			return errors.New("invalid controlled migration receipt")
		}
		track := MigrationTrack{part}
		if l.receipts == nil {
			l.receipts = map[MigrationTrack][]MigrationReceipt{}
		}
		l.receipts[track] = append(l.receipts[track], MigrationReceipt{track, id, -version})
		return nil
	})
	if err != nil {
		return MigrationLedger{}, fmt.Errorf("read schema_migrations: %w", err)
	}
	return l, nil
}

// Generation reports the current data generation for track.
func (l MigrationLedger) Generation(track MigrationTrack) int64 {
	var generation int64 = BaselineGeneration
	for _, receipt := range l.receipts[track] {
		generation = max(generation, receipt.Generation)
	}
	return generation
}

// RequireBaseline limits an operation written for the original table layout to that generation.
func (l MigrationLedger) RequireBaseline(tracks ...MigrationTrack) error {
	for _, track := range tracks {
		if generation := l.Generation(track); generation != BaselineGeneration {
			return fmt.Errorf("%w: %s generation %d, requires baseline generation %d",
				ErrUnsupportedGeneration, track, generation, BaselineGeneration)
		}
	}
	return nil
}

// Receipt finds a unit's durable commit record in this snapshot.
func (l MigrationLedger) Receipt(track MigrationTrack, unitID string) (MigrationReceipt, bool) {
	for _, receipt := range l.receipts[track] {
		if receipt.UnitID == unitID {
			return receipt, true
		}
	}
	return MigrationReceipt{}, false
}

// HasMigration reports whether track has the given additive milestone, including the historical unified ledger.
func (l MigrationLedger) HasMigration(track MigrationTrack, name string) bool {
	version, err := migrationVersion(name)
	if err != nil {
		return false
	}
	for _, record := range l.records[version] {
		if record.belongsTo(version, track) && (record.name == name || !record.part.Valid && version <= lastUnified) {
			return true
		}
	}
	return false
}

func (r schemaRecord) belongsTo(version int64, track MigrationTrack) bool {
	if r.part.Valid {
		return r.part.String == track.part
	}
	if version <= lastUnified {
		return true
	}
	// A NULL part after the split belongs only to the track with this file.
	_, err := fs.Stat(migrations, "migrations/"+track.part+"/"+r.name)
	return err == nil
}

func (l *MigrationLedger) normalizeRenumbered() {
	for _, alias := range renumbered {
		from, _ := migrationVersion(alias.from)
		to, _ := migrationVersion(alias.to)
		rows := l.records[from]
		for i := len(rows) - 1; i >= 0; i-- {
			if rows[i].name == alias.from {
				l.records[to] = append(l.records[to], schemaRecord{name: alias.to, part: rows[i].part})
				rows = slices.Delete(rows, i, i+1)
				l.records[from] = rows
			}
		}
	}
}

func (l MigrationLedger) latestMigration(track MigrationTrack) int64 {
	var latest int64
	for version, rows := range l.records {
		if version <= latest {
			continue
		}
		for _, r := range rows {
			if r.belongsTo(version, track) {
				latest = version
				break
			}
		}
	}
	return latest
}

// Classify evaluates a snapshot against a build's policy. A higher ordinary migration number stays compatible
// within the supported generation. Missing history, missing milestones and unsupported generations are separate.
func (l MigrationLedger) Classify(p CompatibilityPolicy) (Compatibility, error) {
	result, err := l.classify(p)
	if err != nil || result.Status.code != "compatible" {
		return result, err
	}
	files, err := fs.ReadDir(migrations, "migrations/"+p.Track.part)
	if err != nil {
		return Compatibility{}, err
	}
	known, err := migrationVersion(files[len(files)-1].Name())
	if err != nil {
		return Compatibility{}, err
	}
	if result.LatestMigration > known {
		result.Status = CompatibilityStatus{"compatible_ahead"}
	}
	return result, nil
}

// RequireMigrationCompatibility probes a standby's database without applying migrations.
func RequireMigrationCompatibility(ctx context.Context, url string, policy CompatibilityPolicy) error {
	d, err := Attach(ctx, url, HubSet)
	if err != nil {
		return err
	}
	defer d.Close()
	ledger, err := ReadMigrationLedger(ctx, d)
	if err != nil {
		return err
	}
	return ledger.requireWritable(policy)
}

func (l MigrationLedger) requireWritable(p CompatibilityPolicy) error {
	result, err := l.classify(p)
	if err != nil {
		return err
	}
	if !result.Writable {
		return fmt.Errorf("database compatibility (%s): %s, generation %d, missing milestones %v",
			p.Track, result.Status, result.Generation, result.MissingMigrations)
	}
	return nil
}

func (l MigrationLedger) classify(p CompatibilityPolicy) (Compatibility, error) {
	if l.records == nil {
		return Compatibility{}, errors.New("classify compatibility: migration ledger has not been read")
	}
	if p.Track.part == "" || !p.Read.valid() || !p.Write.valid() || p.Write.Min < p.Read.Min || p.Write.Max > p.Read.Max {
		return Compatibility{}, errors.New("classify compatibility: invalid track or generation ranges")
	}
	gen, latest := l.Generation(p.Track), l.latestMigration(p.Track)
	result := Compatibility{Generation: gen, LatestMigration: latest}
	fresh := !l.hasRelations && len(l.records) == 0 && len(l.receipts) == 0
	if latest == 0 && gen == BaselineGeneration && !fresh {
		result.Status = CompatibilityStatus{"untracked"}
		return result, nil
	}
	if p.Read.includes(gen) && !fresh {
		for _, name := range p.RequiredMigrations {
			if !l.HasMigration(p.Track, name) {
				result.MissingMigrations = append(result.MissingMigrations, name)
			}
		}
	}
	result.Readable = p.Read.includes(gen) && len(result.MissingMigrations) == 0
	result.Writable = result.Readable && p.Write.includes(gen)
	switch {
	case gen > p.Write.Max:
		result.Status = CompatibilityStatus{"too_new"}
	case !result.Writable:
		result.Status = CompatibilityStatus{"too_old"}
	case fresh:
		result.Status = CompatibilityStatus{"fresh"}
	default:
		result.Status = CompatibilityStatus{"compatible"}
	}
	return result, nil
}
