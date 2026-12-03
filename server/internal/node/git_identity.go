package node

import (
	"context"
	"errors"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// gitIdentity reads only local metadata. Unlike full status, it never scans changed files or commit history.
func (n *Node) gitIdentity(ctx context.Context, cwd string) (proto.RepositoryIdentity, error) {
	// Resolve before gitDir cleans dot segments: link/.. must follow the actual
	// filesystem, rather than appear to stay inside an authorized checkout.
	if cwd == "~" || strings.HasPrefix(cwd, "~/") {
		cwd = n.home + strings.TrimPrefix(cwd, "~")
	}
	physical, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return proto.RepositoryIdentity{}, err
	}
	dir, err := n.gitDir(physical)
	if err != nil {
		return proto.RepositoryIdentity{}, err
	}
	dir = realPath(dir)
	result := proto.RepositoryIdentity{Version: 1, Cwd: dir, PathResolved: true}
	root, err := git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return result, nil
	}
	result.Root = realPath(strings.TrimSpace(root))
	common, err := git(ctx, result.Root, "rev-parse", "--git-common-dir")
	if err != nil {
		return proto.RepositoryIdentity{}, err
	}
	common = strings.TrimSpace(common)
	if !filepath.IsAbs(common) {
		common = filepath.Join(result.Root, common)
	}
	result.CommonDir, result.IsRepo = realPath(common), true
	if head, err := git(ctx, result.Root, "rev-parse", "--verify", "HEAD^{commit}"); err == nil {
		result.HeadOID = strings.TrimSpace(head)
	}
	lookup, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	origin, err := gitCmd(lookup, result.Root, "config", "--get", "remote.origin.url").Output()
	var exit *exec.ExitError
	if err == nil {
		result.Origin = canonicalGitOrigin(strings.TrimSpace(string(origin)), result.Root)
	} else if lookup.Err() == nil && errors.As(err, &exit) && exit.ExitCode() == 1 && len(exit.Stderr) == 0 {
		result.OriginAbsent = true
	}
	return result, nil
}

// canonicalGitOrigin treats standard SSH and HTTPS transports as the same host/path, discarding credentials.
// A custom SSH account can name another home directory, so it stays distinct through a non-reversible digest.
func canonicalGitOrigin(remote, root string) string {
	if remote == "" || strings.ContainsAny(remote, "\r\n\x00") {
		return ""
	}
	if strings.Contains(remote, "://") {
		if u, err := url.Parse(remote); err == nil && u.Scheme == "file" {
			if u.RawQuery != "" || u.Fragment != "" || (u.Host != "" && u.Host != "localhost") {
				return ""
			}
			return "file:" + realPath(u.Path)
		}
		return repositorywire.CanonicalGitOrigin(remote)
	}
	if strings.Contains(remote, "::") && !strings.Contains(remote, "[") {
		return ""
	}
	if at := strings.Index(remote, ":"); at > 0 && !filepath.IsAbs(remote) {
		return repositorywire.CanonicalGitOrigin(remote)
	}
	if !filepath.IsAbs(remote) {
		remote = filepath.Join(root, remote)
	}
	return "file:" + realPath(remote)
}
