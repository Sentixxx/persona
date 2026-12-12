package update

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

const DeployedCommitsName = "deployed-commits.txt"

const DeployedCommitsHeader = "# persona deployed commits v1"

const maxDeployedManifestSize = 8 << 20

// DeployedCommitPaths locates the manifest in the data root, next to the running binary, or in the installation bin.
func DeployedCommitPaths(dir string) []string {
	paths := []string{filepath.Join(dir, DeployedCommitsName)}
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		paths = append(paths, filepath.Join(filepath.Dir(exe), DeployedCommitsName))
	}
	bin := filepath.Join(dir, "bin", DeployedCommitsName)
	if !slices.Contains(paths, bin) {
		paths = append(paths, bin)
	}
	return paths
}

// PruneStaleDeployedCommits removes regular deployed-commits manifests in paths whose header matches
// DeployedCommitsHeader and whose first commit does not match head. Unrecognized files, symlinks, matching manifests,
// and calls with an empty or too-short head are left untouched.
func PruneStaleDeployedCommits(paths []string, head string) ([]string, error) {
	head = commitPrefix(strings.TrimSuffix(strings.TrimSpace(head), "-dirty"))
	if head == "" {
		return nil, nil
	}
	seen := make(map[string]bool, len(paths))
	var removed []string
	var errs []error
	for _, rawPath := range paths {
		if rawPath == "" {
			continue
		}
		p := filepath.Clean(rawPath)
		if seen[p] {
			continue
		}
		seen[p] = true
		st, err := os.Lstat(p)
		if err != nil || !st.Mode().IsRegular() || st.Size() > maxDeployedManifestSize {
			continue
		}
		file, err := os.Open(p)
		if err != nil {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(file, maxDeployedManifestSize+1))
		file.Close()
		if err != nil || len(raw) > maxDeployedManifestSize {
			continue
		}
		first := deployedManifestHead(string(raw))
		if first == "" || strings.HasPrefix(first, head) {
			continue
		}
		if current, err := os.Lstat(p); err != nil || !os.SameFile(st, current) {
			continue
		}
		if err := os.Remove(p); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
			continue
		}
		removed = append(removed, p)
	}
	return removed, errors.Join(errs...)
}

func deployedManifestHead(text string) string {
	header, rest, ok := strings.Cut(text, "\n")
	if !ok || strings.TrimSpace(header) != DeployedCommitsHeader {
		return ""
	}
	hasRepo := false
	for line := range strings.Lines(rest) {
		line = strings.TrimSpace(line)
		if repo, found := strings.CutPrefix(line, "# repo:"); found {
			hasRepo = strings.TrimSpace(repo) != ""
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		sha, _, _ := strings.Cut(line, " ")
		if hasRepo && len(sha) == 40 {
			return commitPrefix(sha)
		}
		return ""
	}
	return ""
}

// DeployedHead recovers the running commit from the build stamp or the git-describe version.
func DeployedHead(version, commit string) string {
	if sha := commitPrefix(strings.TrimSuffix(strings.TrimSpace(commit), "-dirty")); sha != "" {
		return sha
	}
	if m := deployedDescribeHash.FindStringSubmatch(version); m != nil {
		return m[1]
	}
	return ""
}

var deployedDescribeHash = lazyre.New(`(?:-g|^)([0-9a-f]{7,40})(?:-dirty)?-[0-9]{12}$`)

func commitPrefix(s string) string {
	if len(s) < 7 || len(s) > 40 || !isHex(s) {
		return ""
	}
	return strings.ToLower(s)
}

func isHex(s string) bool {
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}
