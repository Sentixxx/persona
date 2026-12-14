package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/repositorywire"
)

// Ownership reads the actual checkout and the node's signed-in GitHub identity,
// not an agent's report or the PR URL it happened to mention.
func (n *Node) gitPROwnership(ctx context.Context, cwd string, requested string) (map[string]any, error) {
	dir, err := n.gitDir(cwd)
	if err != nil {
		return nil, err
	}
	branch, err := git(ctx, dir, "symbolic-ref", "-q", "--short", "HEAD")
	if err != nil {
		return nil, err
	}
	head, err := git(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	selector := strings.TrimSpace(branch)
	explicit := requested != ""
	if explicit {
		id, link, e := repositorywire.ParseTaskLink(requested)
		if e != nil || id.Provider != "github" || link.Kind != "pull_request" {
			return nil, fmt.Errorf("invalid GitHub pull request URL")
		}
		selector = link.CanonicalURL
	}
	var raw []byte
	if explicit {
		raw, err = ghRun(ctx, dir, 15*time.Second, "pr", "view", selector, "--json", "url,author,headRefName,headRefOid,headRepository,headRepositoryOwner")
	} else {
		raw, err = ghBranchPR(ctx, dir, selector, "url,author,headRefName,headRefOid,headRepository,headRepositoryOwner")
	}
	if err != nil {
		return nil, err
	}

	var pr struct {
		URL    string `json:"url"`
		Author struct {
			Login string `json:"login"`
		} `json:"author"`
		Head           string `json:"headRefName"`
		OID            string `json:"headRefOid"`
		HeadRepository struct {
			Name string `json:"name"`
		} `json:"headRepository"`
		HeadRepositoryOwner struct {
			Login string `json:"login"`
		} `json:"headRepositoryOwner"`
	}
	if err := json.Unmarshal(raw, &pr); err != nil {
		return nil, err
	}
	address, err := url.Parse(pr.URL)
	if err != nil || address.Hostname() == "" {
		return nil, fmt.Errorf("GitHub did not return a valid PR URL")
	}
	if explicit && pr.URL != selector {
		_, returned, err := repositorywire.ParseTaskLink(pr.URL)
		if err != nil || returned.CanonicalURL != selector || !strings.EqualFold(pr.URL, selector) {
			return nil, fmt.Errorf("GitHub returned a different pull request")
		}
	}
	if explicit || pr.HeadRepository.Name != "" {
		names, e := git(ctx, dir, "remote")
		if e != nil {
			return nil, e
		}
		matches := false
		for _, name := range strings.Fields(names) {
			remote, e := git(ctx, dir, "remote", "get-url", name)
			if e != nil {
				continue
			}
			id, e := repositorywire.Parse(strings.TrimSpace(remote), "github")
			if e == nil && strings.EqualFold(id.InstanceURL, "https://"+address.Host) && strings.EqualFold(id.Path, pr.HeadRepositoryOwner.Login+"/"+pr.HeadRepository.Name) {
				matches = true
			}
		}
		if !matches {
			return nil, fmt.Errorf("pull request head repository does not match a checkout remote")
		}
	}
	viewer, err := ghRun(ctx, dir, 15*time.Second, "api", "user", "--hostname", address.Hostname(), "--jq", ".login")
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"branch": strings.TrimSpace(branch), "head_oid": strings.TrimSpace(head), "viewer": strings.TrimSpace(string(viewer)),
		"pr": map[string]string{"url": pr.URL, "author": pr.Author.Login, "head": pr.Head, "head_oid": pr.OID},
	}, nil
}
