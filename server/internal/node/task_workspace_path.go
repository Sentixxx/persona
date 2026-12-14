package node

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// workspaceDiskCase spells each existing component of an absolute, clean path
// the way its directory stores it. On a case-insensitive volume (the default on
// macOS and Windows) "~/workspace" opens "~/Workspace", but Git reports the
// stored spelling, so a plan frozen with the typed spelling never compares
// equal to what Git says about it. Components that do not exist yet, and
// everything after a symbolic link, are kept as given: the path checks that
// run later must still see them.
func workspaceDiskCase(path string) string {
	return workspaceDiskCaseIn(path, nil)
}

// workspaceDiskCaseIn spells the path like workspaceDiskCase, with one lookup
// per (on-disk parent, typed component) per pass, including misses. A nil pass
// looks up each component fresh. If a component is replaced by a symlink after
// its first lookup, the pass still uses that result, so the walk may continue
// below it for the rest of the pass.
func workspaceDiskCaseIn(path string, pass *codexListPass) string {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return path
	}
	vol := filepath.VolumeName(path)
	sep := string(filepath.Separator)
	out := vol + sep
	parts := strings.Split(strings.TrimPrefix(path[len(vol):], sep), sep)
	for i, part := range parts {
		if part == "" {
			continue
		}
		stored := pass.storedName(out, part)
		if !stored.exists {
			return filepath.Join(append([]string{out}, parts[i:]...)...)
		}
		out = filepath.Join(out, stored.name)
		if stored.symlink {
			return filepath.Join(append([]string{out}, parts[i+1:]...)...)
		}
	}
	return out
}

type storedNameKey struct{ dir, part string }

type storedName struct {
	name    string
	symlink bool
	exists  bool
}

// storedName keeps the first lookup of a component in its respelled parent for this pass, including misses.
func (p *codexListPass) storedName(dir, part string) storedName {
	if p == nil {
		return lookupStoredName(dir, part)
	}
	key := storedNameKey{dir, part}
	stored, ok := p.storedNames[key]
	if !ok {
		stored = lookupStoredName(dir, part)
		if p.storedNames == nil {
			p.storedNames = make(map[storedNameKey]storedName)
		}
		p.storedNames[key] = stored
	}
	return stored
}

func lookupStoredName(dir, part string) storedName {
	st, err := os.Lstat(filepath.Join(dir, part))
	if err != nil {
		return storedName{}
	}
	name := workspaceStoredName(dir, part, st)
	return storedName{name: name, symlink: st.Mode()&os.ModeSymlink != 0, exists: true}
}

// workspaceStoredName is the entry of dir that is the same file as name. A
// case-sensitive volume has no such entry under a different spelling.
func workspaceStoredName(dir, name string, st os.FileInfo) string {
	// name already resolved to st. For an ASCII name, if the same name with
	// every letter's case flipped is not that file, dir is case-sensitive and
	// name is stored as typed, so the directory listing (hot on agent polls)
	// can be skipped. Non-ASCII names keep the listing: volumes fold some
	// letters (dotless i, sharp s) differently from Go's simple case mapping.
	if isASCII(name) {
		flipped := flipLetterCase(name)
		if flipped == name {
			return name
		}
		if other, err := os.Lstat(filepath.Join(dir, flipped)); err != nil || !os.SameFile(st, other) {
			return name
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return name
	}
	for _, entry := range entries {
		if entry.Name() == name {
			return name
		}
	}
	for _, entry := range entries {
		if !strings.EqualFold(entry.Name(), name) {
			continue
		}
		if other, err := os.Lstat(filepath.Join(dir, entry.Name())); err == nil && os.SameFile(st, other) {
			return entry.Name()
		}
	}
	return name
}

// workspaceSamePath reports whether two absolute paths that differ at most in
// letter case name the same existing file. Git reports a worktree's top level
// with the stored spelling and lists it with the spelling it was created with;
// on a case-insensitive volume both are the same directory. Paths that differ
// in anything but case are never the same here, which keeps the layout checks
// as strict about symlinks, mounts and moved directories as an exact match.
func workspaceSamePath(a, b string) bool {
	if a == b {
		return true
	}
	if !strings.EqualFold(a, b) {
		return false
	}
	sa, err := os.Lstat(a)
	if err != nil {
		return false
	}
	sb, err := os.Lstat(b)
	return err == nil && os.SameFile(sa, sb)
}

// flipLetterCase swaps upper and lower case of every letter that has a
// single-rune counterpart; other runes are kept.
func flipLetterCase(s string) string {
	return strings.Map(func(r rune) rune {
		if u := unicode.ToUpper(r); u != r {
			return u
		}
		return unicode.ToLower(r)
	}, s)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}
