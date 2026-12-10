package projection

import (
	"cmp"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

var (
	inboxTaskURL = lazyre.New(`https?://[^\s<>"\x60]+`)
	// inboxRepoRef: owner/repo#N written out, as GitHub shows a cross-repository reference.
	inboxRepoRef = lazyre.New(`(?:^|[^\w./-])([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#([1-9][0-9]*)\b`)
	// inboxBareRef: a bare #N (not an anchor in a URL, not part of a word or of owner/repo#N).
	inboxBareRef    = lazyre.New(`(?:^|[^\w./#&-])#([1-9][0-9]*)\b`)
	inboxRepoThread = lazyre.New(`^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#[0-9]+$`)
)

// InboxThreadNumber is the issue or pull request number of owner/repo#N, or zero.
func InboxThreadNumber(thread string) uint64 {
	if !inboxRepoThread.MatchString(strings.TrimSpace(thread)) {
		return 0
	}
	_, num, _ := strings.Cut(strings.TrimSpace(thread), "#")
	n, _ := strconv.ParseUint(num, 10, 64)
	return n
}

// GitHubRef is the ref of number n in GitHub repository repo (owner/repo): GitHub numbers issues and pull requests in
// one sequence, so the kind is left out and an issue's link and a bare #N meet a PR's.
func GitHubRef(repo string, n uint64) string {
	return "github.com/" + strings.ToLower(repo) + "#" + strconv.FormatUint(n, 10)
}

// InboxLinkRef normalizes a URL for matching. The kind is empty for a provider-specific URL.
// Provider-specific URLs can still match a saved canonical binding. Queries and comment fragments are ignored.
func InboxLinkRef(raw string) (string, string) {
	u, err := url.Parse(strings.TrimRight(raw, ".,;:!?)]}，。；：！）》」』")) // i18n-ignore: URL punctuation, not displayed text
	if err != nil || u.Host == "" || u.User != nil || u.Scheme != "http" && u.Scheme != "https" {
		return "", ""
	}
	path := strings.Trim(u.EscapedPath(), "/")
	parts := strings.Split(path, "/")
	github := strings.EqualFold(u.Hostname(), "github.com")
	if (len(parts) == 4 || github && len(parts) > 4) && parts[0] != "" && parts[1] != "" && (parts[2] == "pull" || parts[2] == "issues") {
		if n, err := strconv.ParseUint(parts[3], 10, 64); err == nil && n != 0 {
			kind := "issue"
			if parts[2] == "pull" {
				kind = "pull_request"
			}
			if github {
				return GitHubRef(parts[0]+"/"+parts[1], n), kind
			}
			return strings.ToLower(u.Host) + "/" + strings.Join(parts[:3], "/") + "/" + strconv.FormatUint(n, 10), kind
		}
	}
	key := u.Scheme + "://" + strings.ToLower(u.Host) + "/" + path
	if strings.Contains(path, "/merge_requests/") || strings.Contains(path, "/-/issues/") {
		if _, link, err := repositorywire.ParseTaskLink(key); err == nil {
			return link.CanonicalURL, link.Kind
		}
	}
	return key, ""
}

// InboxRefs reads links in Inbox content. Legacy task notes may name issue URLs and numbers, while PR URLs need a
// saved delivery binding or an existing stage record.
func InboxRefs(text string, issuesOnly bool) []string {
	var refs []string
	for _, raw := range inboxTaskURL.FindAllString(text, -1) {
		if ref, kind := InboxLinkRef(raw); ref != "" && (!issuesOnly || kind == "issue") {
			refs = append(refs, ref)
		}
	}
	for _, m := range inboxRepoRef.FindAllStringSubmatch(text, -1) {
		if n, err := strconv.ParseUint(m[2], 10, 64); err == nil {
			refs = append(refs, GitHubRef(m[1], n))
		}
	}
	return refs
}

// InboxBareRefs are the bare #N of text.
func InboxBareRefs(text string) []uint64 {
	var out []uint64
	for _, m := range inboxBareRef.FindAllStringSubmatch(text, -1) {
		if n, err := strconv.ParseUint(m[1], 10, 64); err == nil && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// InboxBoundToRepo checks delivery references without inspecting task state.
func InboxBoundToRepo(rows []repositorywire.TaskRepository, repo string) bool {
	return slices.ContainsFunc(rows, func(row repositorywire.TaskRepository) bool {
		return slices.ContainsFunc(row.Links, func(link repositorywire.TaskLink) bool {
			ref, _ := InboxLinkRef(link.CanonicalURL)
			role, _ := repositorywire.NormalizeLinkRole(link.Role)
			return role == repositorywire.LinkRoleDelivery && strings.HasPrefix(ref, "github.com/"+repo+"#")
		})
	})
}

var (
	// inboxCloses: a pull request's own words that it closes an issue of its repository (GitHub's closing keywords).
	inboxCloses = lazyre.New(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s*:?\s+(?:https://github\.com/([\w.-]+/[\w.-]+)/issues/|([\w.-]+/[\w.-]+)?#)([1-9][0-9]*)\b`)
)

// InboxClosesRefs reads a PR's own closing keywords, scoped to its repository.
func InboxClosesRefs(text, repo string, pr uint64) []string {
	var refs []string
	for _, m := range inboxCloses.FindAllStringSubmatch(text, -1) {
		if r := cmp.Or(m[1], m[2], repo); !strings.EqualFold(r, repo) {
			continue
		}
		n, err := strconv.ParseUint(m[3], 10, 64)
		if err != nil || n == pr {
			continue
		}
		if ref := GitHubRef(repo, n); !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	return refs
}

// InboxItemRefs keeps source and repository-thread identities separate.
func InboxItemRefs(raw, repo string, n uint64) (link, thread string) {
	link, _ = InboxLinkRef(raw)
	if repo != "" && n != 0 {
		thread = GitHubRef(repo, n)
	}
	return link, thread
}

// InboxPRRef selects a pull request reference and ignores issue/generic URLs.
func InboxPRRef(raw string) string {
	if ref, kind := InboxLinkRef(raw); kind == "pull_request" {
		return ref
	}
	return ""
}

// InboxClosingPRIndex indexes only admitted PR facts, including handled Inbox
// items. The caller supplies its existing visibility and source projection.
func InboxClosingPRIndex[T any](items map[string]T, read func(T) (text, repo string, pr uint64, allowed bool)) map[string][]uint64 {
	out := map[string][]uint64{}
	for _, item := range items {
		text, repo, pr, allowed := read(item)
		if !allowed || pr == 0 {
			continue
		}
		for _, ref := range InboxClosesRefs(text, repo, pr) {
			if !slices.Contains(out[ref], pr) {
				out[ref] = append(out[ref], pr)
			}
		}
	}
	return out
}
