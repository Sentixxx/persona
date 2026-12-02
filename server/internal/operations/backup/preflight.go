package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

// ControlledRestoreBudget reads database size and checks the role used by the existing restore path. That path
// creates a separate database on the primary through a maintenance connection before it restores anything.
func ControlledRestoreBudget(ctx context.Context, targets ...Target) (int64, error) {
	b := newPostgresBackend()
	var total int64
	for _, target := range targets {
		conn, err := b.admin(ctx, target, target.Database)
		if err != nil {
			return 0, err
		}
		var size int64
		var canRestore bool
		err = conn.QueryRow(ctx, `SELECT pg_database_size($1), NOT pg_is_in_recovery()
			AND current_setting('transaction_read_only') = 'off'
			AND EXISTS (SELECT FROM pg_roles WHERE rolname = current_user AND (rolsuper OR rolcreatedb))`, target.Database).
			Scan(&size, &canRestore)
		closeConn(ctx, conn)
		if err != nil {
			return 0, err
		}
		if !canRestore {
			return 0, errors.New("restore requires a writable primary and a role allowed to create a database")
		}
		total += size
	}
	return total, nil
}

// ControlledBackupSpace examines the filesystem that would hold the archive. The destination may not exist yet.
func ControlledBackupSpace(destination string, need int64) bool {
	if !filepath.IsAbs(destination) {
		return false
	}
	for dir := destination; ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if os.IsNotExist(err) && dir != filepath.Dir(dir) {
			continue
		}
		if err != nil || !info.IsDir() {
			return false
		}
		return usableBackupSpace(dir, need)
	}
}
