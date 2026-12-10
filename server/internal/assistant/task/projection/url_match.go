package projection

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

var matchURL = lazyre.New(`https?://[^\s<>"\x60]+`)

// URLMatch canonicalizes repository entity URLs, without fetching them. Public
// hosts are built in; enterprise authorities require an explicit github/gitlab
// entry in hosts. Repository paths ignore case, like the repository catalog;
// compare refs retain case. Enterprise schemes and non-default ports stay distinct.
// Unknown routes, credentials and encoded separators never produce a match.
func URLMatch(raw string, hosts map[string]string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.Hostname() == "" || u.Opaque != "" || u.RawPath != "" ||
		(u.Scheme != "http" && u.Scheme != "https") || strings.ContainsFunc(u.Path, unicode.IsControl) || strings.Contains(u.Path, "\\") {
		return ""
	}
	authority := strings.ToLower(u.Host)
	if u.Port() == map[string]string{"http": "80", "https": "443"}[u.Scheme] {
		authority = strings.ToLower(u.Hostname())
	}
	provider := hosts[authority]
	switch authority {
	case "github.com", "www.github.com", "api.github.com":
		provider = "github"
	case "gitlab.com":
		provider = "gitlab"
	}
	if provider != "github" && provider != "gitlab" {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return ""
		}
	}
	if authority == "api.github.com" {
		if len(parts) == 0 || parts[0] != "repos" {
			return ""
		}
		parts = parts[1:]
	}
	if authority == "api.github.com" || authority == "www.github.com" {
		authority = "github.com"
	}
	if authority == "github.com" || authority == "gitlab.com" {
		u.Scheme = "https"
	}
	root, route := 2, 2
	if provider == "gitlab" {
		if dash := slices.Index(parts, "-"); dash >= 2 {
			root, route = dash, dash+1
		} else {
			// Legacy GitLab issue/MR URLs put the route just before the number.
			root, route = len(parts)-2, len(parts)-2
		}
	}
	if root < 2 || route >= len(parts) {
		return ""
	}
	kind := strings.ToLower(parts[route])
	value := strings.Join(parts[route+1:], "/")
	query := url.Values{}
	switch kind {
	case "issues", "pull", "pulls", "merge_requests":
		if provider == "github" && kind == "merge_requests" || provider == "gitlab" && (kind == "pull" || kind == "pulls") {
			return ""
		}
		views := []string{"files", "commits", "checks"}
		if provider == "gitlab" {
			views = []string{"diffs", "commits", "pipelines"}
		}
		if len(parts) > route+2 && !(kind != "issues" && len(parts) == route+3 && slices.Contains(views, parts[route+2])) {
			return ""
		}
		if route+1 >= len(parts) {
			return ""
		}
		n, err := strconv.ParseUint(parts[route+1], 10, 64)
		if err != nil || n == 0 {
			return ""
		}
		value = strconv.FormatUint(n, 10)
		if kind == "pulls" {
			kind = "pull"
		}
	case "commit":
		if len(value) < 7 || len(value) > 64 || strings.Trim(strings.ToLower(value), "0123456789abcdef") != "" {
			return ""
		}
		value = strings.ToLower(value)
	case "compare":
		if provider == "gitlab" {
			q := u.Query()
			if value != "" && (q.Has("from") || q.Has("to")) {
				return ""
			}
			if value == "" && q.Get("from") != "" && q.Get("to") != "" {
				value = q.Get("from") + "..." + q.Get("to")
			}
			for _, key := range []string{"from_project_id", "to_project_id", "straight"} {
				if q.Has(key) {
					query[key] = q[key]
				}
			}
		}
		from, to, ok := strings.Cut(value, "...")
		if !ok || from == "" || to == "" || strings.Contains(to, "...") {
			return ""
		}
	default:
		return ""
	}
	for _, part := range strings.Split(value, "/") {
		if part == "." || part == ".." || strings.Contains(part, "\\") || strings.ContainsFunc(part, unicode.IsControl) {
			return ""
		}
	}
	path := "/" + strings.ToLower(strings.Join(parts[:root], "/")) + "/"
	if provider == "gitlab" {
		path += "-/"
	}
	return (&url.URL{Scheme: u.Scheme, Host: authority, Path: path + kind + "/" + value, RawQuery: query.Encode()}).String()
}

// MatchInboxURLs indexes recorded task URLs once. Every matching task/item pair
// is returned, even when several open tasks share a URL: these are suggestions,
// not an automatic choice of owner. Values retain one deterministic match as evidence.
func MatchInboxURLs(tasks, items map[string][]string, hosts map[string]string) map[[2]string]string {
	index := map[string][]string{}
	for task, texts := range tasks {
		for _, key := range urlKeys(texts, hosts) {
			index[key] = append(index[key], task)
		}
	}
	out := map[[2]string]string{}
	for item, texts := range items {
		for _, key := range urlKeys(texts, hosts) {
			for _, task := range index[key] {
				pair := [2]string{task, item}
				if out[pair] == "" || key < out[pair] {
					out[pair] = key
				}
			}
		}
	}
	return out
}

func urlKeys(texts []string, hosts map[string]string) []string {
	var keys []string
	for _, text := range texts {
		for _, raw := range matchURL.FindAllString(text, -1) {
			if key := URLMatch(strings.TrimRight(raw, ".,;:!?)]}"), hosts); key != "" {
				keys = append(keys, key)
			}
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// RecordedTaskURLs includes the task's text/stage references and repository links
// in the same order as the manager's existing read snapshot, without mutating it.
func RecordedTaskURLs(text string, repositories []repositorywire.TaskRepository) []string {
	urls := []string{text}
	for _, repo := range repositories {
		for _, link := range repo.Links {
			urls = append(urls, link.CanonicalURL)
		}
	}
	return urls
}
