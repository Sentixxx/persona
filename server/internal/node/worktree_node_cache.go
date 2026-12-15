package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	nodeModulesDirName      = "node_modules"
	nodeCachePrefix         = "node-"
	nodeModulesCacheTimeout = 90 * time.Second
)

var nodeLockfileNames = []string{
	"package-lock.json",
	"pnpm-lock.yaml",
	"yarn.lock",
	"bun.lock",
	"bun.lockb",
}

var mutableNodeModulesDirs = map[string]bool{
	".vite":         true,
	".vite-temp":    true,
	".cache":        true,
	".tmp":          true,
	".turbo":        true,
	".parcel-cache": true,
	".next":         true,
	".eslintcache":  true,
}

func (n *Node) seedWorktreeNodeCaches(ctx context.Context, src, dest string) {
	if n == nil || !n.worktreeBuildCache.Load() || dest == "" {
		return
	}
	pkgRels := discoverNodePackageDirs(dest)
	if len(pkgRels) == 0 {
		return
	}

	cctx, cancel := context.WithTimeout(ctx, nodeModulesCacheTimeout)
	defer cancel()

	commonDir, headCommit, err := resolveWorktreeGitInfo(cctx, dest)
	if err != nil {
		n.logf("worktree %s: skip node_modules cache seed: %v", dest, err)
		return
	}
	cacheRoot := filepath.Join(commonDir, targetCacheDirName)
	cleanStaleTargetStages(cacheRoot)
	var sameSource bool
	if src != "" {
		sourceCommon, sourceHead, sourceErr := resolveWorktreeGitInfo(cctx, src)
		sameSource = sourceErr == nil && sourceCommon == commonDir && sourceHead == headCommit
	}

	for _, rel := range pkgRels {
		if err := cctx.Err(); err != nil {
			return
		}
		destPkg := pkgSubdirPath(dest, rel)
		destNM := filepath.Join(destPkg, nodeModulesDirName)
		if _, err := os.Lstat(destNM); err == nil || !errors.Is(err, os.ErrNotExist) {
			continue // preserve explicit .worktreeclone or existing node_modules
		}
		key := nodeModulesCacheKey(dest, rel)
		if key == "" {
			continue
		}
		srcNM := filepath.Join(pkgSubdirPath(src, rel), nodeModulesDirName)
		cacheDir := filepath.Join(cacheRoot, key)
		hasWarmCache := isDir(filepath.Join(cacheDir, nodeModulesDirName))
		hasLiveSrc := sameSource && isDir(filepath.Dir(srcNM)) && isDir(srcNM) && nodeModulesCacheKey(src, rel) == key
		if !hasWarmCache && !hasLiveSrc {
			continue
		}
		if err := os.MkdirAll(cacheRoot, 0o755); err != nil {
			n.logf("worktree %s: mkdir node_modules cache root: %v", destPkg, err)
			continue
		}

		var seeded bool
		if lerr := withTargetCacheLock(targetCacheLockPath(cacheRoot, key), func() error {
			if meta, merr := readTargetCacheMeta(filepath.Join(cacheDir, targetCacheMetaFile)); merr == nil && isDir(filepath.Join(cacheDir, nodeModulesDirName)) {
				if meta.BaseCommit != headCommit {
					return nil
				}
				if serr := seedNodeModulesFromCache(cctx, cacheDir, destPkg, meta); serr != nil {
					n.logf("worktree %s: seed node_modules %s (%s): %v", destPkg, key, meta.Mode, serr)
				} else {
					seeded = true
				}
				return nil
			}
			if hasLiveSrc {
				if serr := seedNodeModulesFromLiveCheckout(cctx, srcPkgDir(src, rel), destPkg, cacheRoot, key, headCommit); serr != nil {
					n.logf("worktree %s: seed node_modules from %s: %v", destPkg, srcNM, serr)
				} else {
					seeded = true
				}
			}
			return nil
		}); lerr != nil {
			n.logf("worktree %s: lock node_modules %s: %v", destPkg, key, lerr)
		}
		if seeded {
			pruneWarmCachesByPrefix(cacheRoot, nodeCachePrefix, maxWarmTargetCaches)
		}
	}
}

