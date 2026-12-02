package hub

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/anmitsu/go-shlex"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/proto"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

type topologyProbes struct {
	split     func() bool
	edge      func() bool
	exclusive func() bool
	dump      func() bool
	restore   func() bool
	space     func() bool
}

func checkControlledTopology(matches bool, p topologyProbes) string {
	switch {
	case !matches:
		return ""
	case !p.split():
		return "upgrade_split_database"
	case !p.edge():
		return "upgrade_restart_edge"
	case !p.exclusive():
		return "upgrade_split_node"
	case !p.dump():
		return "upgrade_install_pg_dump"
	case !p.restore():
		return "upgrade_restore_permission"
	case !p.space():
		return "upgrade_backup_space"
	default:
		return ""
	}
}

func topologyFinding(reason string) proto.HubUpgradeCheck {
	code, action := proto.HubUpgradeCodeTopologyUnsupported, proto.HubUpgradeNextStepReviewConfiguration
	switch reason {
	case "upgrade_restart_edge":
		action = proto.HubUpgradeNextStepReviewUpdate
	case "upgrade_install_pg_dump", "upgrade_restore_permission", "upgrade_backup_space":
		code, action = proto.HubUpgradeCodeBackupUnavailable, proto.HubUpgradeNextStepCheckBackup
	case "upgrade_database":
		code, action = proto.HubUpgradeCodeDatabaseIncompatible, proto.HubUpgradeNextStepReviewUpdate
	case "upgrade_controlled_runner":
		code, action = proto.HubUpgradeCodeCheckRequired, proto.HubUpgradeNextStepReviewUpdate
	}
	return proto.HubUpgradeCheck{Category: proto.HubUpgradeCategoryDb, Severity: proto.HubUpgradeSeverityBlocking,
		Code: code, NextStep: action, Affected: []proto.HubUpgradeAffected{proto.HubUpgradeAffectedHubDatabase}}
}

func (u *updater) breakingTopology(ctx context.Context, policy installupgrade.HubPolicy) (matches bool, reason string) {
	hubFrom, managerFrom := policy.MigrationGenerations()
	if hubFrom == 0 && managerFrom == 0 {
		return false, ""
	}
	cfg := u.h.cfg
	if cfg == nil {
		return false, "upgrade_database"
	}
	hubDB, managerDB, shared, err := backup.DiscoverDevelopment(backup.Options{Home: cfg.dir, DatabaseURL: cfg.DatabaseURL})
	if err != nil {
		return false, "upgrade_database"
	}
	targets := []backup.Target{hubDB}
	if !shared {
		targets = append(targets, managerDB)
	} else {
		managerDB = hubDB // the legacy manager's active ledger is still in the Hub database
	}
	for _, check := range []struct {
		from   int64
		target backup.Target
		track  db.MigrationTrack
	}{
		{hubFrom, hubDB, db.HubMigrationTrack()}, {managerFrom, managerDB, db.ManagerMigrationTrack()},
	} {
		if check.from == 0 {
			continue
		}
		generation, err := installedGeneration(ctx, check.target.URL, check.track)
		if err != nil || generation < check.from {
			return false, "upgrade_database"
		}
		matches = matches || generation == check.from
	}
	var budget int64
	return matches, checkControlledTopology(matches, topologyProbes{
		split: func() bool {
			if !shared {
				return true
			}
			if !cfg.Assistant.External || managerFrom != 0 {
				return false
			}
			// An externally hosted assistant may leave the Hub with no local manager data.
			hasData, err := db.HasManagerData(ctx, hubDB.URL)
			if err != nil || !hasData {
				return err == nil
			}
			moved, err := db.ManagerMovedOut(ctx, hubDB.URL)
			return err == nil && moved
		},
		edge: func() bool {
			if u.h.slot == nil {
				return true
			}
			status, err := hubedge.Status(ControlPath())
			return err == nil && status.RecoveryGate
		},
		exclusive: func() bool {
			target, err := u.target()
			return err == nil && exclusiveHubProgram(ctx, u.services, target)
		},
		dump: func() bool {
			_, err := exec.LookPath("pg_dump")
			return err == nil
		},
		restore: func() bool {
			if _, err := exec.LookPath("pg_restore"); err != nil {
				return false
			}
			budget, err = backup.ControlledRestoreBudget(ctx, targets...)
			return err == nil
		},
		space: func() bool {
			u.mu.Lock()
			destination := u.developmentBackupConfigLocked().Directory
			u.mu.Unlock()
			return backup.ControlledBackupSpace(destination, budget)
		},
	})
}

func installedGeneration(ctx context.Context, url string, track db.MigrationTrack) (int64, error) {
	d, err := db.Attach(ctx, url, db.HubSet)
	if err != nil {
		return 0, err
	}
	defer d.Close()
	ledger, err := db.ReadMigrationLedger(ctx, d)
	if err != nil {
		return 0, err
	}
	return ledger.Generation(track), nil
}

func exclusiveHubProgram(ctx context.Context, services serviceFinder, target string) bool {
	target = resolvedPath(target)
	for _, scope := range services.scopes {
		for name, unit := range scope.units() {
			for _, start := range unitExecStarts(unit.path, unit.dropins) {
				if resolvedPath(execProgram(start, services.home)) != target {
					continue
				}
				args, err := shlex.Split(strings.TrimLeft(start, "-@:+!"), true)
				if (err != nil || len(args) > 1 && args[1] == "node") && services.counts(scope.user, name) {
					return false
				}
			}
		}
	}
	for _, dir := range services.plists {
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			if filepath.Ext(entry.Name()) != ".plist" {
				continue
			}
			job, ok := readLaunchdJob(filepath.Join(dir, entry.Name()))
			if ok && !job.disabled && len(job.args) > 1 && job.args[1] == "node" &&
				resolvedPath(homePath(job.args[0], services.home)) == target {
				return false
			}
		}
	}
	switch runtime.GOOS {
	case "linux":
		return noLinuxNodeShares(target)
	case "darwin":
		out, err := exec.CommandContext(ctx, "/bin/ps", "-axo", "args=").Output()
		if err != nil {
			return false
		}
		node := target + " node"
		for line := range strings.SplitSeq(string(out), "\n") {
			if line == node || strings.HasPrefix(line, node+" ") {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func noLinuxNodeShares(target string) bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		base := filepath.Join("/proc", entry.Name())
		exe, err := os.Readlink(filepath.Join(base, "exe"))
		if err != nil || strings.TrimSuffix(exe, " (deleted)") != target {
			continue
		}
		args, err := os.ReadFile(filepath.Join(base, "cmdline"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false
		}
		fields := bytes.SplitN(args, []byte{0}, 3)
		if len(fields) > 1 && string(fields[1]) == "node" {
			return false
		}
	}
	return true
}
