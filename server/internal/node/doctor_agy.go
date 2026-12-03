package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

const legacyAgyLaunchAgentCheck = "agy-legacy-launchagent"

func checkLegacyAgyLaunchAgents(opts DoctorOptions) (DoctorCheck, bool) {
	if opts.LegacyAgyLaunchAgentsDir == "" {
		return DoctorCheck{}, false
	}
	entries, err := os.ReadDir(opts.LegacyAgyLaunchAgentsDir)
	if err != nil {
		return DoctorCheck{}, false
	}
	var items []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".plist") {
			continue
		}
		if strings.HasPrefix(name, "io.persona.antigravity-companion") || strings.HasPrefix(name, "com.persona.antigravity") {
			items = append(items, name)
		}
	}
	if len(items) == 0 {
		return DoctorCheck{}, false
	}
	return DoctorCheck{Name: legacyAgyLaunchAgentCheck, Status: DoctorWarn, Items: items,
		Detail: i18n.T(opts.Lang, "node-doctor.agy_legacy_launchagent_warn", i18n.Args{"count": len(items)}),
		Hint:   i18n.T(opts.Lang, "node-doctor.agy_legacy_launchagent_hint")}, true
}

func fixLegacyAgyLaunchAgents(ctx context.Context, opts DoctorOptions, items []string) bool {
	if !opts.Fix || opts.InsideNode {
		return false
	}
	domain := launchdDomain()
	if i := strings.LastIndex(opts.LaunchdTarget, "/"); i > 0 {
		domain = opts.LaunchdTarget[:i]
	}
	fixed := false
	for _, name := range items {
		if opts.Launchctl != nil {
			stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			out, err := opts.Launchctl(stopCtx, "bootout", domain+"/"+strings.TrimSuffix(name, ".plist"))
			cancel()
			if err != nil && !launchctlNotLoaded(out, err) {
				continue
			}
		}
		path := filepath.Join(opts.LegacyAgyLaunchAgentsDir, name)
		if err := os.Rename(path, path+".disabled"); err == nil {
			fixed = true
		} else if err := os.Remove(path); err == nil {
			fixed = true
		}
	}
	return fixed
}

func launchctlNotLoaded(out string, err error) bool {
	msg := strings.ToLower(out + " " + err.Error())
	return strings.Contains(msg, "could not find service") ||
		strings.Contains(msg, "no such process") ||
		strings.Contains(msg, "not loaded") ||
		strings.Contains(msg, "exit status 3") ||
		strings.Contains(msg, "exit status 113")
}