func (n *Node) harvestWorktreeNodeCaches(ctx context.Context, wtDir string) {
	if n == nil || !n.worktreeBuildCache.Load() || wtDir == "" {
		return
	}
	pkgRels := discoverNodePackageDirs(wtDir)
	if len(pkgRels) == 0 {
		return
	}

	cctx, cancel := context.WithTimeout(ctx, nodeModulesCacheTimeout)
	defer cancel()

	commonDir, headCommit, err := resolveWorktreeGitInfo(cctx, wtDir)
	if err != nil {
		n.logf("worktree %s: skip node_modules cache harvest: %v", wtDir, err)
		return
	}
	cacheRoot := filepath.Join(commonDir, targetCacheDirName)
	if err := os.MkdirAll(cacheRoot, 0o755); err != nil {
		n.logf("worktree %s: mkdir node_modules cache root: %v", wtDir, err)
		return
	}
	cleanStaleTargetStages(cacheRoot)

	for _, rel := range pkgRels {
		if err := cctx.Err(); err != nil {
			return
		}
		wtPkg := pkgSubdirPath(wtDir, rel)
		wtNM := filepath.Join(wtPkg, nodeModulesDirName)
		if !isDir(wtNM) {
			continue
		}
		key := nodeModulesCacheKey(wtDir, rel)
		if key == "" {
			continue
		}
		if err := withTargetCacheLock(targetCacheLockPath(cacheRoot, key), func() error {
			return harvestNodeModulesIntoCache(cctx, wtPkg, cacheRoot, key, headCommit)
		}); err != nil {
			n.logf("worktree %s: harvest node_modules %s: %v", wtPkg, key, err)
			continue
		}
		pruneWarmCachesByPrefix(cacheRoot, nodeCachePrefix, maxWarmTargetCaches)
	}
}

func seededNodeModulesPaths(wtPath string) []string {
	if wtPath == "" {
		return nil
	}
	var out []string
	for _, rel := range candidateNodePackageDirs(wtPath) {
		nmDir := filepath.Join(pkgSubdirPath(wtPath, rel), nodeModulesDirName)
		if isDir(nmDir) && isCacheRegularFile(filepath.Join(nmDir, targetCacheMarker)) {
			out = append(out, nmDir)
		}
	}
	return out
}

func discoverNodePackageDirs(wtRoot string) []string {
	var out []string
	for _, rel := range candidateNodePackageDirs(wtRoot) {
		pkgDir := pkgSubdirPath(wtRoot, rel)
		if !isCacheRegularFile(filepath.Join(pkgDir, "package.json")) {
			continue
		}
		for _, lockName := range nodeLockfileNames {
			if isCacheRegularFile(filepath.Join(pkgDir, lockName)) {
				out = append(out, rel)
				break
			}
		}
	}
	return out
}

func candidateNodePackageDirs(wtRoot string) []string {
	rels := []string{"."}
	entries, err := os.ReadDir(wtRoot)
	if err != nil {
		return rels
	}
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || strings.HasPrefix(name, ".") || name == nodeModulesDirName || name == "target" {
			continue
		}
		rels = append(rels, name)
	}
	return rels
}

func pkgSubdirPath(root, rel string) string {
	if rel == "." || rel == "" {
		return root
	}
	return filepath.Join(root, rel)
}

func srcPkgDir(src, rel string) string {
	return pkgSubdirPath(src, rel)
}

func nodeModulesCacheKey(wtRoot, rel string) string {
	pkgDir := pkgSubdirPath(wtRoot, rel)
	names := []string{"package.json"}
	for _, lockName := range nodeLockfileNames {
		if _, err := os.Lstat(filepath.Join(pkgDir, lockName)); !errors.Is(err, os.ErrNotExist) {
			names = append(names, lockName)
		}
	}
	if len(names) < 2 {
		return ""
	}
	location := sha256.Sum256([]byte(rel))
	return dependencyCacheKey(pkgDir, nodeCachePrefix+hex.EncodeToString(location[:8])+"-", names)
}

