package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const agyDesktopRuntimeID = "antigravity-desktop"

// agyDesktopHubPIDsOf is swapped by unit tests to inject deterministic desktop host PIDs without touching disk.
var agyDesktopHubPIDsOf = readAgyDesktopHubPIDs

func (n *Node) agyDesktopHostPIDs() []int {
	if n == nil || n.home == "" || agyDesktopHubPIDsOf == nil {
		return nil
	}
	return agyDesktopHubPIDsOf(n.home)
}

// readAgyDesktopHubPIDs reads the local Antigravity Desktop daemon descriptors under ~/.gemini/antigravity/daemon/hub_<port>.json
// using the same ownership, permission, size, and filename invariants as the desktop companion.
func readAgyDesktopHubPIDs(home string) []int {
	if home == "" {
		return nil
	}
	dir := filepath.Join(home, ".gemini", "antigravity", "daemon")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var pids []int
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "hub_") || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 16384 {
			continue
		}
		if !agyDesktopFileOwnedByCurrentUser(info) {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var hub struct {
			PID       int    `json:"pid"`
			HTTPPort  int    `json:"httpPort"`
			CSRFToken string `json:"csrfToken"`
		}
		if json.Unmarshal(raw, &hub) != nil {
			continue
		}
		if hub.PID <= 1 || hub.HTTPPort < 1 || hub.HTTPPort > 65535 || hub.CSRFToken == "" {
			continue
		}
		if name != fmt.Sprintf("hub_%d.json", hub.HTTPPort) {
			continue
		}
		pids = append(pids, hub.PID)
	}
	return cleanHostPIDs(pids)
}
