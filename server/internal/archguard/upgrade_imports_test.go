package archguard

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestUpgradeImportsStayAtInstallationEntryPoints(t *testing.T) {
	const upgrade = "internal/upgrade"
	for _, file := range scanGoFiles(t, filepath.Join("..", "..")) {
		if under(file.pkg, upgrade) {
			continue
		}
		switch file.pkg {
		case "cmd/personad", "cmd/persona-hub", "cmd/persona-manager", "internal/hubcli", "internal/managercli":
			continue
		}
		for _, imp := range file.imports {
			if rel, ok := strings.CutPrefix(imp, modulePath); ok && under(rel, upgrade) {
				t.Errorf("%s/%s imports %s: register upgrade checks and migrations at an installation entry point", file.pkg, file.name, rel)
			}
		}
	}
}