func seedNodeModulesFromLiveCheckout(ctx context.Context, srcPkg, destPkg, cacheRoot, key, headCommit string) error {
	if err := os.MkdirAll(cacheRoot, 0o755); err != nil {
		return err
	}
	stageDest, err := os.MkdirTemp(destPkg, ".node-stage-")
	if err != nil {
		return err
	}
	defer removeTreeForced(stageDest)
	stageNM := filepath.Join(stageDest, nodeModulesDirName)

	if err := cloneEntry(ctx, srcPkg, stageDest, nodeModulesDirName); err == nil {
		if err := stripMutableNodeDirs(stageNM); err != nil {
			return err
		}
		_, _ = removeCloneLocks(ctx, stageNM)
		stripTargetCacheLocks(stageNM)
		if err := writeTargetCacheMarker(stageNM, targetCacheModeCow); err != nil {
			return err
		}
		if err := os.Rename(stageNM, filepath.Join(destPkg, nodeModulesDirName)); err != nil {
			return err
		}
		if stageCache, err := os.MkdirTemp(cacheRoot, ".stage-node-"); err == nil {
			defer removeTreeForced(stageCache)
			if cerr := cloneEntry(ctx, srcPkg, stageCache, nodeModulesDirName); cerr == nil {
				cacheNM := filepath.Join(stageCache, nodeModulesDirName)
				if err := stripMutableNodeDirs(cacheNM); err != nil {
					return err
				}
				_, _ = removeCloneLocks(ctx, cacheNM)
				stripTargetCacheLocks(cacheNM)
				_ = os.Remove(filepath.Join(cacheNM, targetCacheMarker))
				meta := targetCacheMeta{BaseCommit: headCommit, Mode: targetCacheModeCow, UpdatedAt: time.Now().UTC()}
				if merr := writeTargetCacheMeta(filepath.Join(stageCache, targetCacheMetaFile), meta); merr == nil {
					_ = swapStageDir(stageCache, filepath.Join(cacheRoot, key))
				}
			}
		}
		return nil
	} else if !errors.Is(err, errCloneUnsupported) {
		return err
	}

	if !sameFilesystemDevice(cacheRoot, destPkg) {
		return fmt.Errorf("cache root %s and package %s are on different devices", cacheRoot, destPkg)
	}
	cacheDir := filepath.Join(cacheRoot, key)
	if err := buildExt4NodeCache(ctx, filepath.Join(srcPkg, nodeModulesDirName), cacheDir, headCommit); err != nil {
		return err
	}
	meta, err := readTargetCacheMeta(filepath.Join(cacheDir, targetCacheMetaFile))
	if err != nil {
		return err
	}
	return seedNodeModulesFromCache(ctx, cacheDir, destPkg, meta)
}

func seedNodeModulesFromCache(ctx context.Context, cacheDir, destPkg string, meta targetCacheMeta) error {
	stageDest, err := os.MkdirTemp(destPkg, ".node-stage-")
	if err != nil {
		return err
	}
	defer removeTreeForced(stageDest)
	stageNM := filepath.Join(stageDest, nodeModulesDirName)

	switch meta.Mode {
	case targetCacheModeCow:
		if err := cloneEntry(ctx, cacheDir, stageDest, nodeModulesDirName); err != nil {
			return err
		} else {
			if err := stripMutableNodeDirs(stageNM); err != nil {
				return err
			}
			_, _ = removeCloneLocks(ctx, stageNM)
			stripTargetCacheLocks(stageNM)
		}
		if err := writeTargetCacheMarker(stageNM, meta.Mode); err != nil {
			return err
		}
		return os.Rename(stageNM, filepath.Join(destPkg, nodeModulesDirName))

	case targetCacheModeExt4:
		if err := meta.verify(ctx, filepath.Join(cacheDir, nodeModulesDirName)); err != nil {
			return err
		}
		if !sameFilesystemDevice(cacheDir, destPkg) {
			return fmt.Errorf("cache %s and package %s are on different devices", cacheDir, destPkg)
		}
		if err := copyNodeModulesTree(ctx, filepath.Join(cacheDir, nodeModulesDirName), stageNM, false); err != nil {
			return err
		}
		if err := writeTargetCacheMarker(stageNM, targetCacheModeExt4); err != nil {
			return err
		}
		return os.Rename(stageNM, filepath.Join(destPkg, nodeModulesDirName))

	default:
		return fmt.Errorf("unknown node_modules cache mode %q", meta.Mode)
	}
}

func harvestNodeModulesIntoCache(ctx context.Context, wtPkg, cacheRoot, key, headCommit string) error {
	cacheDir := filepath.Join(cacheRoot, key)
	stageDir, err := os.MkdirTemp(cacheRoot, ".stage-node-")
	if err != nil {
		return err
	}
	defer removeTreeForced(stageDir)

	if err := cloneEntry(ctx, wtPkg, stageDir, nodeModulesDirName); err == nil {
		stageNM := filepath.Join(stageDir, nodeModulesDirName)
		if err := stripMutableNodeDirs(stageNM); err != nil {
			return err
		}
		_, _ = removeCloneLocks(ctx, stageNM)
		stripTargetCacheLocks(stageNM)
		_ = os.Remove(filepath.Join(stageNM, targetCacheMarker))
		meta := targetCacheMeta{BaseCommit: headCommit, Mode: targetCacheModeCow, UpdatedAt: time.Now().UTC()}
		if err := writeTargetCacheMeta(filepath.Join(stageDir, targetCacheMetaFile), meta); err != nil {
			return err
		}
		return swapStageDir(stageDir, cacheDir)
	} else if !errors.Is(err, errCloneUnsupported) {
		return err
	}

	if !sameFilesystemDevice(cacheRoot, wtPkg) {
		return fmt.Errorf("cache root %s and package %s are on different devices", cacheRoot, wtPkg)
	}
	return buildExt4NodeCache(ctx, filepath.Join(wtPkg, nodeModulesDirName), cacheDir, headCommit)
}

