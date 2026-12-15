package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWorktreeNodeCacheToggleOffIsNoOp(t *testing.T) {
	repo := initTestGitRepoWithNodeWeb(t)
	wt := filepath.Join(t.TempDir(), "wt-off")
	runGitTest(t, repo, "worktree", "add", "-b", "feat/node-off", wt)

	n := &Node{} // worktreeBuildCache defaults to false
	n.copyLocalFiles(t.Context(), repo, wt)
	if _, err := os.Stat(filepath.Join(wt, "web", "node_modules")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no web/node_modules when toggle is off, got err=%v", err)
	}
}

func TestWorktreeCacheFallbackCopiesIsolateWrites(t *testing.T) {
	for _, kind := range []string{"cargo", "node"} {
		t.Run(kind, func(t *testing.T) {
			cache := t.TempDir()
			name := filepath.Join("deps", "library.rlib")
			if kind == "node" {
				name = filepath.Join("package", "index.js")
			}
			original := filepath.Join(cache, name)
			if err := os.MkdirAll(filepath.Dir(original), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(original, []byte("original"), 0555); err != nil {
				t.Fatal(err)
			}
			seed := func() string {
				t.Helper()
				stage := t.TempDir()
				var err error
				if kind == "node" {
					err = copyNodeModulesTree(t.Context(), cache, stage, false)
				} else {
					err = seedExt4FromCache(t.Context(), cache, stage)
				}
				if err != nil {
					t.Fatal(err)
				}
				return filepath.Join(stage, name)
			}
			first, second := seed(), seed()
			file := func(path string) os.FileInfo {
				t.Helper()
				info, err := os.Stat(path)
				if err != nil || info.Mode().Perm() != 0555 {
					t.Fatalf("expected a read-only executable: %v, %v", info, err)
				}
				return info
			}
			if os.SameFile(file(original), file(first)) || os.SameFile(file(first), file(second)) || os.SameFile(file(original), file(second)) {
				t.Fatal("cached artifact and worktrees must have independent inodes")
			}
			if err := os.Chmod(first, 0644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(first, []byte("changed"), 0644); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{original, second} {
				file(path)
				if data, err := os.ReadFile(path); err != nil || string(data) != "original" {
					t.Fatal("worktree mutation changed a sibling or the cache")
				}
			}
		})
	}
}

func TestWorktreeNodeCacheDistinguishesLocalAndSharedWrites(t *testing.T) {
	original := cloneEntry
	cloneEntry = func(context.Context, string, string, string) error { return errCloneUnsupported }
	t.Cleanup(func() { cloneEntry = original })
	repo := initTestGitRepoWithNodeWeb(t)
	node := &Node{}
	node.worktreeBuildCache.Store(true)
	seed := func(branch string) string {
		t.Helper()
		worktree := filepath.Join(t.TempDir(), branch)
		runGitTest(t, repo, "worktree", "add", "-b", branch, worktree)
		node.seedWorktreeNodeCaches(t.Context(), repo, worktree)
		return filepath.Join(worktree, "web", nodeModulesDirName)
	}
	file := func(dir string) string { return filepath.Join(dir, "vitest", "index.js") }
	change := func(path string) {
		t.Helper()
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("changed dependency"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	first := seed("first")
	common, _, err := resolveWorktreeGitInfo(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	cache := file(filepath.Join(common, targetCacheDirName, nodeModulesCacheKey(repo, "web"), nodeModulesDirName))
	originalData, err := os.ReadFile(cache)
	if err != nil {
		t.Fatal(err)
	}
	change(file(first))
	for _, path := range []string{cache, file(seed("second"))} {
		if data, err := os.ReadFile(path); err != nil || string(data) != string(originalData) {
			t.Fatal("a local edit affected a separate copy")
		}
	}
	change(cache)
	for _, branch := range []string{"writable", "refrozen"} {
		if branch == "refrozen" {
			if err := os.Chmod(cache, 0444); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := os.Lstat(seed(branch)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("seeded from a modified %s cache", branch)
		}
	}
}

func TestWorktreeNodeCacheRejectsForeignOrChangedSources(t *testing.T) {
	original := cloneEntry
	cloneEntry = func(context.Context, string, string, string) error { return errCloneUnsupported }
	t.Cleanup(func() { cloneEntry = original })
	repo := initTestGitRepoWithNodeWeb(t)
	foreign := initTestGitRepoWithNodeWeb(t)
	node := &Node{}
	node.worktreeBuildCache.Store(true)
	create := func(name string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		runGitTest(t, repo, "worktree", "add", "-b", name, path)
		return path
	}
	cold := func(src, dest string) {
		t.Helper()
		node.seedWorktreeNodeCaches(t.Context(), src, dest)
		if _, err := os.Lstat(filepath.Join(dest, "web", "node_modules")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected a cold start for %s, got %v", filepath.Base(dest), err)
		}
	}
	cold(foreign, create("different-repository"))
	warm := create("warm")
	node.seedWorktreeNodeCaches(t.Context(), repo, warm)
	for _, name := range []string{"package.json", "package-lock.json"} {
		dest := create("changed-" + name)
		if err := os.WriteFile(filepath.Join(dest, "web", name), []byte(`{"version":"2"}`), 0600); err != nil {
			t.Fatal(err)
		}
		cold(repo, dest)
	}
	changed := create("different-baseline")
	runGitTest(t, changed, "commit", "--allow-empty", "-m", "Change the worktree baseline")
	cold(repo, changed)
	commonDir, _, err := resolveWorktreeGitInfo(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(commonDir, targetCacheDirName, nodeModulesCacheKey(repo, "web"), nodeModulesDirName, "vitest", "index.js")
	if err := os.Chmod(shared, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shared, []byte("changed dependency"), 0644); err != nil {
		t.Fatal(err)
	}
	cold(repo, create("writable-shared-file"))
	if err := os.Chmod(shared, 0444); err != nil {
		t.Fatal(err)
	}
	cold(repo, create("changed-read-only-file"))
	if data, err := os.ReadFile(filepath.Join(warm, "web", nodeModulesDirName, "vitest", "index.js")); err != nil || string(data) != "export const v = 1;\n" {
		t.Fatalf("cache mutation reached the existing worktree: %q, %v", data, err)
	}
}

func TestWorktreeNodeCacheCowStripsMutableAndPrecedence(t *testing.T) {
	_ = fakeClone(t)
	repo := initTestGitRepoWithNodeWeb(t)

	n := &Node{}
	n.worktreeBuildCache.Store(true)

	wt1 := filepath.Join(t.TempDir(), "wt-node-cow")
	runGitTest(t, repo, "worktree", "add", "-b", "feat/node-cow", wt1)
	n.copyLocalFiles(t.Context(), repo, wt1)

	if _, err := os.Stat(filepath.Join(wt1, "web", "node_modules", targetCacheMarker)); err != nil {
		t.Fatalf("expected marker in seeded CoW node_modules: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt1, "web", "node_modules", "vitest", "index.js")); err != nil {
		t.Fatalf("expected package file in seeded node_modules: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt1, "web", "node_modules", ".vite")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected mutable .vite stripped in seeded node_modules, got err=%v", err)
	}
	if _, err := os.Lstat(filepath.Join(wt1, "web", "node_modules", ".bin", "escape")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cloned node_modules retained an external link")
	}

	// Verify explicit .worktreeclone keeps precedence over warm node cache.
	if err := os.WriteFile(filepath.Join(repo, ".worktreeclone"), []byte("web/node_modules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "web", "node_modules", "from-worktreeclone"), []byte("yes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wt2 := filepath.Join(t.TempDir(), "wt-node-clone-wins")
	runGitTest(t, repo, "worktree", "add", "-b", "feat/node-clone-wins", wt2)
	n.copyLocalFiles(t.Context(), repo, wt2)
	if _, err := os.Stat(filepath.Join(wt2, "web", "node_modules", "from-worktreeclone")); err != nil {
		t.Fatalf("expected .worktreeclone web/node_modules to win: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt2, "web", "node_modules", targetCacheMarker)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected warm node cache not to overwrite .worktreeclone, got err=%v", err)
	}
}

func TestWorktreeNodeCacheExt4CopySymlinkSafetyAndRollback(t *testing.T) {
	origClone := cloneEntry
	cloneEntry = func(context.Context, string, string, string) error { return errCloneUnsupported }
	defer func() { cloneEntry = origClone }()

	base := t.TempDir()
	repo := initTestGitRepoWithNodeWebIn(t, base)
	srcPkgFile := filepath.Join(repo, "web", "node_modules", "vitest", "index.js")

	n := &Node{home: base}
	n.worktreeBuildCache.Store(true)
	checkoutsDir := n.worktreesDir(nil, "repo")
	if err := os.MkdirAll(checkoutsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	wt1 := filepath.Join(checkoutsDir, "wt-node-1")
	runGitTest(t, repo, "worktree", "add", "-b", "feat/node-1", wt1)
	n.copyLocalFiles(t.Context(), repo, wt1)

	srcInfo, err := os.Stat(srcPkgFile)
	if err != nil || srcInfo.Mode()&0o200 == 0 {
		t.Fatalf("expected live source node_modules file to remain writable, got %v err=%v", srcInfo, err)
	}

	commonDir, _, err := resolveWorktreeGitInfo(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	cacheRoot := filepath.Join(commonDir, targetCacheDirName)
	cacheKey := nodeModulesCacheKey(repo, "web")
	cacheFile := filepath.Join(cacheRoot, cacheKey, "node_modules", "vitest", "index.js")
	wt1File := filepath.Join(wt1, "web", "node_modules", "vitest", "index.js")

	ci, err := os.Stat(cacheFile)
	if err != nil {
		t.Fatal(err)
	}
	wi, err := os.Stat(wt1File)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(ci, wi) || os.SameFile(srcInfo, wi) || os.SameFile(srcInfo, ci) {
		t.Fatal("the checkout, cache and seeded dependency must have separate inodes")
	}
	if ci.Mode()&0o222 != 0 || wi.Mode()&0o222 != 0 {
		t.Fatalf("expected read-only cache and copy, got %o and %o", ci.Mode(), wi.Mode())
	}
	binInfo, err := os.Stat(filepath.Join(wt1, "web", "node_modules", "vitest", "vitest.mjs"))
	if err != nil || binInfo.Mode()&0o222 != 0 || binInfo.Mode()&0o100 == 0 {
		t.Fatalf("expected bin script read-only + executable, got %v err=%v", binInfo, err)
	}
	lockInfo, err := os.Stat(filepath.Join(wt1, "web", "node_modules", ".package-lock.json"))
	if err != nil || lockInfo.Mode()&0o200 == 0 {
		t.Fatalf("expected .package-lock.json copied writable, got %v err=%v", lockInfo, err)
	}
	dirInfo, err := os.Stat(filepath.Join(wt1, "web", "node_modules", "vitest"))
	if err != nil || dirInfo.Mode().Perm()&0o200 == 0 {
		t.Fatalf("expected node_modules dirs writable 0755, got %v err=%v", dirInfo, err)
	}
	// Safe relative symlink inside .bin is preserved; escaping symlink is dropped.
	safeTarget, err := os.Readlink(filepath.Join(wt1, "web", "node_modules", ".bin", "vitest"))
	if err != nil || safeTarget != "../vitest/vitest.mjs" {
		t.Fatalf("expected safe relative .bin symlink preserved, got %q err=%v", safeTarget, err)
	}
	if _, err := os.Lstat(filepath.Join(wt1, "web", "node_modules", ".bin", "escape")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected escaping symlink stripped from node_modules, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(wt1, "web", "node_modules", ".vite")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected mutable .vite omitted on ext4 seed, got err=%v", err)
	}

	wt2 := filepath.Join(checkoutsDir, "wt-node-2")
	runGitTest(t, repo, "worktree", "add", "-b", "feat/node-2", wt2)
	n.copyLocalFiles(t.Context(), repo, wt2)
	wi2, err := os.Stat(filepath.Join(wt2, "web", "node_modules", "vitest", "index.js"))
	if err != nil || os.SameFile(ci, wi2) || os.SameFile(wi, wi2) || wi2.Mode()&0o222 != 0 {
		t.Fatalf("expected an independent read-only copy on a warm cache hit, got %v, %v", wi2, err)
	}

	// Verify node-* eviction bounds to maxWarmTargetCaches (2) independently from cargo-*.
	for i, name := range []string{"node-old1", "node-old2"} {
		d := filepath.Join(cacheRoot, name, "node_modules")
		_ = os.MkdirAll(d, 0o755)
		_ = writeTargetCacheMeta(filepath.Join(cacheRoot, name, targetCacheMetaFile), targetCacheMeta{
			Mode:      targetCacheModeExt4,
			UpdatedAt: time.Now().UTC().Add(time.Duration(i-10) * time.Minute),
		})
	}
	pruneWarmCachesByPrefix(cacheRoot, nodeCachePrefix, maxWarmTargetCaches)
	ents, _ := os.ReadDir(cacheRoot)
	nodeCount := 0
	for _, e := range ents {
		if e.IsDir() && strings.HasPrefix(e.Name(), nodeCachePrefix) {
			nodeCount++
		}
	}
	if nodeCount != maxWarmTargetCaches {
		t.Fatalf("expected %d node-* cache entries after prune, got %d", maxWarmTargetCaches, nodeCount)
	}

	// Lock a subdir inside seeded wt2/web/node_modules, toggle Lab off, and verify worktreeRemove cleans cleanly.
	lockedDir := filepath.Join(wt2, "web", "node_modules", "vitest", "locked")
	_ = os.MkdirAll(lockedDir, 0o755)
	_ = os.WriteFile(filepath.Join(lockedDir, "RO.js"), []byte("x"), 0o444)
	_ = os.Chmod(lockedDir, 0o555)
	n.worktreeBuildCache.Store(false)
	if _, err := n.worktreeRemove(t.Context(), "", wt2, false, false); err != nil {
		t.Fatalf("expected lossless rollback removal on seeded node_modules worktree: %v", err)
	}
}

func initTestGitRepoWithNodeWeb(t *testing.T) string {
	t.Helper()
	return initTestGitRepoWithNodeWebIn(t, t.TempDir())
}

func initTestGitRepoWithNodeWebIn(t *testing.T, base string) string {
	t.Helper()
	repo := filepath.Join(base, "repo")
	nm := filepath.Join(repo, "web", "node_modules")
	for _, d := range []string{
		filepath.Join(nm, "vitest"),
		filepath.Join(nm, ".bin"),
		filepath.Join(nm, ".vite"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("web/node_modules/\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "web", "package.json"), []byte(`{"name":"persona-web","version":"0.1.0"}`), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "web", "package-lock.json"), []byte(`{"name":"persona-web","lockfileVersion":3}`), 0o644)
	_ = os.WriteFile(filepath.Join(nm, ".package-lock.json"), []byte(`{"lockfileVersion":3}`), 0o644)
	_ = os.WriteFile(filepath.Join(nm, "vitest", "index.js"), []byte("export const v = 1;\n"), 0o644)
	_ = os.WriteFile(filepath.Join(nm, "vitest", "vitest.mjs"), []byte("#!/usr/bin/env node\n"), 0o755)
	_ = os.WriteFile(filepath.Join(nm, ".vite", "deps.json"), []byte("{}"), 0o644)
	_ = os.Symlink("../vitest/vitest.mjs", filepath.Join(nm, ".bin", "vitest"))
	_ = os.Symlink("../../../outside-secret", filepath.Join(nm, ".bin", "escape"))
	runGitTest(t, repo, "init", "-b", "main")
	runGitTest(t, repo, "config", "user.email", "test@example.com")
	runGitTest(t, repo, "config", "user.name", "Test")
	runGitTest(t, repo, "add", ".")
	runGitTest(t, repo, "commit", "-m", "initial web repo")
	return repo
}
