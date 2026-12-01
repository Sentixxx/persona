package assistantskills

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The Agents' plugin (claude --plugin-dir, node/agentplugin.go) lives in versioned directories under the node's
// agent-plugin directory, root/<version>/ with version the built-ins' hash (builtinVersion), since #16265. Each is
// written once and never changed in place: a session started with --plugin-dir root/<version> keeps the skills, and
// the exact script path its no-ask rule names, while a newer binary writes the next version beside it. A new start or a
// resume takes the current one (PluginPath). The current version and the one before it are kept; older ones, and the
// unversioned plugin nodes before #16265 wrote into root itself, are removed best-effort.

// pluginManifest is the plugin's .claude-plugin/plugin.json.
const pluginManifest = `{
  "name": "persona",
  "description": "Persona's skills for the agents it starts (docs/assistant/office.md)",
  "version": "%s"
}
`

const (
	pluginVersions = ".persona-plugin-versions" // in root: the versions written there, newest first, one per line
	// unversionedPlugin stands for the plugin a node before #16265 wrote into root itself, in pluginVersions.
	unversionedPlugin = "."
	// stagingFor is how long a staging directory may stay before WritePlugin takes it for a crashed writer's.
	stagingFor = time.Hour
)

// PluginPath is the directory of the current version of the plugin under root: what a start passes to --plugin-dir.
func PluginPath(root string) string { return filepath.Join(root, builtinVersion()) }

// pluginFiles are the plugin's files, by slash path inside its version directory.
func pluginFiles() map[string][]byte {
	want := builtinVersion()
	files := map[string][]byte{
		builtinStamp:                 []byte(want + "\n"),
		".claude-plugin/plugin.json": []byte(fmt.Sprintf(pluginManifest, want)),
	}
	for _, name := range ForAgents {
		_ = fs.WalkDir(builtin, name, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				b, _ := fs.ReadFile(builtin, p)
				files["skills/"+p] = b
			}
			return err
		})
	}
	return files
}

// PluginIssues says what differs between root and what WritePlugin would make there, as slash-separated paths under
// root: nil when the current version is in place. "missing" alone when there is no current version; "unversioned" alone
// when only the plugin of a node before #16265 is there; "not a directory <version>" when the current version's path
// is a link or a file, which the node did not write. It reads, never writes.
func PluginIssues(root string) []string {
	version := builtinVersion()
	dir := filepath.Join(root, version)
	if _, err := os.Lstat(dir); err != nil {
		if hasUnversionedPlugin(root) {
			return []string{"unversioned"}
		}
		return []string{"missing"}
	}
	if !isCopy(dir) {
		return []string{"not a directory " + version}
	}
	var issues []string
	for rel, b := range pluginFiles() {
		got, ok := readRegular(filepath.Join(dir, filepath.FromSlash(rel)))
		switch {
		case !ok:
			issues = append(issues, "missing "+version+"/"+rel)
		case !bytes.Equal(got, b):
			issues = append(issues, "differs "+version+"/"+rel)
		}
	}
	slices.Sort(issues)
	return issues
}

// hasUnversionedPlugin: root holds the plugin a node before #16265 wrote there.
func hasUnversionedPlugin(root string) bool {
	_, ok := readRegular(filepath.Join(root, ".claude-plugin", "plugin.json"))
	return ok
}

// WritePlugin makes PluginPath(root) the Claude Code plugin the Agents Persona starts load: the ForAgents built-in
// skills under skills/. It writes the version only when it is not in place (PluginIssues), staged beside it and
// renamed in whole, so a session never sees half of one; a version already in place is never touched. Then it records
// the version and removes the ones before the previous version (prunePlugins).
func WritePlugin(root string) error {
	if st, err := os.Lstat(root); err == nil && !st.IsDir() {
		if err := os.Remove(root); err != nil { // a link or a file: not the node's directory
			return err
		}
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	if len(PluginIssues(root)) != 0 {
		if err := writePluginVersion(root); err != nil {
			return err
		}
	}
	return prunePlugins(root)
}

func writePluginVersion(root string) error {
	dir := PluginPath(root)
	tmp, err := os.MkdirTemp(root, ".stage-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	for rel, b := range pluginFiles() {
		out := filepath.Join(tmp, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(rel, ".sh") {
			mode = 0o755
		}
		if err := os.WriteFile(out, b, mode); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(dir); err == nil {
		if len(PluginIssues(root)) == 0 {
			return nil // another writer (a node start, doctor --fix) put the same version in meanwhile
		}
		// A damaged or foreign copy of this version: moved aside first, as a running session may still read it.
		old, err := os.MkdirTemp(root, ".old-*")
		if err != nil {
			return err
		}
		_ = os.Remove(old)
		if err := os.Rename(dir, old); err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(old) }()
	}
	return os.Rename(tmp, dir)
}

// prunePlugins records the current version first in root's pluginVersions, with the previous one after it, and removes
// every other version under root, the unversioned plugin among them once it is not the previous one, and what
// interrupted writers left. Removal is best-effort: a file in use stays (Windows) until the next time.
func prunePlugins(root string) error {
	current := builtinVersion()
	var written []string
	if b, ok := readRegular(filepath.Join(root, pluginVersions)); ok {
		written = strings.Fields(string(b))
	} else if hasUnversionedPlugin(root) {
		written = []string{unversionedPlugin}
	}
	keep := []string{current}
	if i := slices.IndexFunc(written, func(v string) bool { return v != current && (v == unversionedPlugin || pluginVersionName(v)) }); i >= 0 {
		keep = append(keep, written[i])
	}
	if !slices.Equal(written, keep) {
		if err := writeFileAtomic(filepath.Join(root, pluginVersions), []byte(strings.Join(keep, "\n")+"\n"), 0o644); err != nil {
			return err
		}
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		name, at := e.Name(), filepath.Join(root, e.Name())
		switch {
		case strings.HasPrefix(name, ".old-"):
			_ = os.RemoveAll(at)
		case strings.HasPrefix(name, ".stage-"):
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > stagingFor {
				_ = os.RemoveAll(at)
			}
		case pluginVersionName(name) && !slices.Contains(keep, name):
			_ = os.RemoveAll(at)
		}
	}
	if !slices.Contains(keep, unversionedPlugin) {
		for _, rel := range []string{".claude-plugin", "skills", builtinStamp} {
			_ = os.RemoveAll(filepath.Join(root, rel))
		}
	}
	// What a node before #16265 left beside root when its swap was interrupted.
	_ = os.RemoveAll(root + ".new")
	_ = os.RemoveAll(root + ".old")
	return nil
}

// pluginVersionName: name is a version directory's name, builtinVersion's form (12 lower-case hex digits).
func pluginVersionName(name string) bool {
	return len(name) == 12 && strings.IndexFunc(name, func(r rune) bool { return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') }) < 0
}
