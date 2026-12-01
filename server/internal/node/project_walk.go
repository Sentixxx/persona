package node

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const projectDirectoryCacheSize = 8192

// projectDirectoryCache keeps directory entries only. A transcript can grow
// without changing its parent directory, so callers still stat each file.
type projectDirectoryCache struct {
	mu   sync.Mutex
	dirs *lru[string, projectDirectory]
}

type projectDirectory struct {
	info    os.FileInfo
	entries []os.DirEntry
}

func (c *projectDirectoryCache) readDir(path string) []os.DirEntry {
	if c == nil {
		entries, _ := os.ReadDir(path)
		return entries
	}
	st, statErr := os.Stat(path)
	c.mu.Lock()
	if c.dirs == nil {
		c.dirs = newLRU[string, projectDirectory](projectDirectoryCacheSize)
	}
	if statErr != nil || !st.IsDir() {
		c.dirs.delete(path)
		c.mu.Unlock()
		return nil
	}
	if old, ok := c.dirs.get(path); ok && sameFileRead(old.info, st) {
		c.mu.Unlock()
		return old.entries
	}
	c.dirs.delete(path)
	c.mu.Unlock()

	entries, err := os.ReadDir(path)
	// Re-list a recently modified directory until its stamp is old enough to
	// distinguish two changes within one tick of the filesystem clock.
	if err == nil && time.Since(st.ModTime()) > claudeFileRacy {
		if after, err := os.Stat(path); err == nil && sameFileRead(st, after) {
			c.mu.Lock()
			c.dirs.put(path, projectDirectory{info: after, entries: entries})
			c.mu.Unlock()
		}
	}
	return entries
}

// projectTranscripts lists what globProjects("*", "*.jsonl"), globProjects("*", "*", "subagents", "*.jsonl") and
// globProjects("*", "*", "subagents", "workflows", "*", "agent-*.jsonl") list, in the same order: every projects
// directory's transcripts, then every one's subagent transcripts, then the transcripts of its workflow runs' agents
// (workflows.go; the usage meter missed them until #9255). The usage meter asks for them every 10 seconds; globs read each
// projects directory once per pattern, and stat every transcript to learn it is not a directory. One walk reads each
// directory once and takes that from the directory entry (walkProjects).
func (n *Node) projectTranscripts() []string {
	var mains, subs, flows []string
	for _, p := range n.projectDirs() {
		if n.sessionScope != nil && !sessionScopeWithin(n.sessionScope.claude, p) {
			continue
		}
		var m, s, f []string
		if hasGlobMeta(p) { // the globs would read p as a pattern: let them
			m, _ = filepath.Glob(filepath.Join(p, "*", "*.jsonl"))
			s, _ = filepath.Glob(filepath.Join(p, "*", "*", "subagents", "*.jsonl"))
			f, _ = filepath.Glob(filepath.Join(p, "*", "*", "subagents", "workflows", "*", "agent-*.jsonl"))
		} else {
			m, s, f = n.projectDirectories.walk(filepath.Clean(p), true)
		}
		for _, path := range m {
			if n.scopedTranscript(path) {
				mains = append(mains, path)
			}
		}
		for _, path := range s {
			if n.scopedTranscript(path) {
				subs = append(subs, path)
			}
		}
		for _, path := range f {
			if n.scopedTranscript(path) {
				flows = append(flows, path)
			}
		}
	}
	return append(append(mains, subs...), flows...)
}

// walkProjects returns what filepath.Glob returns for root/*/*.jsonl (mains), root/*/*/subagents/*.jsonl (subs) and
// root/*/*/subagents/workflows/*/agent-*.jsonl (flows: a workflow run's agents), root holding no glob metacharacters:
// the same names in the same order (sorted per directory, as Glob reads them), any kind of file matching the last
// part. Glob stats each candidate directory; here a directory entry that is a regular file is passed over without one,
// a directory is read at once, and only anything else (a symlink, or a kind the system does not report) is stat'ed
// first, so a link reaches what Glob reaches through it.
func walkProjects(root string) (mains, subs, flows []string) {
	return (*projectDirectoryCache)(nil).walk(root, true)
}

func (c *projectDirectoryCache) walk(root string, nested bool) (mains, subs, flows []string) {
	projects := c.readDir(root)
	for _, project := range projects {
		dir := filepath.Join(root, project.Name())
		for _, e := range c.readDirFollowing(dir, project.Type()) {
			path := filepath.Join(dir, e.Name())
			if strings.HasSuffix(e.Name(), ".jsonl") {
				mains = append(mains, path)
			}
			if !nested {
				continue
			}
			for _, sub := range c.readDirFollowing(path, e.Type()) {
				if sub.Name() != "subagents" {
					continue
				}
				agents := filepath.Join(path, sub.Name())
				for _, a := range c.readDirFollowing(agents, sub.Type()) {
					if strings.HasSuffix(a.Name(), ".jsonl") {
						subs = append(subs, filepath.Join(agents, a.Name()))
					}
					if a.Name() != "workflows" {
						continue
					}
					runs := filepath.Join(agents, a.Name())
					for _, run := range c.readDirFollowing(runs, a.Type()) {
						dir := filepath.Join(runs, run.Name())
						for _, f := range c.readDirFollowing(dir, run.Type()) {
							if strings.HasPrefix(f.Name(), "agent-") && strings.HasSuffix(f.Name(), ".jsonl") {
								flows = append(flows, filepath.Join(dir, f.Name()))
							}
						}
					}
				}
			}
		}
	}
	return mains, subs, flows
}

// readDirFollowing reads path, a directory entry of type typ, if it is a directory or leads to one; Glob reads the same
// ones (os.Stat, then the directory). A regular file needs no stat to be passed over.
func (c *projectDirectoryCache) readDirFollowing(path string, typ fs.FileMode) []os.DirEntry {
	switch {
	case typ.IsRegular():
		return nil
	case c == nil && typ != fs.ModeDir:
		if st, err := os.Stat(path); err != nil || !st.IsDir() {
			return nil
		}
	}
	// Like Glob, keep the names read before an error.
	return c.readDir(path)
}

// hasGlobMeta reports whether path holds a character filepath.Glob treats as a pattern (its hasMeta).
func hasGlobMeta(path string) bool {
	meta := `*?[\`
	if runtime.GOOS == "windows" {
		meta = `*?[`
	}
	return strings.ContainsAny(path, meta)
}
