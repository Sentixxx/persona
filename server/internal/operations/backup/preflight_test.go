package backup

import (
	"math"
	"net/url"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestControlledRestoreBudgetUsesActualDatabaseRole(t *testing.T) {
	it := newPostgresIntegration(t)
	got, err := ControlledRestoreBudget(it.ctx, it.hub, it.manager)
	if err != nil || got <= 0 {
		fatalf(t, "restore budget %d: %v", got, err)
	}
	role := "reader_" + it.hub.Database
	identifier := pgx.Identifier{role}.Sanitize()
	it.exec(t, it.hub, "CREATE ROLE "+identifier+" LOGIN NOCREATEDB")
	t.Cleanup(func() { it.exec(t, it.hub, "DROP ROLE "+identifier) })
	reader := it.hub
	parsed, err := url.Parse(reader.URL)
	if err != nil {
		fatal(t, err)
	}
	parsed.User = url.UserPassword(role, "disposable-reader")
	// The fixture also supports password-authenticated PostgreSQL.
	it.exec(t, it.hub, "ALTER ROLE "+identifier+" PASSWORD 'disposable-reader'")
	reader.URL = parsed.String()
	conn, err := it.backend.connect(it.ctx, reader, "postgres")
	if err != nil {
		fatalf(t, "reader connection: %v", err)
	}
	closeConn(it.ctx, conn)
	if _, err := ControlledRestoreBudget(it.ctx, reader); err == nil {
		fatal(t, "read-capable role without CREATEDB was admitted for restore")
	}
}

func TestControlledBackupSpaceReadsDestinationBeforeCreation(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		skip(t, "platform does not report available disk space")
	}
	dest := filepath.Join(t.TempDir(), "future-backup")
	if !ControlledBackupSpace(dest, 1) {
		fatal(t, "an empty backup destination with free disk was refused")
	}
	if ControlledBackupSpace(dest, math.MaxInt64) {
		fatal(t, "a backup larger than the filesystem was admitted")
	}
}
