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
}

// ReadMigrationLedger inspects an attached database using one repeatable-read, read-only transaction. The catalog
// distinguishes a missing ledger from an unreadable one and sees user relations the role cannot select.
func ReadMigrationLedger(ctx context.Context, d *DB) (MigrationLedger, error) {
	var ledger MigrationLedger
	err := ReadSnapshot(ctx, d, func(tx pgx.Tx) error {
		var exists, hasPart, rowSecurity, hasRelations bool
		if err := tx.QueryRow(ctx, `WITH ledger AS (SELECT pg_catalog.to_regclass('schema_migrations') AS oid)
			SELECT oid IS NOT NULL,
				EXISTS (SELECT FROM pg_catalog.pg_attribute WHERE attrelid = oid AND attname = 'part' AND attnum > 0 AND NOT attisdropped),
				EXISTS (SELECT FROM pg_catalog.pg_class c WHERE c.oid = ledger.oid AND c.relrowsecurity),
				EXISTS (SELECT FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
					WHERE left(n.nspname, 3) <> 'pg_' AND n.nspname <> 'information_schema'
					AND c.relkind IN ('r', 'p', 'f', 'v', 'm', 'S') AND c.oid IS DISTINCT FROM ledger.oid)
			FROM ledger`).Scan(&exists, &hasPart, &rowSecurity, &hasRelations); err != nil {
			return fmt.Errorf("inspect migration ledger: %w", err)
		}
		if rowSecurity {
			return errors.New("migration ledger uses row security")
		}
		ledger = MigrationLedger{records: schemaRecords{}, hasRelations: hasRelations}
		if exists {
			var err error
			ledger, err = readSchemaRecords(ctx, tx, hasPart)
			if err != nil {
				return err
			}
			ledger.hasRelations = hasRelations
			ledger.normalizeRenumbered()
		}
		return nil
	})
	if err != nil {
		return MigrationLedger{}, err
	}
	return ledger, nil
}

func readSchemaRecords(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, hasPart bool) (MigrationLedger, error) {
	query := `SELECT version, name, part FROM schema_migrations`
	if !hasPart {
		query = `SELECT version, name, NULL::text FROM schema_migrations`
	}
	rows, err := q.Query(ctx, query)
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
		if record.part.Valid && record.part.String == track.part && record.name == name ||
			!record.part.Valid && (version <= lastUnified || record.name == name) {
			return true
		}
	}
	return false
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
			if r.part.Valid {
				if r.part.String == track.part {
					latest = version
				}
				continue
			}
			if version <= lastUnified {
				latest = version
				break
			}
			// A NULL part after the split belongs only to the track with this file.
			if _, err := fs.Stat(migrations, "migrations/"+track.part+"/"+r.name); err == nil {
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
		files, err := fs.ReadDir(migrations, "migrations/"+p.Track.part)
		if err != nil {
			return Compatibility{}, err
		}
		known, err := migrationVersion(files[len(files)-1].Name())
		if err != nil {
			return Compatibility{}, err
		}
		result.Status = CompatibilityStatus{"compatible"}
		if latest > known {
			result.Status = CompatibilityStatus{"compatible_ahead"}
		}
	}
	return result, nil
}