func buildExt4NodeCache(ctx context.Context, srcNM, cacheDir, headCommit string) error {
	stageDir, err := os.MkdirTemp(filepath.Dir(cacheDir), ".stage-node-ext4-")
	if err != nil {
		return err
	}
	defer removeTreeForced(stageDir)
	stageNM := filepath.Join(stageDir, nodeModulesDirName)

	if err := copyNodeModulesTree(ctx, srcNM, stageNM, true); err != nil {
		return err
	}
	meta := targetCacheMeta{BaseCommit: headCommit, Mode: targetCacheModeExt4, UpdatedAt: time.Now().UTC()}
	meta.Digest, err = cacheTreeDigest(ctx, stageNM)
	if err != nil {
		return err
	}
	if err := writeTargetCacheMeta(filepath.Join(stageDir, targetCacheMetaFile), meta); err != nil {
		return err
	}
	return swapStageDir(stageDir, cacheDir)
}

func copyNodeModulesTree(ctx context.Context, srcNM, dstNM string, freezeReadOnly bool) error {
	if err := os.MkdirAll(dstNM, 0o755); err != nil {
		return err
	}
	err := filepath.WalkDir(srcNM, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(srcNM, p)
		if err != nil {
			return err
		}
		if rel == "." || d.Name() == targetCacheMarker {
			return nil
		}
		if d.IsDir() {
			if mutableNodeModulesDirs[d.Name()] {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dstNM, rel), 0o755)
		}
		dst := filepath.Join(dstNM, rel)
		if d.Type()&os.ModeSymlink != 0 {
			rawTarget, err := os.Readlink(p)
			if err != nil {
				return nil
			}
			if _, ok := safeNodeModulesSymlinkTarget(filepath.ToSlash(rel), rawTarget); !ok {
				return nil
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			_ = os.Remove(dst)
			return os.Symlink(rawTarget, dst)
		}
		if !d.Type().IsRegular() || isTargetCacheLockFile(d.Name()) {
			return nil
		}
		if filepath.ToSlash(rel) == ".package-lock.json" {
			return copyFilePreserveTimes(ctx, p, dst, 0o644)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !freezeReadOnly && info.Mode().Perm()&0o222 != 0 {
			return errors.New("shared Node dependency is writable")
		}
		roMode := info.Mode().Perm() &^ 0o222
		return copyFilePreserveTimes(ctx, p, dst, roMode)
	})
	if err != nil {
		return err
	}
	_, _ = removeCloneLocks(ctx, dstNM)
	stripTargetCacheLocks(dstNM)
	return nil
}

func safeNodeModulesSymlinkTarget(relInsideNM, rawTarget string) (string, bool) {
	if rawTarget == "" || filepath.IsAbs(rawTarget) || filepath.VolumeName(rawTarget) != "" {
		return "", false
	}
	const virtualRoot = "nmroot"
	dir := filepath.Dir(filepath.Join(virtualRoot, filepath.FromSlash(relInsideNM)))
	cleaned := filepath.Clean(filepath.Join(dir, filepath.FromSlash(rawTarget)))
	if cleaned != virtualRoot && !strings.HasPrefix(cleaned, virtualRoot+string(filepath.Separator)) {
		return "", false
	}
	return rawTarget, true
}

func stripMutableNodeDirs(nmRoot string) error {
	return filepath.WalkDir(nmRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && mutableNodeModulesDirs[entry.Name()] {
			if err := removeTreeForced(path); err != nil {
				return err
			}
			return filepath.SkipDir
		}
		if entry.Type()&os.ModeSymlink != 0 {
			rel, relErr := filepath.Rel(nmRoot, path)
			target, readErr := os.Readlink(path)
			if _, safe := safeNodeModulesSymlinkTarget(filepath.ToSlash(rel), target); !safe || relErr != nil || readErr != nil {
				return os.Remove(path)
			}
		}
		return nil
	})
}

func isCacheRegularFile(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.Mode().IsRegular()
}
